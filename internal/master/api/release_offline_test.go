package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
	"w-ui/pkg/version"
)

// --- 所有请求都由内存传输处理，不启用监听器或访问发布源 ---
type releaseTransport func(*http.Request) string

func (fn releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(fn(r)))}, nil
}

func TestOfflineReleaseSource(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	router := chi.NewRouter()
	registerUpdaterAndCertRoutes(router, AdminDeps{Store: st, Hub: hub.NewHub(st)})
	const base = "https" + "://mirror.invalid/"
	if err := st.SetSetting(t.Context(), store.SettingUpdateManifestURL, base+"manifest"); err != nil {
		t.Fatal(err)
	}
	name := "w-ui-master-" + runtime.GOOS + "-" + runtime.GOARCH
	digest := strings.Repeat("a", 64)
	calls := 0
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	http.DefaultTransport = releaseTransport(func(r *http.Request) string {
		calls++
		switch r.URL.Path {
		case "/manifest":
			return fmt.Sprintf(`{"version":%q}`, version.Version)
		case "/repos/org/project/releases/latest":
			return fmt.Sprintf(`{"tag_name":"v9.9.9","assets":[
        {"name":%q,"browser_download_url":%q},
        {"name":"SHA256SUMS","browser_download_url":%q},
        {"name":%q,"browser_download_url":%q},
        {"name":"w-ui-master-linux-riscv64","browser_download_url":%q}
      ]}`, name, base+"right", base+"sums", name+".sbom", base+"wrong", base+"other")
		case "/sums":
			return digest + "  " + name + "\n"
		case "/extra":
			return `{"version":"v9.9.9"}{}`
		case "/big":
			return `{"version":"v9.9.9"}` + strings.Repeat(" ", 2<<20)
		default:
			t.Fatalf("意外的更新请求路径 %s", r.URL.Path)
			return ""
		}
	})
	check := func(body string, want int) releaseCheck {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/system/update/check", strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("状态码 %d，期望 %d，%s", rec.Code, want, rec.Body.String())
		}
		var out releaseCheck
		if want == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	check(`{"manifest_url":12}`, 400)
	check(`{}{}`, 400)
	if calls != 0 {
		t.Fatal("请求解析失败后不应回退至默认源")
	}
	if got := check(`{}`, 200); got.Source != "manifest" || got.HasUpdate || got.Status != "same" {
		t.Fatalf("保存的清单未生效 %+v", got)
	}
	got := check(`{"repo":"org/project","manifest_url":" "}`, 200)
	if got.Source != "github" || !got.HasUpdate || got.DownloadURL != base+"right" || got.SHA256 != digest {
		t.Fatalf("清空更新源或附件匹配异常 %+v", got)
	}
	for _, suffix := range []string{"extra", "big"} {
		check(fmt.Sprintf(`{"manifest_url":%q}`, base+suffix), 502)
	}
}

func TestOfflineReleaseAssets(t *testing.T) {
	const link = "https" + "://mirror.invalid/file"
	digest := strings.Repeat("1", 64)
	valid := protocol.UpdateAsset{URL: link, SHA256: digest}
	doc := releaseDocument{Version: "v2.2.9", Assets: map[string]protocol.UpdateAsset{
		"master-linux-amd64": valid,
		"agent-linux-arm64":  valid,
		"agent-linux-amd64":  {URL: link, SHA256: strings.Repeat("g", 64)},
	}}
	out, err := doc.result("linux-amd64")
	if err != nil || out.HasUpdate || out.Status != "older" || out.AgentSHA != "" || out.DownloadURL != link {
		t.Fatalf("版本或摘要状态错误 %v, %+v", err, out)
	}
	var nodes []updateNode
	live := map[uint]hub.AgentVersionState{}
	for i, tag := range []string{"v2.2.8", "v2.2.9", "v2.2.10", "dev", "v2.2.1", "v2.2.1", "v2.2.1", "v2.2.1"} {
		id := uint(i + 1)
		nodes = append(nodes, updateNode{ID: id, Arch: "arm64", IsStandalone: id == 5})
		state := hub.AgentVersionState{Online: id != 6, Version: tag}
		if id == 7 {
			state.Arch = "x86_64"
		}
		if id == 8 {
			state.Arch = "aarch64"
		}
		live[id] = state
	}
	out.selectAgents(nodes, live)
	if !slices.Equal(out.AgentIDs, []uint{1, 8}) {
		t.Fatalf("不应更新这些节点 %v", out.AgentIDs)
	}
	sums := parseSHA256Sums(digest + " *right\n" + digest + " ./valid\n" + digest + " a/right\n" + digest + " dup\n" + digest + " dup\n" + strings.Repeat("g", 64) + " bad\n" + digest + " extra fields")
	if sums["right"] != digest || sums["valid"] != digest || sums["dup"] != "" || sums["bad"] != "" || sums["fields"] != "" {
		t.Fatal("错误摘要被接受")
	}
}
