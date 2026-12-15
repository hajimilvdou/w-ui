package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

func TestOfflineWizardPortSuggestions(t *testing.T) {
	st, send := offlineAdminRouter(t, func(router chi.Router, deps AdminDeps) {
		deps.Hub = hub.NewHub(deps.Store)
		registerWizardRoutes(router, deps)
	})
	// --- 离线节点，关闭域名检测，不读取本机环境 ---
	node := store.Node{Name: "offline", BrutalConfigJSON: `{"custom_ports":[{"enabled":true,"listen_port":39443}]}`}
	if err := st.DB().Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Inbound{NodeID: node.ID, Name: "reserved", Tag: "reserved", Protocol: "vless", ListenPort: 443, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	const path = "wizard/preflight"
	if err := st.DB().Create(&store.Inbound{NodeID: node.ID, Tag: "both", Protocol: "socks5",
		ListenPort: 20001, SettingsJSON: `{"udp":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Create(&store.Inbound{NodeID: node.ID, Tag: "datagram", Protocol: "hysteria2", ListenPort: 20002}).Error; err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{1, 4, 10} {
		payload := fmt.Sprintf(`{"node_id":%d,"check_sni":false,"port_count":%d}`, node.ID, count)
		res := send(http.MethodPost, path, payload, http.StatusOK)
		var reply struct {
			Ports      []int            `json:"suggested_ports"`
			ByProtocol map[string]int   `json:"suggested_port_map"`
			Checked    bool             `json:"env_checked"`
			Listeners  map[string][]int `json:"db_listeners"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &reply); err != nil || reply.Checked || len(reply.Ports) != count || len(reply.ByProtocol) != 8 {
			t.Fatalf("候选数量或检测状态异常 %v", err)
		}
		tcp, udp := reply.Listeners["tcp"], reply.Listeners["udp"]
		slices.Sort(tcp)
		slices.Sort(udp)
		if !slices.Equal(tcp, []int{443, 20001, 39443}) || !slices.Equal(udp, []int{20001, 20002}) {
			t.Fatalf("传输协议识别错误 %v", reply.Listeners)
		}
		used := map[int]bool{443: true, 39443: true, 20001: true, 20002: true}
		for proto, port := range reply.ByProtocol {
			if port < 1 || port > 65535 || used[port] {
				t.Fatalf("%s 分配了冲突或无效端口 %d", proto, port)
			}
			used[port] = true
		}
	}
	send(http.MethodPost, path, `{"node_id":"invalid","check_sni":false}`, http.StatusBadRequest)
	if err := st.DB().Migrator().DropTable(&store.Inbound{}); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, path, fmt.Sprintf(`{"node_id":%d,"check_sni":false}`, node.ID), http.StatusInternalServerError)
}

func TestOfflineWizardIdlePort(t *testing.T) {
	for _, expected := range []bool{true, false} {
		result := wizardIdlePort(30000, "udp", expected)
		if result["passed"] != !expected || result["detail"].(map[string]any)["port_free"] != !expected {
			t.Fatalf("未监听时部署后检查结果错误 %v", expected)
		}
	}
}

func TestOfflineWizardPortState(t *testing.T) {
	// --- 安装了 nft 命令不能推断端口是否空闲，也不能据此宣布规则已放行 ---
	env := checker.EnvCheckResult{FirewallBackend: "nftables", ListeningTCP: []int{39443}}
	free := wizardLocalPort(env, 39443, "udp", false, false)
	if free["passed"] != true || free["detail"].(map[string]any)["port_free"] != true {
		t.Fatalf("同号 TCP 监听不占用 UDP 端口: %v", free)
	}
	if wizardLocalPort(env, 39443, "udp", true, false)["passed"] != false || wizardLocalPort(env, 39443, "udp", false, true)["passed"] != false {
		t.Fatal("已部署的入口尚未监听，不能按空闲端口通过")
	}
	busy := wizardLocalPort(env, 39443, "tcp", false, false)
	if busy["passed"] != false || busy["detail"].(map[string]any)["owned"] != false {
		t.Fatalf("未提示其他程序占用端口: %v", busy)
	}
	managed := wizardLocalPort(env, 39443, "tcp", true, true)
	info := managed["detail"].(map[string]any)
	if managed["passed"] != false || info["needs_firewall_open"] != true || info["firewall_active"] != false || info["needs_ufw_open"] != false {
		t.Fatalf("未正确区分规则未知和防火墙已启用: %v", managed)
	}
	env.FirewallBackend = "none"
	if wizardLocalPort(env, 39443, "tcp", true, true) != nil {
		t.Fatal("已监听的 TCP 入口仍需后续检查")
	}
}
