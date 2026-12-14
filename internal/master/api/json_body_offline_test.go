package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

func TestOfflineJSONBody(t *testing.T) {
	const limit = 2 << 20
	const valid = `{"quota":9007199254740993,"note":"{}","future":{"quota":1}}`
	read := func(body io.Reader) (int64, error) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", body)
		var req struct{ Quota int64 }
		err := readJSON(r, &req)
		return req.Quota, err
	}
	for _, body := range []string{"", " \r\n\t"} {
		if _, err := read(strings.NewReader(body)); !errors.Is(err, io.EOF) {
			t.Error("空请求体必须保留可选参数语义")
		}
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		if err := readOptionalJSON(r, &struct{}{}); err != nil {
			t.Error("旧版客户端应可省略可选请求体")
		}
	}
	boundary := valid + strings.Repeat(" ", limit-len(valid))
	if quota, err := read(strings.NewReader(boundary)); err != nil || quota != 9007199254740993 {
		t.Fatal("合法边界请求被拒绝或整数丢失精度")
	}
	for name, body := range map[string]string{
		"extra": valid + "{}", "garbage": valid + "!", "oversize": boundary + " ",
		"null": "null", "duplicate": `{"quota":1,"quota":2}`,
		"case": `{"quota":1,"QUOTA":2}`, "escaped": `{"quota":1,"qu\u006fta":2}`,
		"fold": `{"key":1,"\u212Aey":2}`,
		"utf8": `{"note":"` + string([]byte{0xff}) + `"}`,
	} {
		if _, err := read(strings.NewReader(body)); err == nil || errors.Is(err, io.EOF) {
			t.Errorf("%s 被当作合法或空请求", name)
		}
	}
	if _, err := read(io.MultiReader(strings.NewReader(valid), iotest.ErrReader(io.ErrUnexpectedEOF))); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("合法前缀掩盖了读取中断")
	}
}

func TestOfflineJSONBodyInbound(t *testing.T) {
	st, send := offlineInboundRouter(t)
	node := store.Node{Name: t.Name(), ConfigVersion: 7}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"NodeID":%d,"Tag":"offline","Protocol":"offline","ListenPort":15000,"ListenPort":15001}`, node.ID)
	send(http.MethodPost, "", body, http.StatusBadRequest)
	var count int64
	if err := st.DB().Model(&store.Inbound{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("重复端口字段导致创建了入站")
	}
}

func TestOfflineJSONBodyNode(t *testing.T) {
	st, send := offlineNodeRouter(t, "nodes")
	node := store.Node{Name: t.Name(), ConfigVersion: 3}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprint(node.ID)
	for _, body := range []string{`{"monitor_only":true}{}`, `{"monitor_only":false,"monitor_only":true}`} {
		if code := send(http.MethodPut, id, body); code != http.StatusBadRequest {
			t.Errorf("异常请求返回 %d", code)
		}
	}
	var saved store.Node
	if err := st.DB().First(&saved, node.ID).Error; err != nil || saved.MonitorOnly || saved.ConfigVersion != node.ConfigVersion {
		t.Fatal("异常请求改变了代理运行模式或配置版本")
	}
}

func TestOfflineJSONBodyUser(t *testing.T) {
	st, send := offlinePlanRouter(t)
	plan := store.Plan{Name: t.Name()}
	if err := st.DB().Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"username":"sample","plan_id":%d}{}`, plan.ID)
	send(http.MethodPost, "users", body, http.StatusBadRequest)
	var count int64
	if err := st.DB().Model(&store.User{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("请求尾部异常时创建了账号")
	}
}

// --- 不挂载 HTTPS 实例，不配置任何告警渠道 ---
func TestOfflineJSONBodyOptional(t *testing.T) {
	st, send := offlineAdminRouter(t, func(r chi.Router, deps AdminDeps) {
		registerAdminSettingsRoutes(r, deps)
		registerCertAndDNSRoutes(r, r, deps)
	})
	ctx := t.Context()
	if err := st.SetSettings(ctx, map[string]string{
		store.SettingPanelDomain: "panel.invalid", store.SettingIngressMode: "mode_a",
	}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, "alerts/test", `{"channel":"offline","config":false}`, http.StatusBadRequest)
	send(http.MethodPost, "certs/https/enable", `{"mode":"mode_b_external_nginx","https_addr":false}`, http.StatusBadRequest)
	if st.GetSetting(ctx, store.SettingIngressMode, "") != "mode_a" {
		t.Fatal("部分解析的请求改变了接入模式")
	}
}
