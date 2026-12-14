package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"w-ui/internal/master/store"
)

// --- 仅走内存订阅路由，核对实际下发结果，不启动监听或连接节点 ---
func TestOfflineWizardVerifyClash(t *testing.T) {
	f := newSubscriptionFixture(t)
	const tag = "drool-abcdefghijklmnop"
	const tags = `["drool-abcdefghijklmnop"]`
	db := f.st.DB()
	if err := db.Model(&f.plan).Update("node_tags_json", tags).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&f.inbound).Updates(map[string]any{"tag": tag + "-vless", "tags_json": tags}).Error; err != nil {
		t.Fatal(err)
	}
	second := store.Inbound{NodeID: f.inbound.NodeID, Tag: tag + "-trojan", Name: f.inbound.Name,
		Protocol: "trojan", ListenPort: 8443, Enabled: true, TagsJSON: tags}
	if err := db.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	check := func(format, run, entries string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/s/"+f.user.SubToken+"?t="+format, nil)
		req.Header.Set("X-WUI-Wizard", run)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-WUI-Clash-Entries") != entries {
			t.Fatalf("订阅状态 %d，向导入口回执 %q，预期 %q", rec.Code, rec.Header().Get("X-WUI-Clash-Entries"), entries)
		}
		size := rec.Header().Get("X-WUI-Clash-Bytes")
		if entries == "" && size != "" || entries != "" && size != strconv.Itoa(rec.Body.Len()) {
			t.Fatal("订阅长度回执不匹配")
		}
	}
	check("clash", "", "")
	check("clash", "drool-ponmlkjihgfedcba", "")
	check("singbox", tag, "")
	check("clash", tag, "vless:443,trojan:8443")
	if err := db.Model(&second).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	// --- 同协议、同端口的其他任务节点不能代替本次停用的入口 ---
	other := second
	other.ID, other.Tag, other.Enabled = 0, "another-trojan", true
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	check("clash", tag, "vless:443")
	if err := db.Model(&f.plan).Update("node_tags_json", "[]").Error; err != nil {
		t.Fatal(err)
	}
	check("clash", tag, "")
}
