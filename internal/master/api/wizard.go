package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

var defaultWizardSNICandidates = []string{
	"aws.amazon.com",
	"learn.microsoft.com",
	"addons.mozilla.org",
	"www.yahoo.com",
	"www.bing.com",
}

// registerWizardRoutes wires Drool Mode preflight, human-in-the-loop check gates, and atomic batch user creation.
func registerWizardRoutes(pr interface {
	Post(pattern string, h http.HandlerFunc)
}, deps AdminDeps) {
	pr.Post("/api/wizard/preflight", handleWizardPreflight(deps.Store, deps.Hub))
	pr.Post("/api/wizard/check-task", handleWizardCheckTask(deps.Store, deps.Hub))
	pr.Post("/api/users/batch", handleBatchCreateUsers(deps))
}

// --- 只返回端口，监听参数留在服务端。部署后仅核对指定端口的入站 ---
func wizardListeners(db *gorm.DB, nodeID uint, port int) (map[string][]int, error) {
	q := db.Model(&store.Inbound{}).Select("protocol", "listen_port", "settings_json").Where("node_id = ? AND enabled = ?", nodeID, true)
	if port != 0 {
		q = q.Where("listen_port = ?", port)
	}
	// --- 配置可能内嵌证书，逐条解析，避免在体检时同时保留整批配置 ---
	rows, err := q.Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ports := map[string][]int{"tcp": {}, "udp": {}}
	for rows.Next() {
		var row store.Inbound
		if err := rows.Scan(&row.Protocol, &row.ListenPort, &row.SettingsJSON); err != nil {
			return nil, err
		}
		spec := inboundPortSpec(&row)
		tcp, udp := spec.ListenerTransports()
		if tcp {
			ports["tcp"] = append(ports["tcp"], spec.ListenPort)
		}
		if udp {
			ports["udp"] = append(ports["udp"], spec.ListenPort)
		}
	}
	return ports, rows.Err()
}

func handleWizardPreflight(st *store.Store, h *hub.Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			NodeID    uint  `json:"node_id"`
			CheckSNI  *bool `json:"check_sni"`
			PortCount int   `json:"port_count"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "体检参数无效")
			return
		}
		if req.PortCount <= 0 || req.PortCount > 20 {
			req.PortCount = 10
		}
		doCheckSNI := true
		if req.CheckSNI != nil {
			doCheckSNI = *req.CheckSNI
		}

		var node store.Node
		var err error
		if req.NodeID > 0 {
			err = st.DB().WithContext(ctx).First(&node, req.NodeID).Error
		} else {
			err = st.DB().WithContext(ctx).Order("is_standalone desc, id asc").First(&node).Error
		}
		if err != nil {
			writeErr(w, http.StatusNotFound, "尚未找到可用服务器节点，请先接入一台服务器")
			return
		}

		online := h.IsNodeOnline(node.ID)

		listeners, err := wizardListeners(st.ReadDB().WithContext(ctx), node.ID, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取节点端口失败，请稍后重新体检")
			return
		}
		for _, cp := range protocol.ParseNodeBrutalConfig(node.BrutalConfigJSON).CustomPorts {
			if cp.Enabled {
				listeners["tcp"] = append(listeners["tcp"], cp.ListenPort)
			}
		}
		dbPorts := append(slices.Clone(listeners["tcp"]), listeners["udp"]...)
		slices.Sort(dbPorts)
		dbPorts = slices.Compact(dbPorts)

		var (
			envRes     checker.EnvCheckResult
			envChecked bool
			sniResults []checker.SNICheckResult
			wg         sync.WaitGroup
		)

		wg.Add(1)
		go func() {
			defer wg.Done()
			if online {
				cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if cr, err := h.SendCommand(cmdCtx, node.ID, "check_env", nil); err == nil && cr != nil && cr.OK && len(cr.Output) > 0 {
					if json.Unmarshal(cr.Output, &envRes) == nil {
						envChecked = true
						return
					}
				}
			}
			if node.IsStandalone {
				envRes = checker.InspectHostEnv()
				envChecked = true
			}
		}()

		if doCheckSNI {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if online {
					cmdCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
					defer cancel()
					if cr, err := h.SendCommand(cmdCtx, node.ID, "check_sni", map[string]any{"domains": defaultWizardSNICandidates}); err == nil && cr != nil && cr.OK && len(cr.Output) > 0 {
						var parsed []checker.SNICheckResult
						if json.Unmarshal(cr.Output, &parsed) == nil && len(parsed) > 0 {
							sniResults = parsed
							return
						}
					}
				}
				if !node.IsStandalone {
					return
				}
				sniCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				sniResults = checker.CheckBatch(sniCtx, defaultWizardSNICandidates, 3500*time.Millisecond)
			}()
		}

		wg.Wait()

		preferredTCP := []int{443, 39443, 39453, 39463, 39473, 39483, 39493, 39503, 20443, 8443, 20543, 20643, 20743, 20843, 20943}
		preferredUDP := []int{39443, 39543, 20443, 8443, 20643}
		// --- 候选列表可以只请求几个端口，协议映射仍需为每种协议单独分配 ---
		tcpProtos := []string{"vless", "anytls", "trojan", "vmess", "ss2022", "socks5", "http"}
		suggestedTCP := checker.PickFreePortsForEnv(envRes, dbPorts, preferredTCP, max(req.PortCount, len(tcpProtos)), "tcp")
		reserved := append(slices.Clone(dbPorts), suggestedTCP...)
		suggestedUDP := checker.PickFreePortsForEnv(envRes, reserved, preferredUDP, 1, "udp")
		if len(suggestedTCP) < len(tcpProtos) || len(suggestedUDP) == 0 {
			writeErr(w, http.StatusConflict, "可用端口不足，无法为各协议分配独立端口")
			return
		}
		portMap := make(map[string]int, len(tcpProtos)+1)
		ufwAllowedMap := make(map[string]bool, len(tcpProtos)+1)
		for i, k := range tcpProtos {
			p := suggestedTCP[i]
			portMap[k] = p
			ufwAllowedMap[k] = checker.IsPortAllowedByUFW(envRes, p, "tcp")
		}
		hy2Port := suggestedUDP[0]
		portMap["hysteria2"] = hy2Port
		ufwAllowedMap["hysteria2"] = checker.IsPortAllowedByUFW(envRes, hy2Port, "udp")

		recommendedSNI := ""
		for _, item := range sniResults {
			if item.Recommended && !item.IsCloudflare {
				recommendedSNI = item.Domain
				break
			}
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"node": map[string]any{
				"id":                  node.ID,
				"name":                node.Name,
				"region_code":         node.RegionCode,
				"public_host":         node.PublicHost,
				"public_ipv4":         node.PublicIPv4,
				"public_ipv6":         node.PublicIPv6,
				"has_ipv4":            node.HasIPv4,
				"has_ipv6":            node.HasIPv6,
				"is_standalone":       node.IsStandalone,
				"online":              online,
				"monthly_quota_bytes": node.MonthlyQuotaBytes,
				"quota_reset_day":     node.QuotaResetDay,
			},
			"env":                envRes,
			"env_checked":        envChecked,
			"db_used_ports":      dbPorts,
			"db_listeners":       listeners,
			"suggested_ports":    suggestedTCP[:min(req.PortCount, len(suggestedTCP))],
			"suggested_port_map": portMap,
			"ufw_port_allowed":   ufwAllowedMap,
			"sni_candidates":     sniResults,
			"recommended_sni":    recommendedSNI,
		})
	}
}

// --- 部署前空闲是候选端口，部署后空闲意味着尚未监听 ---
func wizardIdlePort(port int, proto string, expected bool) map[string]any {
	status, message := "pass", fmt.Sprintf("本机端口 %d/%s 空闲，请另行核对云安全组。", port, strings.ToUpper(proto))
	if expected {
		status, message = "warn", fmt.Sprintf("节点端口 %d/%s 尚未监听，请核对配置下发和启动状态。", port, strings.ToUpper(proto))
	}
	return map[string]any{
		"passed": !expected, "status": status, "message": message,
		"detail": map[string]any{"port": port, "protocol": proto, "listening": false, "port_free": !expected},
	}
}

func handleWizardCheckTask(st *store.Store, h *hub.Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			Task             string `json:"task"`
			NodeID           uint   `json:"node_id"`
			Domain           string `json:"domain"`
			ExpectCloudflare bool   `json:"expect_cloudflare"`
			ExpectedIP       string `json:"expected_ip"`
			Port             int    `json:"port"`
			Protocol         string `json:"protocol"` // tcp | udp
			ExpectListening  bool   `json:"expect_listening"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Task) == "" {
			writeErr(w, http.StatusBadRequest, "缺少 task 参数")
			return
		}

		switch strings.ToLower(strings.TrimSpace(req.Task)) {
		case "check_agent_online":
			if req.NodeID == 0 {
				writeErr(w, http.StatusBadRequest, "缺少 node_id")
				return
			}
			var node store.Node
			if err := st.DB().WithContext(ctx).First(&node, req.NodeID).Error; err != nil {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "fail",
					"message": "找不到该服务器记录，请先生成安装命令。",
				})
				return
			}
			online := h.IsNodeOnline(node.ID)
			if online {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  true,
					"status":  "pass",
					"message": fmt.Sprintf("太棒了！服务器「%s」已成功连线并在线待命！", node.Name),
					"detail": map[string]any{
						"node_id":     node.ID,
						"public_ipv4": node.PublicIPv4,
						"public_ipv6": node.PublicIPv6,
						"has_ipv4":    node.HasIPv4,
						"has_ipv6":    node.HasIPv6,
					},
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"passed":  false,
				"status":  "fail",
				"message": "还没有收到这台 VPS 的心跳连线哦。请确认已在目标机器执行完安装命令且面板端口可被访问，等 5 秒后再点一次检查。",
				"detail":  map[string]any{"node_id": node.ID, "online": false},
			})

		case "check_dns":
			host := normalizeWizardDomain(req.Domain)
			if host == "" {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "fail",
					"message": "请先填写你的域名（例如 cf.example.com），再点检查。",
				})
				return
			}
			lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
			if err != nil || len(addrs) == 0 {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "fail",
					"message": fmt.Sprintf("暂时查不到「%s」的 DNS 记录。请确认已在域名商或 Cloudflare 添加 A/AAAA 记录，等待 15~60 秒生效后再点检查。", host),
					"detail":  map[string]any{"domain": host, "resolved_ips": []string{}},
				})
				return
			}
			ips := make([]string, 0, len(addrs))
			cfIPs := make([]string, 0)
			for _, a := range addrs {
				s := a.IP.String()
				if !slices.Contains(ips, s) {
					ips = append(ips, s)
				}
				if checker.IsCloudflareIP(s) && !slices.Contains(cfIPs, s) {
					cfIPs = append(cfIPs, s)
				}
			}

			if req.ExpectCloudflare {
				if len(cfIPs) > 0 && len(cfIPs) != len(ips) {
					writeJSON(w, 200, map[string]any{"passed": false, "status": "warn", "message": "解析结果同时包含 Cloudflare 和其他地址，请核对 A、AAAA 记录及代理状态。"})
					return
				}
				if len(cfIPs) > 0 {
					if req.Port != 0 {
						if !slices.Contains([]int{443, 2053, 2083, 2087, 2096, 8443}, req.Port) {
							writeJSON(w, 200, map[string]any{"passed": false, "status": "warn", "message": "请选择 Cloudflare 支持的 HTTPS 端口。"})
							return
						}
						// --- 只验证解析出的边缘证书，不能据此推断源站可用 ---
						dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: 4 * time.Second}, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
						conn, e := dialer.DialContext(ctx, "tcp", net.JoinHostPort(cfIPs[0], strconv.Itoa(req.Port)))
						if e != nil {
							writeJSON(w, 200, map[string]any{"passed": false, "status": "warn", "message": "已识别 Cloudflare，边缘 TLS 连接或证书校验失败，请确认代理端口、证书状态及主控网络。"})
							return
						}
						conn.Close()
					}
					writeJSON(w, http.StatusOK, map[string]any{
						"passed":  true,
						"status":  "pass",
						"message": fmt.Sprintf("域名「%s」解析至 Cloudflare 边缘地址 (%s)。源站连通性需另行核对。", host, strings.Join(cfIPs, ", ")),
						"detail": map[string]any{
							"domain":        host,
							"resolved_ips":  ips,
							"is_cloudflare": true,
							"cf_ips":        cfIPs,
						},
					})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "warn",
					"message": fmt.Sprintf("域名「%s」已解析到 %s，但还不是 Cloudflare 代理网段！请到 Cloudflare DNS 页面点亮该记录的「橙色小黄云 (Proxied)」，等 30 秒再点检查。", host, strings.Join(ips, ", ")),
					"detail": map[string]any{
						"domain":        host,
						"resolved_ips":  ips,
						"is_cloudflare": false,
					},
				})
				return
			}

			expectedIP := strings.TrimSpace(req.ExpectedIP)
			var expectedIPs []string
			if expectedIP != "" {
				expectedIPs = append(expectedIPs, expectedIP)
			} else if req.NodeID > 0 {
				var node store.Node
				if st.DB().WithContext(ctx).First(&node, req.NodeID).Error == nil {
					if node.PublicIPv4 != "" {
						expectedIPs = append(expectedIPs, node.PublicIPv4)
					}
					if node.PublicIPv6 != "" {
						expectedIPs = append(expectedIPs, node.PublicIPv6)
					}
				}
			}

			matched := len(expectedIPs) == 0
			for _, ip := range ips {
				if slices.Contains(expectedIPs, ip) {
					matched = true
					break
				}
			}
			if matched {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  true,
					"status":  "pass",
					"message": fmt.Sprintf("检查通过！域名「%s」已正确解析到 %s。", host, strings.Join(ips, ", ")),
					"detail": map[string]any{
						"domain":        host,
						"resolved_ips":  ips,
						"is_cloudflare": len(cfIPs) > 0,
					},
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"passed":  false,
				"status":  "warn",
				"message": fmt.Sprintf("域名「%s」当前解析到了 %s，与所选 VPS 地址 (%s) 不一致。请检查 A/AAAA 记录是否填对。", host, strings.Join(ips, ", "), strings.Join(expectedIPs, " / ")),
				"detail": map[string]any{
					"domain":       host,
					"resolved_ips": ips,
					"expected_ips": expectedIPs,
				},
			})

		case "check_port", "check_tcp_port", "check_udp_port":
			if req.Port <= 0 || req.Port > 65535 {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "fail",
					"message": "端口号无效（需在 1 ~ 65535 之间）。",
				})
				return
			}
			proto := strings.ToLower(strings.TrimSpace(req.Protocol))
			if proto == "" {
				if strings.ToLower(req.Task) == "check_udp_port" {
					proto = "udp"
				} else {
					proto = "tcp"
				}
			}

			if proto != "tcp" && proto != "udp" {
				writeErr(w, http.StatusBadRequest, "端口协议必须为 TCP 或 UDP")
				return
			}
			var node store.Node
			if req.NodeID > 0 {
				_ = st.DB().WithContext(ctx).First(&node, req.NodeID).Error
			} else {
				_ = st.DB().WithContext(ctx).Order("is_standalone desc, id asc").First(&node).Error
			}

			var envRes checker.EnvCheckResult
			envOK := false
			if node.ID > 0 && h.IsNodeOnline(node.ID) {
				cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				cr, err := h.SendCommand(cmdCtx, node.ID, "check_env", nil)
				cancel()
				if err == nil && cr != nil && cr.OK && len(cr.Output) > 0 && json.Unmarshal(cr.Output, &envRes) == nil {
					envOK = true
				}
			} else if node.IsStandalone {
				envRes = checker.InspectHostEnv()
				envOK = true
			}

			var dbInbCount int
			if node.ID > 0 {
				listeners, err := wizardListeners(st.ReadDB().WithContext(ctx), node.ID, req.Port)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "无法核对节点端口占用情况")
					return
				}
				dbInbCount = len(listeners[proto])
			}

			if !envOK {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "warn",
					"message": fmt.Sprintf("目标服务器「%s」当前离线或未返回环境信息，无法检测本机端口 %d/%s 占用与防火墙状态。请先确保服务器 Agent 在线后再点检查。", firstNonEmptyStr(node.Name, "未命名节点"), req.Port, strings.ToUpper(proto)),
					"detail": map[string]any{
						"port":     req.Port,
						"protocol": proto,
						"offline":  true,
					},
				})
				return
			}

			listening := false
			if proto == "udp" {
				listening = slices.Contains(envRes.ListeningUDP, req.Port)
			} else {
				listening = slices.Contains(envRes.ListeningTCP, req.Port)
			}

			// --- 旧客户端的环境快照只能作为线索，不能确定云安全组或运行时规则 ---
			if !checker.IsPortAllowedByFirewall(envRes, req.Port, proto) {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "warn",
					"message": fmt.Sprintf("未确认 %d/%s 的本机放行规则，请在服务管理中打开网络诊断。", req.Port, strings.ToUpper(proto)),
					"detail": map[string]any{
						"port":                req.Port,
						"protocol":            proto,
						"firewall_backend":    envRes.FirewallBackend,
						"firewall_active":     true,
						"needs_firewall_open": true,
						"ufw_active":          envRes.UFWActive,
						"needs_ufw_open":      true,
						"can_auto_open":       false,
					},
				})
				return
			}

			// Case 1: Port is already occupied by a non-W-UI service before deployment.
			if listening && dbInbCount == 0 {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "warn",
					"message": fmt.Sprintf("检测到本机端口 %d/%s 已被其他服务（如 Nginx/系统程序）占用！建议换用上方推荐的空闲端口，避免启动冲突。", req.Port, strings.ToUpper(proto)),
					"detail": map[string]any{
						"port":      req.Port,
						"protocol":  proto,
						"listening": true,
						"owned":     false,
					},
				})
				return
			}

			// Case 2: Port is actively listening for a W-UI inbound (post-deploy reachability probe).
			if listening && dbInbCount > 0 {
				if proto == "udp" {
					writeJSON(w, http.StatusOK, map[string]any{
						"passed":  true,
						"status":  "pass",
						"message": fmt.Sprintf("检查通过！本机已正常监听 %d/UDP。因 UDP 协议无握手回包，请确保云厂商安全组已放行 UDP %d。", req.Port, req.Port),
						"detail": map[string]any{
							"port":      req.Port,
							"protocol":  "udp",
							"listening": true,
							"owned":     true,
						},
					})
					return
				}
				remote, version, configErr := h.NetworkPeer(node.ID)
				if version != node.ConfigVersion || configErr != "" || node.MonitorOnly {
					writeJSON(w, 200, map[string]any{"passed": false, "status": "warn", "message": "请等待节点配置生效后重新诊断。"})
					return
				}
				ip := networkPeer(node, remote)
				result := tcpReachability(ctx, ip, req.Port)
				if result == "unverified" {
					writeJSON(w, 200, map[string]any{"passed": false, "status": "warn", "message": "已监听，缺少可验证的外部检查点。"})
					return
				}
				targetHost := ip.String()
				if result != "failed" {
					writeJSON(w, http.StatusOK, map[string]any{
						"passed":  true,
						"status":  "pass",
						"message": fmt.Sprintf("公网连通测试通过！%s:%d (TCP) 已正常监听且外部可直连。", targetHost, req.Port),
						"detail": map[string]any{
							"port":      req.Port,
							"protocol":  "tcp",
							"listening": true,
							"reachable": true,
							"host":      targetHost,
						},
					})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  false,
					"status":  "warn",
					"message": fmt.Sprintf("本机已在监听 %d/TCP，但主控未能连接 %s:%d，请检查 TCP %d 的本机规则、云安全组和路由。", req.Port, targetHost, req.Port, req.Port),
					"detail": map[string]any{
						"port":      req.Port,
						"protocol":  "tcp",
						"listening": true,
						"reachable": false,
						"host":      targetHost,
					},
				})
				return
			}

			writeJSON(w, http.StatusOK, wizardIdlePort(req.Port, proto, req.ExpectListening || dbInbCount > 0))

		case "check_bbr":
			var node store.Node
			if req.NodeID > 0 {
				_ = st.DB().WithContext(ctx).First(&node, req.NodeID).Error
			} else {
				_ = st.DB().WithContext(ctx).Order("is_standalone desc, id asc").First(&node).Error
			}
			var envRes checker.EnvCheckResult
			if node.ID > 0 && h.IsNodeOnline(node.ID) {
				cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				cr, err := h.SendCommand(cmdCtx, node.ID, "check_env", nil)
				cancel()
				if err == nil && cr != nil && cr.OK && len(cr.Output) > 0 {
					_ = json.Unmarshal(cr.Output, &envRes)
				}
			} else if node.IsStandalone {
				envRes = checker.InspectHostEnv()
			}
			if envRes.BBREnabled {
				writeJSON(w, http.StatusOK, map[string]any{
					"passed":  true,
					"status":  "pass",
					"message": fmt.Sprintf("内核已开启 BBR（当前 %s / %s，UDP 缓冲 %d MB），网络状态优秀！", envRes.BBRControl, firstNonEmptyStr(envRes.DefaultQdisc, "default"), envRes.RmemMaxBytes/(1024*1024)),
					"detail":  envRes,
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"passed":  false,
				"status":  "warn",
				"message": fmt.Sprintf("当前拥塞控制为 %s（未开启 BBR），建议点击上方「一键开启 BBR + UDP 优化」按钮提升跨网速度。", firstNonEmptyStr(envRes.BBRControl, "未知")),
				"detail":  envRes,
			})

		default:
			writeErr(w, http.StatusBadRequest, "不支持的检查任务类型: "+req.Task)
		}
	}
}

var errWizardPlanInUse = errors.New("此套餐已有用户，已停止重复开户。请到用户管理核对账号，若未收到初始密码可重置密码")

// --- 向导专用套餐只开一批账号。预检节省密码计算，事务内复查处理并发重试 ---
func requireEmptyWizardPlan(db *gorm.DB, planID uint) error {
	var users []store.User
	result := db.Select("id").Where("plan_id = ?", planID).Limit(1).Find(&users)
	if result.Error != nil {
		return result.Error
	}
	if len(users) > 0 {
		return errWizardPlanInUse
	}
	return nil
}

func handleBatchCreateUsers(deps AdminDeps) http.HandlerFunc {
	st := deps.Store
	h := deps.Hub
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req struct {
			PlanID           uint   `json:"plan_id"`
			Prefix           string `json:"prefix"`
			Count            int    `json:"count"`
			ExpireDays       int    `json:"expire_days"`
			NeverExpire      bool   `json:"never_expire"`
			Remark           string `json:"remark"`
			ExactSingle      bool   `json:"exact_single"` // When count==1, use exact Prefix if unused
			RequireEmptyPlan bool   `json:"require_empty_plan"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json payload")
			return
		}
		if req.PlanID == 0 {
			writeErr(w, http.StatusBadRequest, "请先指定绑定的套餐 ID")
			return
		}
		if req.Count < 1 || req.Count > 50 {
			writeErr(w, http.StatusBadRequest, "批量开户人数必须在 1 ~ 50 之间")
			return
		}
		prefix := strings.TrimSpace(req.Prefix)
		if prefix == "" {
			prefix = "user"
		}

		db := st.DB().WithContext(ctx)
		if err := requirePlan(db, req.PlanID); err != nil {
			writePlanError(w, err)
			return
		}
		if req.RequireEmptyPlan {
			if err := requireEmptyWizardPlan(db, req.PlanID); err != nil {
				writePlanError(w, err)
				return
			}
		}

		// Pre-generate credentials & bcrypt hashes OUTSIDE the SQLite transaction so we never
		// hold the single SQLite writer lock during CPU-bound password hashing.
		type preparedCred struct {
			plainPwd string
			pwHash   string
			subTok   string
			uid      string
		}
		creds := make([]preparedCred, 0, req.Count)
		for i := 0; i < req.Count; i++ {
			plainPwd, err := protocol.GenerateSecureToken(6)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "生成密码失败: "+err.Error())
				return
			}
			if len(plainPwd) > 12 {
				plainPwd = plainPwd[:12]
			}
			pwHash, err := HashPassword(plainPwd)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "密码加密失败: "+err.Error())
				return
			}
			subTok, err := protocol.GenerateSecureToken(16)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "生成订阅令牌失败: "+err.Error())
				return
			}
			creds = append(creds, preparedCred{
				plainPwd: plainPwd,
				pwHash:   pwHash,
				subTok:   subTok,
				uid:      uuid.NewString(),
			})
		}

		type createdItem struct {
			User     store.User
			Password string
		}
		created := make([]createdItem, 0, req.Count)

		_, err := createPlanUsers(db, req.PlanID, req.ExpireDays, req.NeverExpire, func(tx *gorm.DB, plan store.Plan, expAt *time.Time) error {
			if req.RequireEmptyPlan {
				if err := requireEmptyWizardPlan(tx, plan.ID); err != nil {
					return err
				}
			}
			var existingNames []string
			if err := tx.Model(&store.User{}).Where("username LIKE ?", prefix+"%").Pluck("username", &existingNames).Error; err != nil {
				return err
			}
			used := make(map[string]bool, len(existingNames))
			for _, name := range existingNames {
				used[strings.ToLower(name)] = true
			}

			seq := 1
			nextUsername := func() string {
				if req.Count == 1 && req.ExactSingle && !used[strings.ToLower(prefix)] {
					used[strings.ToLower(prefix)] = true
					return prefix
				}
				for {
					cand := fmt.Sprintf("%s%02d", prefix, seq)
					seq++
					if !used[strings.ToLower(cand)] {
						used[strings.ToLower(cand)] = true
						return cand
					}
				}
			}

			for i := 0; i < req.Count; i++ {
				uname := nextUsername()
				c := creds[i]
				u := store.User{
					Username:     uname,
					Nickname:     uname,
					Remark:       strings.TrimSpace(req.Remark),
					PasswordHash: c.pwHash,
					UUID:         c.uid,
					SubToken:     c.subTok,
					PlanID:       plan.ID,
					ExpireAt:     expAt,
					Enabled:      true,
					SubEnabled:   true,
				}
				if err := requireSingleWrite(tx.Create(&u)); err != nil {
					return err
				}
				u.Plan = plan
				created = append(created, createdItem{User: u, Password: c.plainPwd})
			}
			return nil
		})
		if err != nil {
			writePlanError(w, err)
			return
		}

		// Sync all connected Agents once cleanly so every protocol (including static-auth SOCKS5/HTTP & AnyTLS)
		// recognizes all newly created users immediately.
		if h != nil {
			go h.BroadcastConfigSync(context.Background())
		}

		userPath := st.GetSetting(ctx, store.SettingUserPath, "")
		subOrigin := ResolveSubscriptionOrigin(ctx, st, deps.HTTPSRuntime, deps.SubIPCert, r)

		out := make([]map[string]any, 0, len(created))
		for _, item := range created {
			subURL := subOrigin + "/s/" + item.User.SubToken
			out = append(out, map[string]any{
				"id":              item.User.ID,
				"username":        item.User.Username,
				"nickname":        item.User.Nickname,
				"password":        item.Password,
				"uuid":            item.User.UUID,
				"sub_token":       item.User.SubToken,
				"sub_url":         subURL,
				"clash_url":       subURL + "?t=clash",
				"surge_url":       subURL + "?t=surge",
				"singbox_url":     subURL + "?t=singbox",
				"base64_url":      subURL + "?t=base64",
				"user_portal_url": subOrigin + userPath,
				"expire_at":       item.User.ExpireAt,
			})
		}

		writeUserDetails(w, http.StatusCreated, map[string]any{
			"count":     len(out),
			"plan_id":   req.PlanID,
			"plan_name": created[0].User.Plan.Name,
			"users":     out,
		})
	}
}

func normalizeWizardDomain(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.TrimSuffix(u.Hostname(), ".")
		}
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.Split(s, "/")[0]
	return strings.TrimSuffix(strings.TrimSpace(s), ".")
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
