package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

type subscriptionFixture struct {
	st      *store.Store
	handler *SubHandler
	plan    store.Plan
	tpl     store.SubTemplate
	inbound store.Inbound
	user    store.User
}

func newSubscriptionFixture(t *testing.T) *subscriptionFixture {
	t.Helper()
	return newSubscriptionFixtureAt(t, ":memory:")
}

// --- 两个读写快照测试都需要磁盘数据库，关闭连接后再清理临时目录 ---
func newDiskSubscriptionFixture(t *testing.T) *subscriptionFixture {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Cleanup(func() {
			// Windows 删除 SQLite 文件后可能短暂报告目录非空，最终清理由 t.TempDir 核对。
			for attempt := 0; attempt < 3; attempt++ {
				if !errors.Is(os.RemoveAll(dir), os.ErrExist) {
					return
				}
				time.Sleep(10 * time.Millisecond << attempt)
			}
		})
	}
	return newSubscriptionFixtureAt(t, filepath.Join(dir, "sub.db"))
}

func newSubscriptionFixtureAt(t *testing.T, path string) *subscriptionFixture {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("关闭订阅测试数据库失败: %v", err)
		}
	})
	auth, err := NewAuthService(st)
	if err != nil {
		t.Fatal(err)
	}
	f := &subscriptionFixture{st: st, handler: NewSubHandler(st, auth)}
	create := func(row any) {
		t.Helper()
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	f.tpl = store.SubTemplate{Name: "snapshot", ClientFamily: "clash", GroupsSpecJSON: `[{"name":"group-old","type":"select","include_all":true}]`}
	create(&f.tpl)
	f.plan = store.Plan{Name: "snapshot", DefaultTemplateID: f.tpl.ID, TrafficLimitBytes: 1000}
	create(&f.plan)
	node := store.Node{Name: "snapshot", PublicHost: "test.invalid"}
	create(&node)
	f.inbound = store.Inbound{NodeID: node.ID, Tag: "entry", Name: "entry-old", Protocol: "vless", ListenPort: 443, Enabled: true}
	create(&f.inbound)
	f.user = store.User{Username: t.Name(), UUID: t.Name(), SubToken: t.Name(), PlanID: f.plan.ID, Enabled: true, SubEnabled: true}
	create(&f.user)
	return f
}

func (f *subscriptionFixture) pull(format string) *httptest.ResponseRecorder {
	resp := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/s/"+f.user.SubToken+"?t="+format, nil)
	f.handler.ServeHTTP(resp, req)
	return resp
}

func TestSubscriptionSnapshotAcrossUpdates(t *testing.T) {
	// --- 只有并发快照测试需要文件库提供独立的读写连接 ---
	f := newDiskSubscriptionFixture(t)
	updated := false
	// --- 在读完旧套餐后一次性提交三个变更，当前请求应读到完整的旧版本 ---
	if err := f.st.ReadDB().Callback().Query().After("gorm:query").Register("test:update_subscription", func(tx *gorm.DB) {
		if updated || tx.Statement.Table != "plans" {
			return
		}
		updated = true
		err := f.st.DB().Transaction(func(w *gorm.DB) error {
			if err := w.Model(&f.plan).Update("traffic_limit_bytes", 2000).Error; err != nil {
				return err
			}
			if err := w.Model(&f.inbound).Update("name", "entry-new").Error; err != nil {
				return err
			}
			return w.Model(&f.tpl).Update("groups_spec_json", strings.ReplaceAll(f.tpl.GroupsSpecJSON, "group-old", "group-new")).Error
		})
		if err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	for i, version := range []string{"old", "new"} {
		resp := f.pull("clash")
		body := resp.Body.String()
		if !updated || resp.Code != http.StatusOK || !strings.Contains(body, "entry-"+version) ||
			!strings.Contains(body, "group-"+version) || !strings.Contains(resp.Header().Get("Subscription-Userinfo"), fmt.Sprintf("total=%d", 1000*(i+1))) {
			t.Fatalf("第 %d 次订阅应返回完整的 %s 版本，状态码 %d", i+1, version, resp.Code)
		}
	}
}

func TestSubscriptionReadFailures(t *testing.T) {
	f := newSubscriptionFixture(t)
	var failTable string
	if err := f.st.ReadDB().Callback().Query().Before("gorm:query").Register("test:subscription_read_error", func(tx *gorm.DB) {
		if tx.Statement.Table == failTable {
			tx.AddError(errors.New("模拟读取失败"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"nodes", "inbounds", "chain_routes", "external_subs", "sub_templates"} {
		failTable = table
		if resp := f.pull("clash"); resp.Code != http.StatusServiceUnavailable || resp.Header().Get("Subscription-Userinfo") != "" {
			t.Errorf("%s 查询失败仍返回状态码 %d", table, resp.Code)
		}
	}
	if resp := f.pull("base64"); resp.Code != http.StatusOK || resp.Body.Len() == 0 {
		t.Fatal("纯链接订阅不应依赖模板")
	}
	claims := &AuthClaims{SubjectID: f.user.ID, Epoch: f.user.SessionEpoch}
	if _, err := loadPortalProfile(t.Context(), f.st, claims); err != nil {
		t.Fatalf("基础账号不应读取模板列表 %v", err)
	}
	if err := f.st.DB().Model(&f.user).Update("portal_access", store.PortalTemplate).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := loadPortalProfile(t.Context(), f.st, claims); err == nil {
		t.Fatal("用户中心未传递模板读取错误")
	}
	router := chi.NewRouter()
	deps := AdminDeps{Store: f.st}
	registerAdminUserRoutes(router, deps)
	registerAdminPlanRoutes(router, deps)
	failTable = "inbounds"
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/users/%d/uris", f.user.ID), nil),
		httptest.NewRequest(http.MethodPost, "/api/templates/preview", strings.NewReader("{}")),
	} {
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		if resp.Code != http.StatusServiceUnavailable {
			t.Errorf("%s 未返回临时读取错误: %d", req.URL.Path, resp.Code)
		}
	}
}

func TestSubscriptionMissingTemplateFallback(t *testing.T) {
	f := newSubscriptionFixture(t)
	missing := f.tpl.ID + 100
	if err := f.st.DB().Model(&f.plan).Update("client_templates_json", fmt.Sprintf(`{"clash":%d}`, missing)).Error; err != nil {
		t.Fatal(err)
	}
	if resp := f.pull("clash"); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "group-old") {
		t.Fatal("客户端模板被删除后没有回退到套餐默认模板")
	}
}

func TestSubscriptionSelectiveRead(t *testing.T) {
	f := newSubscriptionFixture(t)
	landing := store.Inbound{NodeID: f.inbound.NodeID, Tag: "landing", Name: "landing", Protocol: "vless", ListenPort: 8443, Enabled: true}
	ext := store.ExternalSub{Name: "source", SourceType: "manual_uri", ParsedNodesJSON: `[{"name":"external"}]`, Enabled: true}
	for _, row := range []any{&landing, &ext} {
		if err := f.st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	chain := store.ChainRoute{Name: "pair", DeliveryMode: "client_dialer", TransitInboundID: f.inbound.ID,
		LandingInboundID: landing.ID, HideLandingNode: true, Enabled: true}
	if err := f.st.DB().Create(&chain).Error; err != nil {
		t.Fatal(err)
	}
	// --- 只计入实际读取的记录，区分 SQL 过滤与全量读取后丢弃 ---
	rows := make(map[string]int64)
	if err := f.st.ReadDB().Callback().Query().After("gorm:query").Register("test:subscription_rows", func(tx *gorm.DB) {
		rows[tx.Statement.Table] += tx.RowsAffected
	}); err != nil {
		t.Fatal(err)
	}
	f.user.Plan = f.plan
	f.user.Plan.NodeOverridesJSON = fmt.Sprintf(`{"selected_keys":["ext:%d:0","inb:%d"]}`, ext.ID, f.inbound.ID)
	got := BuildUserNodesIR(t.Context(), f.st, &f.user)
	if len(got) != 2 || got[0].Name != "external" || got[1].Server != "test.invalid" || rows["inbounds"] != 1 {
		t.Fatalf("显式选择的顺序或数量错误，输出 %d 条，读取 %d 条入站", len(got), rows["inbounds"])
	}
	clear(rows)
	f.user.Plan.NodeOverridesJSON = `{"explicit_selection":true,"selected_keys":[]}`
	if got := BuildUserNodesIR(t.Context(), f.st, &f.user); len(got) != 0 || len(rows) != 0 {
		t.Fatal("空选择不应查询节点或外部订阅")
	}
	f.user.Plan.NodeOverridesJSON = "{}"
	got = BuildUserNodesIR(t.Context(), f.st, &f.user)
	if len(got) != 3 || got[0].Name != "entry-old" || got[1].Name != "external" || got[2].Name != "pair" || got[2].DialerProxy != got[0].Name {
		t.Fatal("默认顺序、隐藏落地节点或链路引用错误")
	}
}

func setupC2Fixture(tb testing.TB) (*store.Store, []uint, []uint) {
	tb.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	db := st.DB()
	nodes := make([]store.Node, 200)
	for i := range nodes {
		nodes[i] = store.Node{Name: fmt.Sprintf("n-%d", i), PublicHost: fmt.Sprintf("n%d.invalid", i)}
	}
	if err := db.CreateInBatches(&nodes, 50).Error; err != nil {
		tb.Fatal(err)
	}
	// 前 501 条入站都落在前 2 台节点上，后 499 条分布在其余 198 台节点上
	inbounds := make([]store.Inbound, 1000)
	for i := range inbounds {
		nodeIdx := i % 2
		if i >= 501 {
			nodeIdx = 2 + (i-501)%198
		}
		inbounds[i] = store.Inbound{
			NodeID: nodes[nodeIdx].ID, Tag: fmt.Sprintf("inb-%d", i), Name: fmt.Sprintf("inb-%d", i),
			Protocol: "vless", ListenPort: 10000 + i, Enabled: true,
		}
	}
	if err := db.CreateInBatches(&inbounds, 100).Error; err != nil {
		tb.Fatal(err)
	}
	sameNodeIDs := make([]uint, 501)
	for i := 0; i < 501; i++ {
		sameNodeIDs[i] = inbounds[i].ID
	}
	spreadIDs := make([]uint, 501)
	for i := 0; i < 501; i++ {
		spreadIDs[i] = inbounds[499+i].ID
	}
	return st, sameNodeIDs, spreadIDs
}

func makeSelectedKeysJSON(ids []uint) string {
	var b strings.Builder
	b.WriteString(`{"explicit_selection":true,"selected_keys":[`)
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"inb:%d"`, id)
	}
	b.WriteString(`]}`)
	return b.String()
}

func TestOfflineC2SelectedRowsStats(t *testing.T) {
	st, sameNodeIDs, spreadIDs := setupC2Fixture(t)
	rowCounts := make(map[string]int64)
	queryCounts := make(map[string]int)
	if err := st.ReadDB().Callback().Query().After("gorm:query").Register("test:c2_stats", func(tx *gorm.DB) {
		rowCounts[tx.Statement.Table] += tx.RowsAffected
		queryCounts[tx.Statement.Table]++
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ids  []uint
	}{
		{"499_dup_nodes", sameNodeIDs[:499]},
		{"500_dup_nodes", sameNodeIDs[:500]},
		{"501_dup_nodes", sameNodeIDs[:501]},
		{"501_spread_nodes", spreadIDs[:501]},
	} {
		clear(rowCounts)
		clear(queryCounts)
		user := &store.User{
			Username: "u", UUID: "u-uuid", Enabled: true, SubEnabled: true,
			Plan: store.Plan{NodeOverridesJSON: makeSelectedKeysJSON(tc.ids)},
		}
		got := BuildUserNodesIR(t.Context(), st, user)
		if len(got) != len(tc.ids) {
			t.Fatalf("%s: 输出数量=%d，预期 %d", tc.name, len(got), len(tc.ids))
		}
		t.Logf("%s: inbounds_rows=%d(q=%d) nodes_rows=%d(q=%d)",
			tc.name, rowCounts["inbounds"], queryCounts["inbounds"], rowCounts["nodes"], queryCounts["nodes"])
	}
}

func BenchmarkOfflineC2BuildUserNodesIR(b *testing.B) {
	st, sameNodeIDs, _ := setupC2Fixture(b)
	for _, tc := range []struct {
		name string
		ids  []uint
	}{
		{"499_dup_nodes", sameNodeIDs[:499]},
		{"500_dup_nodes", sameNodeIDs[:500]},
		{"501_dup_nodes", sameNodeIDs[:501]},
	} {
		user := &store.User{
			Username: "u", UUID: "u-uuid", Enabled: true, SubEnabled: true,
			Plan: store.Plan{NodeOverridesJSON: makeSelectedKeysJSON(tc.ids)},
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				got := BuildUserNodesIR(b.Context(), st, user)
				if len(got) != len(tc.ids) {
					b.Fatalf("got %d want %d", len(got), len(tc.ids))
				}
			}
		})
	}
}
