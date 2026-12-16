package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/agent/firewall"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestOfflineNetworkPolicy(t *testing.T) {
	st, send := offlineAdminRouter(t, func(r chi.Router, d AdminDeps) { registerAdminSettingsRoutes(r, d); registerAdminNodeRoutes(r, d) })
	node := store.Node{Name: "offline"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	check := func(version int64, on bool) {
		t.Helper()
		c, err := hub.BuildNodeConfig(t.Context(), st, node.ID)
		if err != nil || c.AutoFirewall != on || c.Version != version {
			t.Fatalf("配置版本或策略错误 %+v %v", c, err)
		}
	}
	check(1, true)
	path := fmt.Sprintf("nodes/%d", node.ID)
	send("PUT", "settings", `{"auto_firewall":"no"}`, 400)
	send("PUT", "settings", `{"auto_firewall":"false"}`, 200)
	check(2, false)
	send("PUT", path, `{"firewall_mode":"on"}`, 200)
	check(3, true)
	send("PUT", "settings", `{"auto_firewall":"true"}`, 200)
	check(3, true)
	send("PUT", path, `{"firewall_mode":"invalid"}`, 400)
	send("PUT", path, `{"monitor_only":true}`, 200)
	check(4, false)
}

// --- 快速开通使用精简回执，普通创建使用完整回执。验证两者下发的端口集合和单机覆盖。 ---
func TestOfflineNetworkCreationModes(t *testing.T) {
	for _, path := range []string{"inbounds?summary=1", "inbounds"} {
		t.Run(path, func(t *testing.T) {
			st, send := offlineAdminRouter(t, func(r chi.Router, d AdminDeps) {
				registerAdminInboundRoutes(r, d)
				registerAdminNodeRoutes(r, d)
			})
			node := store.Node{Name: "offline"}
			if err := st.DB().Create(&node).Error; err != nil {
				t.Fatal(err)
			}
			send("POST", path, fmt.Sprintf(`{"NodeID":%d,"Name":"demo","Tag":"demo","Protocol":"http","ListenPort":8100,"Enabled":true}`, node.ID), 201)
			check := func(want []firewall.Port) {
				t.Helper()
				cfg, err := hub.BuildNodeConfig(t.Context(), st, node.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got := firewall.Desired(cfg, nil); !slices.Equal(got, want) {
					t.Fatalf("实际端口 %v，预期 %v", got, want)
				}
			}
			ports := []firewall.Port{{Number: 8100, Protocol: "tcp", Family: 4}, {Number: 8100, Protocol: "tcp", Family: 6}}
			check(ports)
			server := fmt.Sprintf("nodes/%d", node.ID)
			send("PUT", server, `{"firewall_mode":"off"}`, 200)
			check(nil)
			send("PUT", server, `{"firewall_mode":"on"}`, 200)
			check(ports)
			send("PUT", server, `{"firewall_mode":""}`, 200)
			check(ports)
		})
	}
}

func TestOfflineNetworkRules(t *testing.T) {
	v4 := firewall.Port{Number: 443, Protocol: "tcp", Family: 4}
	v6 := firewall.Port{Number: 443, Protocol: "tcp", Family: 6}
	rules := map[firewall.Port]string{v4: "managed"}
	check := func(proto string, ipv4, ipv6 bool, want string) {
		t.Helper()
		if got := localPortStatus(rules, 443, proto, ipv4, ipv6); got != want {
			t.Fatalf("规则状态 %q，应为 %q", got, want)
		}
	}
	check("tcp", true, true, "ipv4_only")
	check("tcp", true, false, "managed")
	check("tcp", false, true, "unknown")
	rules[v6] = "existing"
	check("tcp", true, true, "existing")
	check("udp", true, true, "unknown")
	delete(rules, v4)
	check("tcp", true, true, "ipv6_only")
	check("tcp", false, false, "unknown")
}

func TestOfflineNetworkPeer(t *testing.T) {
	node := store.Node{PublicIPv4: "1.2.3.4"}
	if !networkPeer(node, "1.2.3.4:123").IsValid() || networkPeer(node, "1.2.3.5:123").IsValid() {
		t.Fatal("未核实连接来源")
	}
	node.PublicIPv4 = "127.0.0.1"
	if networkPeer(node, "127.0.0.1:123").IsValid() {
		t.Fatal("允许了本机地址")
	}
	in := store.Inbound{TLSMode: "reality", SettingsJSON: `{"streamSettings":{"realitySettings":{"target":"demo.workers.dev:443"}}}`}
	if realityTarget(in) != "demo.workers.dev:443" {
		t.Fatal("漏检高级设置")
	}
	in.SNIOrDomain = "primary.invalid"
	if realityTarget(in) != in.SNIOrDomain {
		t.Fatal("显式 SNI 应优先")
	}
}

// --- 固定后缀在本地即可判定。只改限速无需重审域名，重新启用仍需核对 ---
func TestOfflineInboundTargetEdit(t *testing.T) {
	st, send := offlineInboundRouter(t)
	node := store.Node{Name: "test"}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	in := store.Inbound{NodeID: node.ID, Name: "existing", Tag: "existing", Protocol: "vless", ListenPort: 443, Enabled: true, TLSMode: "reality", SNIOrDomain: "demo.workers.dev", SettingsJSON: "{}"}
	if err := st.DB().Create(&in).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/%d", in.ID)
	send("PUT", path, `{"settings_patch":{"tcpBrutal":{"enabled":false}}}`, 200)
	send("PUT", path, `{"enabled":false}`, 200)
	send("PUT", path, `{"enabled":true}`, 400)
}
