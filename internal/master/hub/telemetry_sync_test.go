package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
	"w-ui/pkg/protocol"
)

func telemetryTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(testutil.TempDir(t), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetSetting(t.Context(), store.SettingProbeEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	return st
}

// --- 通过内存 HTTP 请求验证完整报文，异常输入不能让在线节点丢失身份 ---
func TestOfflineRegistrationBody(t *testing.T) {
	st := telemetryTestStore(t)
	h := NewHub(st)
	request := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ws/agent/register", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeAgentHTTP(w, r)
		return w
	}
	const limit = protocol.RegistrationLimit
	for _, name := range []string{"extra", "trailing", "oversize", "duplicate", "folded", "escaped", "null", "invalidUTF8", "valid"} {
		t.Run(name, func(t *testing.T) {
			token, err := protocol.GenerateSecureToken(24)
			if err != nil {
				t.Fatal(err)
			}
			node := store.Node{Name: name, Secret: t.Name(), InstallTokenHash: protocol.HashToken(token)}
			if err := st.DB().Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			ac := &agentConn{nodeID: node.ID, done: make(chan struct{})}
			h.agents[node.ID] = ac
			encoded, err := json.Marshal(protocol.RegisterRequest{InstallToken: token, HasIPv4: true})
			if err != nil {
				t.Fatal(err)
			}
			body := string(encoded)
			prefix := strings.TrimSuffix(body, "}")
			switch name {
			case "extra":
				body += "{}"
			case "trailing":
				body += "!"
			case "oversize":
				body += strings.Repeat(" ", limit+1-len(body))
			case "duplicate", "folded", "escaped":
				key := map[string]string{"duplicate": "install_token", "folded": "INSTALL_TOKEN", "escaped": `install_\u0074oken`}[name]
				body = prefix + `,"` + key + `":"` + token + `"}`
			case "null":
				body = prefix + `,"install_token":null}`
			case "invalidUTF8":
				body = prefix + `,"extra":"` + string([]byte{0xff}) + `"}`
			case "valid":
				body = prefix + `,"future":{"enabled":true}}`
				body += strings.Repeat(" ", limit-len(body))
			}
			w := request(body)
			var got store.Node
			if err := st.DB().First(&got, node.ID).Error; err != nil {
				t.Fatal(err)
			}
			if name != "valid" {
				if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), node.Secret) ||
					got.Secret != node.Secret || got.SecretHash != node.SecretHash || got.InstallTokenHash != node.InstallTokenHash ||
					got.HasIPv4 != node.HasIPv4 || !h.isCurrentAgent(ac) {
					t.Errorf("异常注册请求影响了节点身份或回显凭据，状态码 %d", w.Code)
				}
				return
			}
			var reply protocol.RegisterResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.NodeID != node.ID ||
				reply.NodeSecret == "" || reply.NodeSecret != got.Secret || got.InstallTokenHash != "" || h.isCurrentAgent(ac) {
				t.Fatal("边界内的合法注册未正确提交")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Error("注册凭据回复未禁用缓存")
			}
			if request(body).Code != http.StatusNotFound {
				t.Fatal("已提交的令牌被再次使用")
			}
		})
	}
}

// --- 离线模拟首次地址补报与重新注册，只在内存中比较两端的桥接身份 ---
func TestOfflineLandingIdentity(t *testing.T) {
	st := telemetryTestStore(t)
	db := st.DB()
	h := NewHub(st)
	ctx := t.Context()
	generate := func() string {
		t.Helper()
		value, err := protocol.GenerateSecureToken(24)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	token := generate()
	landing := store.Node{Name: "landing", ConfigVersion: 4, Secret: generate(), InstallTokenHash: protocol.HashToken(token)}
	transit := store.Node{Name: "transit", ConfigVersion: 8}
	for _, node := range []*store.Node{&landing, &transit} {
		if err := db.Create(node).Error; err != nil {
			t.Fatal(err)
		}
	}
	entry := store.Inbound{NodeID: transit.ID, Tag: "entry", Protocol: "socks5", TLSMode: "none", ListenPort: 10001}
	exit := store.Inbound{NodeID: landing.ID, Tag: "exit", Protocol: "anytls", TLSMode: "tls", SNIOrDomain: "landing.invalid", ListenPort: 10002}
	for _, item := range []*store.Inbound{&entry, &exit} {
		if err := db.Create(item).Error; err != nil {
			t.Fatal(err)
		}
	}
	route := store.ChainRoute{Name: "chain", TransitNodeID: transit.ID, TransitInboundID: entry.ID, LandingNodeID: landing.ID, LandingInboundID: exit.ID}
	if err := db.Create(&route).Error; err != nil {
		t.Fatal(err)
	}
	ac := &agentConn{nodeID: landing.ID, done: make(chan struct{})}
	h.agents[landing.ID] = ac
	enableFailure := func(enabled bool) {
		t.Helper()
		sql := "DROP TRIGGER stop_transit"
		if enabled {
			sql = "CREATE TRIGGER stop_transit BEFORE UPDATE OF config_version ON nodes WHEN OLD.name='transit' BEGIN SELECT RAISE(IGNORE); END"
		}
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	read := func(id uint) store.Node {
		t.Helper()
		var node store.Node
		if err := db.First(&node, id).Error; err != nil {
			t.Fatal(err)
		}
		return node
	}
	const ipv6 = "2001:db8::7"
	enableFailure(true)
	h.syncNodeMetadata(ctx, ac, protocol.TelemetryPushPayload{PublicIPv6: ipv6})
	if read(landing.ID).PublicIPv6 != "" || ac.metadata.saved.ipv6 != "" {
		t.Fatal("中转版本写入失败后地址未回滚")
	}
	enableFailure(false)
	h.syncNodeMetadata(ctx, ac, protocol.TelemetryPushPayload{})
	h.syncNodeMetadata(ctx, ac, protocol.TelemetryPushPayload{PublicIPv4: "invalid", PublicIPv6: "2001:db8::8"})
	if node := read(landing.ID); node.PublicIPv6 != ipv6 || node.PublicIPv4 != "" || read(transit.ID).ConfigVersion != 9 {
		t.Fatal("补报地址未正确重试，或未生效的地址触发了额外同步")
	}
	checkBridge := func(host string, version int64) string {
		t.Helper()
		source, err := BuildNodeConfig(ctx, st, transit.ID)
		if err != nil || source.Version != version || len(source.ChainOutbounds) != 1 || source.ChainOutbounds[0].TargetHost != host {
			t.Fatalf("中转地址或版本错误，构建错误 %v", err)
		}
		var auth struct {
			Password string `json:"password"`
		}
		if json.Unmarshal(source.ChainOutbounds[0].SettingsJSON, &auth) != nil || auth.Password == "" {
			t.Fatal("缺少桥接凭据")
		}
		target, err := BuildNodeConfig(ctx, st, landing.ID)
		if err != nil || len(target.Users) != 1 || target.Users[0].UserID != 0 || target.Users[0].UUID != auth.Password {
			t.Fatal("落地和中转身份不一致")
		}
		return auth.Password
	}
	old := checkBridge(ipv6, 9)
	ipv4 := netip.AddrFrom4([4]byte{192, 0, 2, 4}).String()
	req := protocol.RegisterRequest{InstallToken: token, PublicIPv4: ipv4}
	enableFailure(true)
	reply, status, _ := h.registerAgentCredentials(ctx, req)
	failed := read(landing.ID)
	if status != http.StatusInternalServerError || reply.NodeSecret != "" || failed.Secret != landing.Secret || failed.InstallTokenHash != landing.InstallTokenHash ||
		failed.PublicIPv4 != "" || failed.ConfigVersion != 4 || !h.isCurrentAgent(ac) || read(transit.ID).ConfigVersion != 9 {
		t.Fatal("注册失败必须保留旧连接、凭据和可重试的安装令牌")
	}
	enableFailure(false)
	reply, status, _ = h.registerAgentCredentials(ctx, req)
	saved := read(landing.ID)
	if status != http.StatusOK || reply.NodeSecret == "" || reply.NodeSecret != saved.Secret || saved.Secret == landing.Secret ||
		saved.InstallTokenHash != "" || saved.ConfigVersion != 5 || h.isCurrentAgent(ac) || checkBridge(ipv4, 10) == old {
		t.Fatal("重新注册未同步切换地址、身份和版本")
	}
	if _, status, _ := h.registerAgentCredentials(ctx, req); status != http.StatusNotFound || read(transit.ID).ConfigVersion != 10 {
		t.Fatal("安装令牌被重复消费")
	}
}

func TestTelemetryReconnectDropsOldCounters(t *testing.T) {
	h := NewHub(telemetryTestStore(t))
	old := &agentConn{nodeID: 1, done: make(chan struct{})}
	h.agents[1] = old
	h.liveStates[1] = &NodeLiveState{
		Online:        true,
		LastTelemetry: protocol.TelemetryPushPayload{OnlineUsers: 7, NetUpBps: 100, ActiveConns: 11},
		UserSpeeds:    map[uint]protocol.UserLiveSpeed{1: {UpBps: 100}},
		SpeedHistory:  []LiveSpeedPoint{{UpBps: 100}},
	}
	h.registerAgent(t.Context(), &agentConn{nodeID: 1}, store.Node{ID: 1})
	h.recordTelemetry(t.Context(), old, protocol.TelemetryPushPayload{NodeID: 1, OnlineUsers: 5})
	st := h.liveStates[1]
	if !st.Online || len(st.SpeedHistory) != 1 || len(st.UserSpeeds) != 0 ||
		st.LastTelemetry.OnlineUsers != 0 || st.LastTelemetry.NetUpBps != 0 || st.LastTelemetry.ActiveConns != 0 {
		t.Fatal("重连应保留历史曲线，清空上次连接的实时统计")
	}
}

func TestTelemetryRetryOnceAndPreserveManualSettings(t *testing.T) {
	st := telemetryTestStore(t)
	ctx := t.Context()
	node := store.Node{Name: "test", RegionCode: "AUTO", PublicIPv6: "2001:db8::9"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	h := NewHub(st)
	ac := &agentConn{nodeID: node.ID}
	h.agents[node.ID] = ac
	send := func(data protocol.TelemetryPushPayload) {
		t.Helper()
		frame, err := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", data)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.handleCurrentAgentFrame(ctx, ac, frame); err != nil {
			t.Fatal(err)
		}
	}
	// --- 首帧写盘失败，之后 Agent 不再重发地址和地区 ---
	failing, writes := true, 0
	if err := st.DB().Callback().Update().Before("gorm:update").Register("test:telemetry_failure", func(tx *gorm.DB) {
		writes++
		if failing {
			tx.AddError(errors.New("temporary failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	send(protocol.TelemetryPushPayload{OS: "TestOS", Arch: "amd64", CountryCode: "ca", PublicIPv6: "2001:db8::8"})
	failing = false
	writes = 0
	send(protocol.TelemetryPushPayload{})
	send(protocol.TelemetryPushPayload{})
	var got store.Node
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil {
		t.Fatal(err)
	}
	if writes != 1 || got.OSInfo != "TestOS" || got.Arch != "amd64" || got.RegionCode != "CA" || got.PublicIPv6 != node.PublicIPv6 {
		t.Errorf("补写失败或覆盖手工设置: 写入次数=%d，系统=%q，架构=%q，地区=%q", writes, got.OSInfo, got.Arch, got.RegionCode)
	}
	send(protocol.TelemetryPushPayload{Arch: "arm64"})
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil || got.Arch != "arm64" {
		t.Fatalf("同一连接的架构变更未同步: %q, %v", got.Arch, err)
	}
	if err := st.DB().Model(&node).Updates(map[string]any{"public_ipv6": "::1", "has_ipv6": false}).Error; err != nil {
		t.Fatal(err)
	}
	send(protocol.TelemetryPushPayload{PublicIPv6: "2001:db8::7", CountryCode: "DE"})
	if err := st.ReadDB().First(&got, node.ID).Error; err != nil || got.PublicIPv6 != "2001:db8::7" || !got.HasIPv6 || got.RegionCode != "CA" {
		t.Fatalf("未按当前占位值补全地址和协议栈，或覆盖了已有地区: %v", err)
	}
}
