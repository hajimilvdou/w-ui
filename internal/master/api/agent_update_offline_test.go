package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
)

// --- 只用内存路由和离线节点。通过结果中的节点编号验证命令的目标范围 ---
func TestOfflineAgentUpdateTargets(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	nodes := []store.Node{{ID: 1, Name: "one"}, {ID: 2, Name: "two"}, {ID: 3, Name: "embedded", IsStandalone: true}}
	if err := st.DB().Create(&nodes).Error; err != nil {
		t.Fatal(err)
	}
	dir := testutil.TempDir(t)
	old := hostedAgentBin
	hostedAgentBin = &AgentBinaryHost{}
	t.Cleanup(func() { hostedAgentBin = old })
	router := chi.NewRouter()
	registerUpdaterAndCertRoutes(router, AdminDeps{Store: st, Hub: hub.NewHub(st), DataDir: dir})
	const endpoint = "/api/system/update/agents"
	request := func(upload bool, fields ...string) *http.Request {
		t.Helper()
		var buf bytes.Buffer
		ct := "application/json"
		if upload {
			writer := multipart.NewWriter(&buf)
			f, err := writer.CreateFormFile("file", "agent")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte{0x7f, 'E', 'L', 'F', 1}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < len(fields); i += 2 {
				if err := writer.WriteField(fields[i], fields[i+1]); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			ct = writer.FormDataContentType()
		} else {
			buf.WriteString(`{"download_url":"agent.invalid"`)
			for i := 0; i < len(fields); i += 2 {
				buf.WriteString(`,"` + fields[i] + `":` + fields[i+1])
			}
			buf.WriteString("}")
		}
		r := httptest.NewRequest(http.MethodPost, endpoint, &buf)
		r.Header.Set("Content-Type", ct)
		return r
	}
	send := func(r *http.Request, status int, want ...uint) {
		t.Helper()
		prev := hostedAgentBin.path
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if rec.Code != status {
			t.Fatalf("更新状态 %d，期望 %d，%s", rec.Code, status, rec.Body.String())
		}
		if status != http.StatusOK {
			if hostedAgentBin.path != prev {
				t.Fatal("失败请求覆盖了先前的更新包")
			}
			if prev != "" {
				if _, err := os.Stat(prev); err != nil {
					t.Fatal(err)
				}
			}
			return
		}
		var body struct {
			OK      bool `json:"ok"`
			Results []struct {
				ID    uint   `json:"node_id"`
				Error string `json:"error"`
			} `json:"results"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.OK {
			t.Fatalf("无效结果 %v", err)
		}
		var got []uint
		for _, row := range body.Results {
			if row.Error != "节点离线" {
				t.Fatal("节点结果不符")
			}
			got = append(got, row.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("更新目标 %v，期望 %v", got, want)
		}
	}
	for _, upload := range []bool{true, false} {
		send(request(upload), 200, 1, 2)
		send(request(upload, "node_ids", "[2,2]"), 200, 2)
		for _, ids := range []string{"[]", "null", "[0]", "[1,3]", "[1,4]", "[-1]", "[null]", "2"} {
			send(request(upload, "node_ids", ids), 400)
		}
		send(request(upload, "node_id", "[1]"), 400)
		send(request(upload, "node_ids", "[1]", "node_ids", "[2]"), 400)
		r := request(upload)
		r.URL.RawQuery = "node_ids=1"
		send(r, 400)
	}
	// --- 读库失败不能报告空结果成功，也不能替换缓存 ---
	if err := st.DB().Exec("DROP TABLE nodes").Error; err != nil {
		t.Fatal(err)
	}
	send(request(true), 500)
	send(request(false), 500)
	files, err := os.ReadDir(filepath.Join(dir, "update-cache"))
	if err != nil || len(files) != 1 {
		t.Fatalf("更新缓存数量异常 %d, %v", len(files), err)
	}
}

func TestOfflineAgentUpdateTrailingInput(t *testing.T) {
	router := chi.NewRouter()
	registerUpdaterAndCertRoutes(router, AdminDeps{})
	r := httptest.NewRequest(http.MethodPost, "/api/system/update/agents", strings.NewReader(`{"download_url":"agent.invalid"} {"node_ids":[1]}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("多段请求返回 %d", rec.Code)
	}
}
