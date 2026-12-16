package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/agent/checker"
	"w-ui/internal/agent/firewall"
	"w-ui/internal/master/store"
)

type networkRow struct {
	ID        uint   `json:"id"`
	Port      int    `json:"port"`
	Protocol  string `json:"protocol"`
	Hop       string `json:"hop,omitempty"`
	Listening bool   `json:"listening"`
	Local     string `json:"local"`
	External  string `json:"external"`
	Domain    string `json:"domain,omitempty"`
	Risk      string `json:"risk,omitempty"`
}

type networkReport struct {
	Backend string          `json:"backend"`
	Warning string          `json:"warning,omitempty"`
	Auto    bool            `json:"auto"`
	Pending bool            `json:"pending,omitempty"`
	Managed []firewall.Port `json:"managed"`
	Rows    []networkRow    `json:"rows"`
}

// --- 公网检查只连接已认证 Agent 的真实对端，目标须与登记的公网地址和生效入口一致 ---
func networkPeer(node store.Node, remote string) netip.Addr {
	ap, err := netip.ParseAddrPort(remote)
	ip := ap.Addr().Unmap()
	if err != nil || node.IsStandalone || !checker.PublicEndpoint(ip) {
		return netip.Addr{}
	}
	for _, v := range []string{node.PublicIPv4, node.PublicIPv6} {
		if addr, err := netip.ParseAddr(v); err == nil && addr.Unmap() == ip {
			return ip
		}
	}
	return netip.Addr{}
}

func tcpReachability(ctx context.Context, ip netip.Addr, port int) string {
	if !ip.IsValid() {
		return "unverified"
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
	if err != nil {
		if ctx.Err() != nil {
			return "unverified"
		}
		return "failed"
	}
	conn.Close()
	if ip.Is4() {
		return "ipv4"
	}
	return "ipv6"
}

// --- 按实际监听的地址族核对。同一入口可以一边已有规则，另一边由面板托管。 ---
func localPortStatus(rules map[firewall.Port]string, port int, proto string, v4, v6 bool) string {
	a, b := rules[firewall.Port{Number: port, Protocol: proto, Family: 4}], rules[firewall.Port{Number: port, Protocol: proto, Family: 6}]
	switch {
	case v4 && v6 && a != "" && b == "":
		return "ipv4_only"
	case v4 && v6 && b != "" && a == "":
		return "ipv6_only"
	case v4 && a == "existing" || v6 && b == "existing":
		return "existing"
	case v4 && a == "managed" || v6 && b == "managed":
		return "managed"
	default:
		return "unknown"
	}
}

func networkCheck(deps AdminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		db := deps.Store.ReadDB().WithContext(ctx)
		var node store.Node
		if id == 0 || db.First(&node, id).Error != nil {
			writeErr(w, 404, "未找到服务器")
			return
		}
		remote, version, configErr := deps.Hub.NetworkPeer(id)
		result := networkReport{Rows: []networkRow{}, Auto: node.ManagesPorts(deps.Store.GetSetting(ctx, store.SettingAutoFirewall, "false") == "true")}
		switch {
		case remote == "":
			result.Warning = "服务器离线，请检查 Agent 服务和主控连接"
		case configErr != "":
			result.Warning = "节点配置未确认，请在服务管理中检查配置回执与 Agent 日志"
		case version != node.ConfigVersion:
			result.Pending = true
			result.Warning = "正在等待 Agent 应用配置"
		}
		if result.Warning != "" {
			writeJSON(w, 200, result)
			return
		}
		var entries []store.Inbound
		if !node.MonitorOnly {
			q := db.Where("node_id = ? AND enabled = ?", id, true)
			if selected := r.URL.Query()["entry"]; len(selected) > 0 {
				ids := make([]uint, len(selected))
				for i, value := range selected {
					ids[i] = parseID(value)
				}
				q = q.Where("id IN ?", ids)
			}
			if err := q.Order("id").Find(&entries).Error; err != nil {
				writeErr(w, 500, "读取入口失败")
				return
			}
		}
		var status struct {
			Firewall firewall.Report
			Env      checker.EnvCheckResult
		}
		cmd, err := deps.Hub.SendCommand(ctx, id, "network_status", nil)
		if err != nil || cmd == nil || !cmd.OK || json.Unmarshal(cmd.Output, &status) != nil || status.Env.FirewallBackend == "" {
			writeErr(w, 502, "未获取网络状态，请检查 Agent 版本、连接及权限")
			return
		}
		// --- 只汇报同一连接、同一配置的诊断结果。慢任务期间入口也可能被修改 ---
		current := func() bool {
			peer, applied, lastErr := deps.Hub.NetworkPeer(id)
			var latest store.Node
			if err := db.Select("config_version").First(&latest, id).Error; err != nil {
				writeErr(w, http.StatusServiceUnavailable, "无法核对服务器配置，请重新检查")
				return false
			}
			if peer != remote || applied != version || lastErr != "" || latest.ConfigVersion != version {
				writeErr(w, http.StatusConflict, "诊断期间服务器配置发生变化，请重新检查")
				return false
			}
			return true
		}
		if !current() {
			return
		}
		env, fw := status.Env, status.Firewall
		result.Backend, result.Warning, result.Managed = env.FirewallBackend, fw.Warning, fw.Managed
		if fw.Backend != "" {
			result.Backend = fw.Backend
		}
		ip := networkPeer(node, remote)
		// --- 同一域名只查一次。UDP 静默不代表被拦截 ---
		rules := make(map[firewall.Port]string, len(fw.Managed)+len(fw.Existing))
		for _, p := range fw.Managed {
			rules[p] = "managed"
		}
		for _, p := range fw.Existing {
			rules[p] = "existing"
		}
		var work []func()
		domains := map[string]*checker.CDNRiskResult{}
		for _, in := range entries {
			spec := inboundPortSpec(&in)
			tcp, udp, listen := spec.ListenerNetworks()
			v4, v6 := spec.EntryIPMode.WildcardFamilies(listen)
			domain := realityTarget(in)
			if domain != "" && domains[domain] == nil {
				risk := new(checker.CDNRiskResult)
				domains[domain] = risk
				work = append(work, func() { *risk = checker.CheckDomainCDNRisk(ctx, domain) })
			}
			for _, proto := range []string{"tcp", "udp"} {
				if proto == "tcp" && !tcp || proto == "udp" && !udp {
					continue
				}
				ports := env.ListeningTCP
				if proto == "udp" {
					ports = env.ListeningUDP
				}
				_, listening := slices.BinarySearch(ports, in.ListenPort)
				row := networkRow{ID: in.ID, Port: in.ListenPort, Protocol: proto, Listening: listening, External: "unverified", Local: "unknown", Domain: domain}
				if proto == "udp" {
					row.Hop = in.PortHopRange
					row.External = "udp"
				}
				switch {
				case result.Backend == "none":
					row.Local = "none"
				case result.Auto:
					row.Local = localPortStatus(rules, row.Port, proto, v4, v6)
				case checker.IsPortAllowedByFirewall(env, row.Port, proto):
					row.Local = "existing"
				}
				result.Rows = append(result.Rows, row)
				idx := len(result.Rows) - 1
				if row.Listening && proto == "tcp" && (ip.Is4() && v4 || ip.Is6() && v6) {
					work = append(work, func() {
						result.Rows[idx].External = tcpReachability(ctx, ip, row.Port)
					})
				}
			}
		}
		var wg sync.WaitGroup
		jobs := make(chan func(), len(work))
		for _, f := range work {
			jobs <- f
		}
		close(jobs)
		for range min(len(work), 6) {
			wg.Go(func() {
				for f := range jobs {
					if ctx.Err() == nil {
						f()
					}
				}
			})
		}
		wg.Wait()
		if ctx.Err() != nil {
			writeErr(w, http.StatusGatewayTimeout, "本次诊断超时，请稍后重新检查")
			return
		}
		if len(work) > 0 && !current() {
			return
		}
		for i, row := range result.Rows {
			if risk := domains[row.Domain]; risk != nil {
				result.Rows[i].Risk = risk.Reason
			}
		}
		writeJSON(w, 200, result)
	}
}
