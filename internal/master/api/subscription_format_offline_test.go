package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"w-ui/internal/master/store"
)

// --- 在同一份离线订阅上核对响应类型与实际使用的策略组 ---
func TestOfflineSubscriptionFormat(t *testing.T) {
	f := newSubscriptionFixture(t)
	db := f.st.DB()
	template := func(family, name string) uint {
		t.Helper()
		row := store.SubTemplate{Name: name, ClientFamily: family, GroupsSpecJSON: fmt.Sprintf(`[{"name":%q,"type":"select","include_all":true}]`, name)}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	preferred := template("clash", "personal-group")
	sing := template("singbox", "json-group")
	loon := template("loon", "legacy-group")
	qx := template("quantumultx", "alternate-group")
	mapping := fmt.Sprintf(`{"clash":%d,"singbox":%d,"loon":%d,"quantumultx":%d}`, f.tpl.ID, sing, loon, qx)
	if err := db.Model(&f.plan).Update("client_templates_json", mapping).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&f.user).Update("preferred_template_id", preferred).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, ua, content, group string }{
		{"t=clash", "Loon", "text/yaml", "personal-group"},
		{"target=singbox", "Quantumult X", "application/json", "json-group"},
		{"t=Stash&target=singbox", "Loon", "text/yaml", "personal-group"},
		{"t=surge", "Loon", "text/plain", "group-old"},
		{"t=sfm", "Clash", "application/json", "json-group"},
		{"t=sft", "Clash", "application/json", "json-group"},
		{"t=sing-box", "Loon", "application/json", "json-group"},
		{"t=conf", "Quantumult X", "text/plain", "group-old"},
		{"", "singbox/1.0", "application/json", "json-group"},
		{"", "SFT/1.0", "application/json", "json-group"},
		{"", "Loon Clash", "text/yaml", "legacy-group"},
		{"t=qx", "Clash", "text/yaml", "alternate-group"},
		{"t=base64", "Clash", "text/plain", ""},
		{"", "Loon", "text/plain", ""},
		{"", "Quantumult X", "text/plain", ""},
	} {
		t.Run(tc.query+" "+tc.ua, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/s/"+f.user.SubToken+"?"+tc.query, nil)
			req.Header.Set("User-Agent", tc.ua)
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), tc.content) || rec.Body.Len() == 0 {
				t.Fatalf("status %d, content type %q, want %s", rec.Code, rec.Header().Get("Content-Type"), tc.content)
			}
			for _, group := range []string{"personal-group", "json-group", "legacy-group", "alternate-group", "group-old"} {
				if strings.Contains(rec.Body.String(), group) != (group == tc.group) {
					t.Fatalf("unexpected template selection, want %q", tc.group)
				}
			}
		})
	}
}

// --- 优先级从个人同类模板逐级回退至模板库，旧记录大小写不影响选择 ---
func TestOfflineSubscriptionFormatFallback(t *testing.T) {
	st, _ := offlinePlanRouter(t)
	db := st.DB()
	var first store.SubTemplate
	if err := db.Order("id").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	rows := []store.SubTemplate{
		{Name: "old", ClientFamily: " SingBox "},
		{Name: "preferred", ClientFamily: "singbox"},
		{Name: "specific", ClientFamily: "clash"},
		{Name: "default", ClientFamily: "surge"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	check := func(user store.User, family string, want uint) {
		t.Helper()
		got, err := findSubscriptionTemplate(db, &user, family)
		if err != nil || got == nil {
			t.Fatalf("template unavailable: %v", err)
		}
		if got.ID != want {
			t.Fatalf("selected %d, want %d", got.ID, want)
		}
	}
	user := store.User{PreferredTemplateID: rows[1].ID, Plan: store.Plan{
		ClientTemplatesJSON: fmt.Sprintf(`{"singbox":%d}`, rows[2].ID), DefaultTemplateID: rows[3].ID,
	}}
	check(user, "singbox", rows[1].ID)
	user.PreferredTemplateID = first.ID
	check(user, "singbox", rows[2].ID)
	user.Plan.ClientTemplatesJSON = "{}"
	check(user, "singbox", rows[3].ID)
	user.Plan.DefaultTemplateID = 0
	check(user, "singbox", rows[0].ID)
	check(user, "loon", first.ID)
}
