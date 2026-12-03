package sysctl

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// TuningParam describes a single kernel sysctl parameter managed by the TCPFit engine.
type TuningParam struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Category string `json:"category"` // congestion | buffer | queue | connection | memory
	Label    string `json:"label"`
	Note     string `json:"note"`
}

// TuneOptions configures hardware- and BDP-derived server tuning (compatible with Kylin010/tcpfit v0.5.9).
type TuneOptions struct {
	Role           string `json:"role,omitempty"`            // proxy (default) | mixed | bulk
	BWMbps         int    `json:"bw_mbps,omitempty"`         // measured or configured bandwidth in Mbps (0 = auto/link/1000)
	RTTMs          int    `json:"rtt_ms,omitempty"`          // target RTT in ms (default 150)
	EnableInitCWND *bool  `json:"enable_initcwnd,omitempty"` // default true (initcwnd=32 initrwnd=32)
	SaveName       string `json:"save_name,omitempty"`       // optional archive label to save after applying
}

// DerivedPlan holds all BDP/RAM-computed kernel targets and explanations before/after applying.
type DerivedPlan struct {
	Role              string        `json:"role"`
	BWMbps            int           `json:"bw_mbps"`
	RTTMs             int           `json:"rtt_ms"`
	RAMMB             int64         `json:"ram_mb"`
	BDPBytes          int64         `json:"bdp_bytes"`
	BufMaxBytes       int64         `json:"buf_max_bytes"`
	BufMaxReason      string        `json:"buf_max_reason"`
	BufDefaultBytes   int64         `json:"buf_default_bytes"`
	TCPMemPages       [3]int64      `json:"tcp_mem_pages"`
	CongestionControl string        `json:"congestion_control"`
	EnableInitCWND    bool          `json:"enable_initcwnd"`
	Params            []TuningParam `json:"params"`
}

// RecommendedParams is preserved for backwards compatibility with legacy callers/tests.
var RecommendedParams = []struct {
	Key   string
	Value string
	Note  string
}{
	{"net.core.default_qdisc", "fq", "Fair Queue pacing required for BBR"},
	{"net.ipv4.tcp_congestion_control", "bbr", "Enable TCP BBR congestion control"},
	{"net.core.rmem_max", "16777216", "16MB UDP/TCP receive buffer (boosts Hysteria2 QUIC throughput)"},
	{"net.core.wmem_max", "16777216", "16MB UDP/TCP send buffer (boosts Hysteria2 QUIC throughput)"},
	{"net.ipv4.tcp_rmem", "4096 1048576 16777216", "Auto-tuned TCP receive buffer range"},
	{"net.ipv4.tcp_wmem", "4096 1048576 16777216", "Auto-tuned TCP send buffer range"},
	{"net.ipv4.tcp_mtu_probing", "1", "Prevent black-hole MTU drops on international links"},
	{"fs.file-max", "1000000", "Raise system file descriptor ceiling for concurrent connections"},
}

// AllTunedKeys lists all 31 sysctl keys backed up into factory baseline 0000 and inspected by Detect().
var AllTunedKeys = []string{
	"net.core.default_qdisc",
	"net.ipv4.tcp_congestion_control",
	"net.core.rmem_max",
	"net.core.wmem_max",
	"net.core.rmem_default",
	"net.core.wmem_default",
	"net.ipv4.tcp_rmem",
	"net.ipv4.tcp_wmem",
	"net.ipv4.tcp_mem",
	"net.ipv4.tcp_window_scaling",
	"net.ipv4.tcp_moderate_rcvbuf",
	"net.ipv4.tcp_adv_win_scale",
	"net.core.netdev_max_backlog",
	"net.core.netdev_budget",
	"net.core.optmem_max",
	"net.core.somaxconn",
	"net.ipv4.tcp_max_syn_backlog",
	"net.ipv4.tcp_slow_start_after_idle",
	"net.ipv4.tcp_no_metrics_save",
	"net.ipv4.tcp_mtu_probing",
	"net.ipv4.tcp_sack",
	"net.ipv4.tcp_dsack",
	"net.ipv4.tcp_timestamps",
	"net.ipv4.tcp_fastopen",
	"net.ipv4.tcp_syncookies",
	"net.ipv4.tcp_tw_reuse",
	"net.ipv4.tcp_fin_timeout",
	"net.ipv4.tcp_keepalive_time",
	"net.ipv4.ip_local_port_range",
	"vm.min_free_kbytes",
	"fs.file-max",
}

// NormalizeRole sanitizes role input to proxy, mixed, or bulk.
func NormalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "bulk":
		return "bulk"
	case "mixed":
		return "mixed"
	default:
		return "proxy"
	}
}

// CalcBDP calculates Bandwidth-Delay Product in bytes: bw_mbps * 1e6 / 8 * (rtt_ms / 1000).
func CalcBDP(bwMbps, rttMs int) int64 {
	if bwMbps < 1 {
		bwMbps = 100
	}
	if rttMs < 1 {
		rttMs = 150
	}
	return int64(bwMbps) * 125 * int64(rttMs)
}

// CalcTCPMem calculates Linux tcp_mem (in 4KiB pages): low=RAM/16, pressure=RAM/8, max=RAM/4.
func CalcTCPMem(ramMB int64) (low, press, max int64) {
	if ramMB < 256 {
		ramMB = 256
	}
	pg := ramMB * 1024 / 4
	low = pg / 16
	press = pg / 8
	max = pg / 4
	if low < 4096 {
		low = 4096
	}
	if press < 8192 {
		press = 8192
	}
	if max < 16384 {
		max = 16384
	}
	return low, press, max
}

// CalcBufMax derives per-socket max buffer: clamp(2*BDP + 2MB, 4MB, min(256MB, RAM/32)).
func CalcBufMax(bdp int64, ramMB int64) int64 {
	if ramMB < 256 {
		ramMB = 256
	}
	target := bdp*2 + 2_097_152
	capBytes := ramMB * 32768 // RAM/32 = 1/8 of tcp_mem max
	if capBytes > 268_435_456 {
		capBytes = 268_435_456 // 256MB absolute ceiling
	}
	if capBytes < 4_194_304 {
		capBytes = 4_194_304 // 4MB safety floor
	}
	if target < 4_194_304 {
		return 4_194_304
	}
	if target > capBytes {
		return capBytes
	}
	return target
}

// BufMaxReason explains why CalcBufMax chose the returned value.
func BufMaxReason(bdp int64, ramMB int64) string {
	if ramMB < 256 {
		ramMB = 256
	}
	target := bdp*2 + 2_097_152
	capBytes := ramMB * 32768
	if capBytes > 268_435_456 {
		capBytes = 268_435_456
	}
	if target < 4_194_304 {
		return "触底保护 (4 MB 下限)"
	}
	if target > capBytes {
		return fmt.Sprintf("受 tcp_mem 内存预算封顶 (RAM/32 = %d MB)", capBytes/(1024*1024))
	}
	return "2 x BDP + 2 MB 余量"
}

// CalcBufDefault derives default socket buffer by workload role.
func CalcBufDefault(role string, bdp int64) int64 {
	switch NormalizeRole(role) {
	case "bulk":
		if bdp < 1_048_576 {
			return 1_048_576
		}
		if bdp > 8_388_608 {
			return 8_388_608
		}
		return bdp
	case "mixed":
		return 2_097_152
	default: // proxy: keep per-socket default lean for high concurrency
		return 1_048_576
	}
}

// CalcMargin computes safety margin in Mbit below the detected policer inflection point.
func CalcMargin(bwMbps int) int {
	switch {
	case bwMbps <= 30:
		return 1
	case bwMbps <= 60:
		return 2
	case bwMbps <= 100:
		return 5
	case bwMbps <= 300:
		return 10
	case bwMbps <= 600:
		return 15
	case bwMbps <= 1000:
		return 25
	default:
		return 40
	}
}

// CalcBurst computes HTB burst size in bytes (~4ms line rate, min 32KB).
func CalcBurst(rateMbit int) int64 {
	if rateMbit < 1 {
		rateMbit = 1
	}
	b := int64(rateMbit) * 500
	if b < 32768 {
		b = 32768
	}
	return b
}

// CalcStep computes coarse sweep step in Mbit based on bandwidth scale.
func CalcStep(bwMbps int) int {
	switch {
	case bwMbps <= 50:
		return 5
	case bwMbps <= 150:
		return 15
	case bwMbps <= 400:
		return 40
	case bwMbps <= 1000:
		return 100
	case bwMbps <= 2500:
		return 200
	default:
		return 400
	}
}

// EstimateTrafficGB roughly estimates total sweep traffic volume in GB (for user awareness on metered VPS).
func EstimateTrafficGB(bwMbps int) float64 {
	if bwMbps <= 0 {
		return 0
	}
	// ~10 sweep points * ~10s avg * ~65% avg rate
	gb := float64(bwMbps) * 10.0 * 10.0 * 0.65 / 8.0 / 1000.0
	return math.Round(gb*100) / 100
}

// CalcLossPct converts TCP retransmit count into packet loss % using standard 1448B MSS.
func CalcLossPct(retrans int64, goodputMbps float64, durSec int) float64 {
	if retrans <= 0 || goodputMbps <= 0 || durSec <= 0 {
		return 0
	}
	segs := goodputMbps * 1_000_000.0 * float64(durSec) / 8.0 / 1448.0
	if segs < 1 {
		return 0
	}
	pct := (float64(retrans) * 100.0) / segs
	return math.Round(pct*1000) / 1000
}

// ParseTCRateMbit parses tc output rate tokens such as "500Mbit", "1Gbit", "2.5Gbit", "10000Kbit", "1Tbit".
func ParseTCRateMbit(token string) int {
	s := strings.TrimSpace(token)
	if s == "" {
		return 0
	}
	s = strings.TrimRight(s, ",;")
	lower := strings.ToLower(s)
	mult := 0.0
	var numPart string
	switch {
	case strings.HasSuffix(lower, "tbit"):
		mult = 1_000_000
		numPart = s[:len(s)-4]
	case strings.HasSuffix(lower, "gbit"):
		mult = 1000
		numPart = s[:len(s)-4]
	case strings.HasSuffix(lower, "mbit"):
		mult = 1
		numPart = s[:len(s)-4]
	case strings.HasSuffix(lower, "kbit"):
		mult = 0.001
		numPart = s[:len(s)-4]
	case strings.HasSuffix(lower, "bit"):
		mult = 0.000001
		numPart = s[:len(s)-3]
	default:
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(numPart), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return int(math.Round(v * mult))
}

// DeriveParams computes the complete TCPFit sysctl parameter set from hardware RAM, BDP, role, and BBR availability.
func DeriveParams(opts TuneOptions, ramMB int64, bbrAvail bool) DerivedPlan {
	role := NormalizeRole(opts.Role)
	bw := opts.BWMbps
	if bw <= 0 {
		bw = 1000
	}
	if bw > 40000 {
		bw = 40000
	}
	rtt := opts.RTTMs
	if rtt <= 0 {
		rtt = 150
	}
	if rtt > 2000 {
		rtt = 2000
	}
	if ramMB <= 0 {
		ramMB = 1024
	}
	enableIC := true
	if opts.EnableInitCWND != nil {
		enableIC = *opts.EnableInitCWND
	}

	bdp := CalcBDP(bw, rtt)
	bufMax := CalcBufMax(bdp, ramMB)
	bufDef := CalcBufDefault(role, bdp)
	if ramMB <= 384 && bufDef > 524_288 {
		bufDef = 524_288
	}
	if bufDef > bufMax {
		bufDef = bufMax
	}
	memLow, memPress, memMax := CalcTCPMem(ramMB)
	cc := "cubic"
	if bbrAvail {
		cc = "bbr"
	}

	bufMaxStr := strconv.FormatInt(bufMax, 10)
	bufDefStr := strconv.FormatInt(bufDef, 10)
	tcpRmem := fmt.Sprintf("4096 %d %d", bufDef, bufMax)
	tcpWmem := fmt.Sprintf("4096 %d %d", bufDef, bufMax)
	tcpMem := fmt.Sprintf("%d %d %d", memLow, memPress, memMax)

	// Guard vm.min_free_kbytes on tiny RAM VPS (<=512MB) to avoid excessive memory reservation.
	minFreeKB := "32768"
	if ramMB <= 320 {
		minFreeKB = "8192"
	} else if ramMB <= 512 {
		minFreeKB = "16384"
	}

	params := []TuningParam{
		// Congestion control & qdisc
		{"net.core.default_qdisc", "fq", "congestion", "默认队列调度 (qdisc)", "BBR 必需的 Fair Queue 精确发包 pacing"},
		{"net.ipv4.tcp_congestion_control", cc, "congestion", "TCP 拥塞控制算法", "优先启用 BBR 抵抗跨国丢包与高延迟"},

		// Buffers (BDP & RAM derived)
		{"net.core.rmem_max", bufMaxStr, "buffer", "Socket 最大接收缓冲", "由 2×BDP+2MB 与 RAM/32 预算联合推导，同时加速 Hysteria2 QUIC"},
		{"net.core.wmem_max", bufMaxStr, "buffer", "Socket 最大发送缓冲", "由 2×BDP+2MB 与 RAM/32 预算联合推导"},
		{"net.core.rmem_default", bufDefStr, "buffer", "Socket 默认接收缓冲", "按代理高并发/综合/大流角色推导"},
		{"net.core.wmem_default", bufDefStr, "buffer", "Socket 默认发送缓冲", "按代理高并发/综合/大流角色推导"},
		{"net.ipv4.tcp_rmem", tcpRmem, "buffer", "TCP 接收缓冲 (min/def/max)", "动态窗口扩展范围"},
		{"net.ipv4.tcp_wmem", tcpWmem, "buffer", "TCP 发送缓冲 (min/def/max)", "动态发送缓冲扩展范围"},
		{"net.ipv4.tcp_mem", tcpMem, "buffer", "TCP 全局内存页预算", "按物理内存 RAM/16 · RAM/8 · RAM/4 防止 OOM"},

		// Window & Queue
		{"net.ipv4.tcp_window_scaling", "1", "queue", "TCP 窗口缩放 (RFC 7323)", "高 BDP 跨国链路必备大窗口支持"},
		{"net.ipv4.tcp_moderate_rcvbuf", "1", "queue", "接收缓冲自动调节", "允许内核按实际 RTT/带宽动态伸缩窗口"},
		{"net.ipv4.tcp_adv_win_scale", "1", "queue", "通告窗口比例因子", "平衡有效载荷窗口与内核 SKB 开销"},
		{"net.core.netdev_max_backlog", "16384", "queue", "网卡软中断收包队列", "突发流量下减少网卡 RX 队列静默丢包"},
		{"net.core.netdev_budget", "600", "queue", "单次 NAPI 轮询包预算", "提升高吞吐包处理效率（刻意跳过不兼容新内核的 budget_usecs）"},
		{"net.core.optmem_max", "65536", "queue", "辅助控制缓冲上限", "提升 socket ancillary 缓冲容量"},
		{"net.core.somaxconn", "8192", "queue", "全连接 Accept 队列上限", "支撑高并发代理连接突发"},
		{"net.ipv4.tcp_max_syn_backlog", "8192", "queue", "半连接 SYN 队列上限", "防止高并发建连时 SYN 溢出"},

		// Startup & Loss recovery
		{"net.ipv4.tcp_slow_start_after_idle", "0", "connection", "空闲后禁用慢启动", "保持长连接热窗口，代理复用不掉速"},
		{"net.ipv4.tcp_no_metrics_save", "0", "connection", "保留路由 TCP 度量缓存", "允许内核复用历史 RTT/SSTHRESH 度量"},
		{"net.ipv4.tcp_mtu_probing", "1", "connection", "开启 PMTU 黑洞探测", "修复国际/PPPoE 链路黑洞丢包"},
		{"net.ipv4.tcp_sack", "1", "connection", "选择性确认 (SACK)", "丢包时仅重传缺失分段，避免整窗重发"},
		{"net.ipv4.tcp_dsack", "1", "connection", "重复确认 (D-SACK)", "帮助拥塞算法准确识别伪重传"},
		{"net.ipv4.tcp_timestamps", "1", "connection", "TCP 时间戳 (PAWS/RTT)", "精确测量 RTT 供 BBR 采样与防序列号回绕"},
		{"net.ipv4.tcp_fastopen", "3", "connection", "TCP Fast Open (双端)", "客户端+服务端均开启 TFO 减少首包 RTT"},

		// Connection lifecycle & Memory safety
		{"net.ipv4.tcp_syncookies", "1", "memory", "SYN Cookie 防护", "SYN 队列满时抵御泛洪攻击"},
		{"net.ipv4.tcp_tw_reuse", "1", "memory", "TIME_WAIT 端口安全复用", "高并发出站代理复用短连接端口"},
		{"net.ipv4.tcp_fin_timeout", "15", "memory", "FIN_WAIT_2 超时 (秒)", "加速回收半关闭僵尸连接"},
		{"net.ipv4.tcp_keepalive_time", "600", "memory", "Keepalive 探测周期 (秒)", "及时清理断网死连接释放内存"},
		{"net.ipv4.ip_local_port_range", "1024 65535", "memory", "本地临时端口范围", "将出站可用端口扩展至 64K 级"},
		{"vm.min_free_kbytes", minFreeKB, "memory", "内核最小保留空闲内存", "防止网卡高吞吐突发分配时触发原子内存耗尽"},
		{"fs.file-max", "1000000", "memory", "系统文件描述符上限", "支撑大规模并发代理连接与套接字"},
	}

	return DerivedPlan{
		Role:              role,
		BWMbps:            bw,
		RTTMs:             rtt,
		RAMMB:             ramMB,
		BDPBytes:          bdp,
		BufMaxBytes:       bufMax,
		BufMaxReason:      BufMaxReason(bdp, ramMB),
		BufDefaultBytes:   bufDef,
		TCPMemPages:       [3]int64{memLow, memPress, memMax},
		CongestionControl: cc,
		EnableInitCWND:    enableIC,
		Params:            params,
	}
}
