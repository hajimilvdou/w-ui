package sysctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const nativeSinkMagic = "WUITCPFIT1"

// PublicPeer describes a global public iperf3 test server from tcpfit's curated peer list.
type PublicPeer struct {
	ID     string  `json:"id"`
	Region string  `json:"region"`
	Label  string  `json:"label"`
	Host   string  `json:"host"`
	Port   int     `json:"port"`
	RTTMs  float64 `json:"rtt_ms"`
	Online bool    `json:"online"`
	Kind   string  `json:"kind"` // iperf3 | wui_node
}

// DefaultPublicPeers mirrors Kylin010/tcpfit's 18 global public iperf3 peers.
var DefaultPublicPeers = []PublicPeer{
	{ID: "lw-nyc", Region: "US", Label: "Leaseweb New York", Host: "speedtest.nyc1.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-wdc", Region: "US", Label: "Leaseweb Washington DC", Host: "speedtest.wdc2.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-mia", Region: "US", Label: "Leaseweb Miami", Host: "speedtest.mia11.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-chi", Region: "US", Label: "Leaseweb Chicago", Host: "speedtest.chi11.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-dal", Region: "US", Label: "Leaseweb Dallas", Host: "speedtest.dal13.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-phx", Region: "US", Label: "Leaseweb Phoenix", Host: "speedtest.phx1.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-lax", Region: "US", Label: "Leaseweb Los Angeles", Host: "speedtest.lax12.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-sfo", Region: "US", Label: "Leaseweb San Francisco", Host: "speedtest.sfo12.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-sea", Region: "US", Label: "Leaseweb Seattle", Host: "speedtest.sea11.us.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-fra", Region: "EU", Label: "Leaseweb Frankfurt", Host: "speedtest.fra1.de.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-ams", Region: "EU", Label: "Leaseweb Amsterdam", Host: "speedtest.ams1.nl.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-lon", Region: "EU", Label: "Leaseweb London", Host: "speedtest.lon1.uk.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-sin", Region: "AP", Label: "Leaseweb Singapore", Host: "speedtest.sin1.sg.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-hkg", Region: "AP", Label: "Leaseweb Hong Kong", Host: "speedtest.hkg12.hk.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-tyo", Region: "AP", Label: "Leaseweb Tokyo", Host: "speedtest.tyo11.jp.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "lw-syd", Region: "AP", Label: "Leaseweb Sydney", Host: "speedtest.syd12.au.leaseweb.net", Port: 5201, Kind: "iperf3"},
	{ID: "cv-lon", Region: "EU", Label: "Clouvider London", Host: "lon.speedtest.clouvider.net", Port: 5201, Kind: "iperf3"},
	{ID: "cv-nyc", Region: "US", Label: "Clouvider New York", Host: "nyc.speedtest.clouvider.net", Port: 5201, Kind: "iperf3"},
}

// BenchResult captures one TCP measurement run (native Go TCP_INFO or iperf3 -J).
type BenchResult struct {
	Engine      string  `json:"engine"` // native_tcp_info | iperf3
	Streams     int     `json:"streams"`
	DurationSec int     `json:"duration_sec"`
	GoodputMbps float64 `json:"goodput_mbps"`
	Retrans     int64   `json:"retrans"`
	SegsOut     int64   `json:"segs_out"`
	LossPct     float64 `json:"loss_pct"`
	RTTMs       float64 `json:"rtt_ms"`
	BytesSent   int64   `json:"bytes_sent"`
	Verdict     string  `json:"verdict"`
}

// SweepPoint records one candidate rate step during a TCPFit policer inflection sweep.
type SweepPoint struct {
	RateMbit    int     `json:"rate_mbit"` // 0 means unshaped baseline
	Phase       string  `json:"phase"`     // unshaped | coarse | recheck | fine
	GoodputMbps float64 `json:"goodput_mbps"`
	Retrans     int64   `json:"retrans"`
	LossPct     float64 `json:"loss_pct"`
	RTTMs       float64 `json:"rtt_ms"`
	Clean       bool    `json:"clean"`
	Verdict     string  `json:"verdict"`
}

// TaskRequest configures an async TCPFit measurement/tuning job.
type TaskRequest struct {
	Mode        string `json:"mode"`         // probe | sweep | verify | auto
	PeerKind    string `json:"peer_kind"`    // wui_node | iperf3
	PeerHost    string `json:"peer_host"`    // target host or IP
	PeerPort    int    `json:"peer_port"`    // target port (default 5201 for iperf3)
	PeerToken   string `json:"peer_token"`   // auth token for wui_node native sink
	PeerLabel   string `json:"peer_label"`   // human-readable peer display name
	Role        string `json:"role"`         // proxy | mixed | bulk
	RTTMs       int    `json:"rtt_ms"`       // optional RTT override
	MaxBWMbps   int    `json:"max_bw_mbps"`  // optional sweep ceiling override
	DurationSec int    `json:"duration_sec"` // per-step duration (default 6s for sweep, 8s for probe/verify)
	ApplyResult bool   `json:"apply_result"` // whether sweep/auto should persist recommended shaper
	ForceSweep  bool   `json:"force_sweep"`  // in auto mode, always run policer sweep even if unshaped loss is low
}

// TaskState holds the real-time live status and final results of an async TCPFit task.
type TaskState struct {
	TaskID               string       `json:"task_id"`
	Mode                 string       `json:"mode"`
	Status               string       `json:"status"` // idle | running | done | error | canceled
	Stage                string       `json:"stage"`
	ProgressPct          int          `json:"progress_pct"`
	PeerLabel            string       `json:"peer_label"`
	Engine               string       `json:"engine"`
	StartedAt            string       `json:"started_at"`
	FinishedAt           string       `json:"finished_at,omitempty"`
	TrafficMB            float64      `json:"traffic_mb"`
	Logs                 []string     `json:"logs"`
	Error                string       `json:"error,omitempty"`
	UnshapedProbe        *BenchResult `json:"unshaped_probe,omitempty"`
	VerifySingle         *BenchResult `json:"verify_single,omitempty"`
	VerifyMulti          *BenchResult `json:"verify_multi,omitempty"`
	SweepPoints          []SweepPoint `json:"sweep_points,omitempty"`
	LossThresholdPct     float64      `json:"loss_threshold_pct,omitempty"`
	PolicerDetected      bool         `json:"policer_detected"`
	InflectionMbit       int          `json:"inflection_mbit,omitempty"`
	RecommendedShapeMbit int          `json:"recommended_shape_mbit,omitempty"`
	AppliedShapeMbit     int          `json:"applied_shape_mbit,omitempty"`
	Derived              *DerivedPlan `json:"derived,omitempty"`
	Summary              string       `json:"summary,omitempty"`
	SavedArchiveID       string       `json:"saved_archive_id,omitempty"`
}

// SinkInfo describes an active ephemeral native TCP bench sink listener on this Agent.
type SinkInfo struct {
	Port      int    `json:"port"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

type nativeSink struct {
	mu       sync.Mutex
	ln       net.Listener
	port     int
	token    string
	expires  time.Time
	cancelFn context.CancelFunc
}

func (s *nativeSink) start(preferredPort int, token string, ttlSec int) (*SinkInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()

	if ttlSec <= 0 || ttlSec > 900 {
		ttlSec = 600
	}
	if len(token) < 8 {
		token = fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	if len(token) > 32 {
		token = token[:32]
	}

	ports := []int{}
	if preferredPort > 1024 && preferredPort <= 65535 {
		ports = append(ports, preferredPort)
	}
	// Prefer 39980..39989 which sit cleanly inside common W-UI firewall ranges (39000:40000).
	for p := 39980; p <= 39989; p++ {
		if p != preferredPort {
			ports = append(ports, p)
		}
	}

	var ln net.Listener
	var boundPort int
	var lastErr error
	for _, p := range ports {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err == nil {
			ln = l
			boundPort = p
			break
		}
		lastErr = err
	}
	if ln == nil {
		return nil, fmt.Errorf("无法绑定临时测速接收端口: %v", lastErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ttlSec)*time.Second)
	s.ln = ln
	s.port = boundPort
	s.token = token
	s.expires = time.Now().UTC().Add(time.Duration(ttlSec) * time.Second)
	s.cancelFn = cancel

	expectedHeader := nativeSinkMagic + ":" + token + "\n"
	go func() {
		defer func() {
			s.mu.Lock()
			if s.ln == ln {
				s.stopLocked()
			}
			s.mu.Unlock()
		}()
		go func() {
			<-ctx.Done()
			_ = ln.Close()
		}()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleNativeSinkConn(ctx, conn, expectedHeader)
		}
	}()

	return &SinkInfo{
		Port:      boundPort,
		Token:     token,
		ExpiresAt: s.expires.Format(time.RFC3339),
	}, nil
}

func (s *nativeSink) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *nativeSink) stopLocked() {
	if s.cancelFn != nil {
		s.cancelFn()
		s.cancelFn = nil
	}
	if s.ln != nil {
		_ = s.ln.Close()
		s.ln = nil
	}
	s.port = 0
	s.token = ""
}

func handleNativeSinkConn(ctx context.Context, conn net.Conn, expectedHeader string) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	hdr := make([]byte, len(expectedHeader))
	if _, err := io.ReadFull(conn, hdr); err != nil || string(hdr) != expectedHeader {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	buf := make([]byte, 128*1024)
	doneCh := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-doneCh:
		}
	}()
	_, _ = io.CopyBuffer(io.Discard, conn, buf)
	close(doneCh)
}

// StartSink starts an ephemeral authenticated native TCP sink on this Agent.
func (t *Tuner) StartSink(port int, token string, ttlSec int) (*SinkInfo, error) {
	return t.sink.start(port, token, ttlSec)
}

// StopSink tears down any active ephemeral TCP sink on this Agent.
func (t *Tuner) StopSink() {
	t.sink.stop()
}

// PickPeers probes all 18 public iperf3 peers in parallel using TCP connect RTT and returns sorted results.
func (t *Tuner) PickPeers(ctx context.Context) []PublicPeer {
	out := make([]PublicPeer, len(DefaultPublicPeers))
	copy(out, DefaultPublicPeers)

	var wg sync.WaitGroup
	sem := make(chan struct{}, 9)
	for i := range out {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			dialer := net.Dialer{Timeout: 2500 * time.Millisecond}
			start := time.Now()
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(out[idx].Host, strconv.Itoa(out[idx].Port)))
			if err != nil {
				out[idx].Online = false
				out[idx].RTTMs = 9999
				return
			}
			_ = conn.Close()
			out[idx].Online = true
			out[idx].RTTMs = math.Round(float64(time.Since(start).Microseconds())/100.0) / 10.0
		}(i)
	}
	wg.Wait()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].RTTMs < out[j].RTTMs
	})
	return out
}

// runNativeTCPBench executes a multi-stream TCP upload benchmark against a W-UI native sink
// and reads kernel-exact retransmits, segments, and RTT via Linux TCP_INFO.
func runNativeTCPBench(ctx context.Context, host string, port int, token string, streams int, durSec int) (*BenchResult, error) {
	if streams < 1 {
		streams = 1
	}
	if streams > 16 {
		streams = 16
	}
	if durSec < 2 {
		durSec = 2
	}
	addr := net.JoinHostPort(strings.TrimSpace(host), strconv.Itoa(port))
	header := []byte(nativeSinkMagic + ":" + token + "\n")
	payload := make([]byte, 128*1024)
	for i := range payload {
		payload[i] = byte(i * 31)
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(durSec+10)*time.Second)
	defer cancel()

	// Pre-dial all streams simultaneously so measurement window starts cleanly.
	conns := make([]net.Conn, 0, streams)
	dialer := net.Dialer{Timeout: 5 * time.Second}
	for i := 0; i < streams; i++ {
		c, err := dialer.DialContext(runCtx, "tcp", addr)
		if err != nil {
			for _, oc := range conns {
				_ = oc.Close()
			}
			return nil, fmt.Errorf("连接对端测速接收器 %s 失败: %w", addr, err)
		}
		if _, werr := c.Write(header); werr != nil {
			_ = c.Close()
			for _, oc := range conns {
				_ = oc.Close()
			}
			return nil, fmt.Errorf("发送测速握手失败: %w", werr)
		}
		conns = append(conns, c)
	}

	var totalBytes atomic.Int64
	var totalRetrans atomic.Int64
	var totalSegs atomic.Int64
	var rttSumUs atomic.Int64
	var rttCount atomic.Int64

	start := time.Now()
	deadline := start.Add(time.Duration(durSec) * time.Second)
	var wg sync.WaitGroup
	for _, conn := range conns {
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer c.Close()
			_ = c.SetWriteDeadline(deadline)
			for time.Now().Before(deadline) {
				if runCtx.Err() != nil {
					break
				}
				n, err := c.Write(payload)
				if n > 0 {
					totalBytes.Add(int64(n))
				}
				if err != nil {
					break
				}
			}
			// Sample Linux kernel TCP_INFO before tearing down the socket.
			if sc, ok := c.(syscall.Conn); ok {
				if raw, rerr := sc.SyscallConn(); rerr == nil {
					_ = raw.Control(func(fd uintptr) {
						if info, gerr := unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO); gerr == nil && info != nil {
							totalRetrans.Add(int64(info.Total_retrans))
							totalSegs.Add(int64(info.Segs_out))
							if info.Rtt > 0 {
								rttSumUs.Add(int64(info.Rtt))
								rttCount.Add(1)
							}
						}
					})
				}
			}
		}(conn)
	}
	wg.Wait()
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.2 {
		elapsed = float64(durSec)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	sent := totalBytes.Load()
	retrans := totalRetrans.Load()
	segs := totalSegs.Load()
	goodputMbps := math.Round((float64(sent)*8.0/elapsed/1_000_000.0)*100) / 100
	lossPct := CalcLossPct(retrans, goodputMbps, int(math.Round(elapsed)))
	if segs > 0 && retrans > 0 {
		// Use exact kernel Segs_out when available for even higher accuracy.
		lossPct = math.Round((float64(retrans)*100.0/float64(segs))*1000) / 1000
	}
	var avgRTT float64
	if cnt := rttCount.Load(); cnt > 0 {
		avgRTT = math.Round((float64(rttSumUs.Load())/float64(cnt)/1000.0)*10) / 10
	}

	return &BenchResult{
		Engine:      "native_tcp_info",
		Streams:     streams,
		DurationSec: durSec,
		GoodputMbps: goodputMbps,
		Retrans:     retrans,
		SegsOut:     segs,
		LossPct:     lossPct,
		RTTMs:       avgRTT,
		BytesSent:   sent,
		Verdict:     classifyLossVerdict(lossPct),
	}, nil
}

type iperf3JSON struct {
	Error string `json:"error"`
	End   struct {
		SumSent struct {
			Seconds       float64 `json:"seconds"`
			Bytes         int64   `json:"bytes"`
			BitsPerSecond float64 `json:"bits_per_second"`
			Retransmits   int64   `json:"retransmits"`
		} `json:"sum_sent"`
		Streams []struct {
			Sender struct {
				MeanRTT int64 `json:"mean_rtt"`
			} `json:"sender"`
		} `json:"streams"`
	} `json:"end"`
}

func runIperf3Bench(ctx context.Context, host string, port int, streams int, durSec int) (*BenchResult, error) {
	if _, err := exec.LookPath("iperf3"); err != nil {
		return nil, errors.New("节点未安装 iperf3（可点「一键安装 iperf3」或改选集群内另一台 W-UI 节点进行零依赖测速）")
	}
	if port <= 0 {
		port = 5201
	}
	if streams < 1 {
		streams = 1
	}
	if durSec < 2 {
		durSec = 2
	}

	// Build port retry pool: preferred port first, then 5201..5210, 5200 (like tcpfit.sh)
	ports := []int{port}
	if port >= 5200 && port <= 5210 {
		for p := 5201; p <= 5210; p++ {
			if p != port {
				ports = append(ports, p)
			}
		}
		if port != 5200 {
			ports = append(ports, 5200)
		}
	}

	var lastErr error
	for _, p := range ports {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		cmdCtx, cancel := context.WithTimeout(ctx, time.Duration(durSec+12)*time.Second)
		cmd := exec.CommandContext(cmdCtx, "iperf3",
			"-c", strings.TrimSpace(host),
			"-p", strconv.Itoa(p),
			"-t", strconv.Itoa(durSec),
			"-P", strconv.Itoa(streams),
			"--connect-timeout", "4000",
			"-J",
		)
		outBytes, err := cmd.CombinedOutput()
		cancel()

		var parsed iperf3JSON
		if jerr := json.Unmarshal(outBytes, &parsed); jerr == nil {
			if parsed.Error != "" {
				if strings.Contains(strings.ToLower(parsed.Error), "busy") {
					lastErr = fmt.Errorf("iperf3 端口 %d 繁忙", p)
					continue
				}
				lastErr = fmt.Errorf("iperf3 错误: %s", parsed.Error)
				continue
			}
			if parsed.End.SumSent.BitsPerSecond > 0 {
				mbps := math.Round((parsed.End.SumSent.BitsPerSecond/1_000_000.0)*100) / 100
				retrans := parsed.End.SumSent.Retransmits
				lossPct := CalcLossPct(retrans, mbps, durSec)
				var rttSum int64
				var rttCnt int64
				for _, st := range parsed.End.Streams {
					if st.Sender.MeanRTT > 0 {
						rttSum += st.Sender.MeanRTT
						rttCnt++
					}
				}
				var avgRTT float64
				if rttCnt > 0 {
					avgRTT = math.Round((float64(rttSum)/float64(rttCnt)/1000.0)*10) / 10
				}
				return &BenchResult{
					Engine:      "iperf3",
					Streams:     streams,
					DurationSec: durSec,
					GoodputMbps: mbps,
					Retrans:     retrans,
					LossPct:     lossPct,
					RTTMs:       avgRTT,
					BytesSent:   parsed.End.SumSent.Bytes,
					Verdict:     classifyLossVerdict(lossPct),
				}, nil
			}
		}
		if err != nil {
			lastErr = fmt.Errorf("iperf3 端口 %d 失败: %v", p, err)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("iperf3 测速未返回有效结果")
	}
	return nil, lastErr
}

func classifyLossVerdict(lossPct float64) string {
	switch {
	case lossPct <= 0.05:
		return "链路干净"
	case lossPct <= 0.25:
		return "轻微重传"
	case lossPct <= 1.0:
		return "重传偏高"
	default:
		return "撞限速器 / 高丢包"
	}
}

// InstallIperf3 safely installs iperf3 using the system package manager when requested by the admin.
func (t *Tuner) InstallIperf3(ctx context.Context) (string, error) {
	if _, err := exec.LookPath("iperf3"); err == nil {
		return "iperf3 已安装，无需重复安装", nil
	}
	if os.Geteuid() != 0 {
		return "", errors.New("安装 iperf3 需要 root 权限")
	}
	var cmd *exec.Cmd
	switch {
	case hasBin("apt-get"):
		cmd = exec.CommandContext(ctx, "sh", "-c", "DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 NEEDRESTART_MODE=l apt-get update -qq --allow-releaseinfo-change 2>/dev/null || apt-get update -qq; DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 NEEDRESTART_MODE=l apt-get install -y -qq --no-install-recommends iperf3")
	case hasBin("dnf"):
		cmd = exec.CommandContext(ctx, "sh", "-c", "dnf --setopt=install_weak_deps=False --setopt=tsflags=nodocs install -y -q iperf3 || (dnf --setopt=install_weak_deps=False install -y -q epel-release && dnf --setopt=install_weak_deps=False --setopt=tsflags=nodocs install -y -q iperf3)")
	case hasBin("yum"):
		cmd = exec.CommandContext(ctx, "sh", "-c", "yum --setopt=tsflags=nodocs install -y -q iperf3 || (yum install -y -q epel-release && yum --setopt=tsflags=nodocs install -y -q iperf3)")
	case hasBin("apk"):
		cmd = exec.CommandContext(ctx, "apk", "add", "--no-cache", "iperf3")
	case hasBin("pacman"):
		cmd = exec.CommandContext(ctx, "pacman", "-Sy", "--noconfirm", "--needed", "iperf3")
	case hasBin("zypper"):
		cmd = exec.CommandContext(ctx, "zypper", "--non-interactive", "install", "-y", "iperf3")
	default:
		return "", errors.New("未识别到受支持的包管理器 (apt/dnf/yum/apk/pacman/zypper)")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("安装 iperf3 失败: %w", err)
	}
	return "iperf3 安装成功", nil
}

func hasBin(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// StartTask 登记任务后再启动后台工作，队列清理结束前不允许新任务接管。
func (t *Tuner) StartTask(req TaskRequest) (*TaskState, error) {
	return t.StartTaskContext(context.Background(), req)
}

// StartTaskContext 仅用请求上下文限制登记阶段，成功返回后由节点管理任务。
func (t *Tuner) StartTaskContext(ctx context.Context, req TaskRequest) (*TaskState, error) {
	return t.startTask(ctx, req, t.runTaskWorker)
}

func (t *Tuner) startTask(request context.Context, req TaskRequest, run func(context.Context, TaskRequest) error) (*TaskState, error) {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	t.taskMu.Lock()
	defer t.taskMu.Unlock()

	if err := request.Err(); err != nil {
		return nil, err
	}
	if t.activeCancel != nil {
		return nil, errors.New("当前节点已有正在执行的 TCPFit 测速/调优任务，请等待完成或先取消")
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "probe" && mode != "sweep" && mode != "verify" && mode != "auto" {
		return nil, fmt.Errorf("不支持的任务模式: %s", req.Mode)
	}
	req.Mode = mode
	if req.PeerKind == "" {
		if req.PeerToken != "" {
			req.PeerKind = "wui_node"
		} else {
			req.PeerKind = "iperf3"
		}
	}
	if req.PeerKind == "wui_node" && strings.TrimSpace(req.PeerHost) == "" {
		return nil, errors.New("缺少集群对端节点地址 (peer_host)")
	}
	if req.PeerLabel == "" {
		if strings.TrimSpace(req.PeerHost) == "" {
			req.PeerLabel = "自动优选 18 个公共 iperf3 节点"
		} else {
			req.PeerLabel = fmt.Sprintf("%s:%d", req.PeerHost, req.PeerPort)
		}
	}
	if req.DurationSec <= 0 {
		if mode == "sweep" {
			req.DurationSec = 6
		} else {
			req.DurationSec = 8
		}
	}
	if req.DurationSec > 20 {
		req.DurationSec = 20
	}

	id, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("生成任务编号失败: %w", err)
	}
	taskID := "tf-" + id.String()
	ctx, cancel := context.WithCancel(context.Background())
	engine := "iperf3"
	if req.PeerKind == "wui_node" {
		engine = "native_tcp_info"
	}

	st := &TaskState{
		TaskID:      taskID,
		Mode:        mode,
		Status:      "running",
		Stage:       "初始化测速环境",
		ProgressPct: 5,
		PeerLabel:   req.PeerLabel,
		Engine:      engine,
		StartedAt:   time.Now().UTC().Format(time.RFC3339),
		Logs:        []string{fmt.Sprintf("[%s] 启动 TCPFit %s 任务 · 对端: %s (%s)", time.Now().Format("15:04:05"), mode, req.PeerLabel, engine)},
	}
	t.activeTask = st
	t.activeCancel = cancel
	t.taskDone = make(chan struct{})

	cp := cloneTaskState(st)
	go func() {
		err := run(ctx, req)
		t.finishTask(ctx, err)
	}()
	return cp, nil
}

// --- 工作函数返回时临时队列已完成清理，状态与任务所有权一起交接 ---
func (t *Tuner) finishTask(ctx context.Context, err error) {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	st := t.activeTask
	switch {
	case errors.Is(err, errQueueRestore):
		st.Status, st.Stage, st.Error = "error", "恢复队列失败", err.Error()
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		st.Status, st.Stage = "canceled", "任务已取消，已应用的调优设置会保留"
	case err != nil:
		st.Status, st.Stage, st.Error = "error", "执行失败", err.Error()
	default:
		st.Status, st.ProgressPct = "done", 100
	}
	st.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	t.activeCancel()
	t.activeCancel = nil
	close(t.taskDone)
	t.taskDone = nil
}

// StopTasks 在节点停机时取消未完成的任务，并等待临时队列清理完毕。
func (t *Tuner) StopTasks() {
	t.taskMu.Lock()
	done := t.taskDone
	if t.activeCancel != nil {
		t.activeCancel()
	}
	t.taskMu.Unlock()
	if done != nil {
		<-done
	}
}

// GetTaskStatus returns a race-free snapshot of the current or most recent TCPFit task.
func (t *Tuner) GetTaskStatus() *TaskState {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	if t.activeTask == nil {
		return &TaskState{Status: "idle"}
	}
	return cloneTaskState(t.activeTask)
}

// CancelTaskByID 在同一把锁内核对任务编号并取消，过期页面无法误停后续任务。
func (t *Tuner) CancelTaskByID(id string) (*TaskState, error) {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	if id == "" || t.activeTask == nil || t.activeTask.TaskID != id {
		return nil, errors.New("任务已切换，请刷新状态后重试")
	}
	return t.cancelTaskLocked(), nil
}

// CancelTask 供节点本地停机使用，最终结果在临时队列清理后发布。
func (t *Tuner) CancelTask() *TaskState {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	return t.cancelTaskLocked()
}

func (t *Tuner) cancelTaskLocked() *TaskState {
	if t.activeCancel != nil {
		t.activeCancel()
	}
	if t.activeTask != nil && t.activeTask.Status == "running" {
		t.activeTask.Stage = "正在取消任务并清理临时配置..."
	}
	return cloneTaskState(t.activeTask)
}

func cloneTaskState(src *TaskState) *TaskState {
	if src == nil {
		return &TaskState{Status: "idle"}
	}
	cp := *src
	cp.Logs = append([]string(nil), src.Logs...)
	cp.SweepPoints = append([]SweepPoint(nil), src.SweepPoints...)
	if src.UnshapedProbe != nil {
		v := *src.UnshapedProbe
		cp.UnshapedProbe = &v
	}
	if src.VerifySingle != nil {
		v := *src.VerifySingle
		cp.VerifySingle = &v
	}
	if src.VerifyMulti != nil {
		v := *src.VerifyMulti
		cp.VerifyMulti = &v
	}
	if src.Derived != nil {
		d := *src.Derived
		d.Params = append([]TuningParam(nil), src.Derived.Params...)
		cp.Derived = &d
	}
	return &cp
}

func (t *Tuner) updateTask(fn func(st *TaskState)) {
	t.taskMu.Lock()
	if t.activeTask != nil {
		fn(t.activeTask)
	}
	t.taskMu.Unlock()
}

func (t *Tuner) logTask(msg string) {
	ts := time.Now().Format("15:04:05")
	t.updateTask(func(st *TaskState) {
		st.Logs = append(st.Logs, fmt.Sprintf("[%s] %s", ts, msg))
		if len(st.Logs) > 80 {
			st.Logs = st.Logs[len(st.Logs)-80:]
		}
	})
}

func (t *Tuner) runBenchStep(ctx context.Context, req TaskRequest, streams int, durSec int) (*BenchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var res *BenchResult
	var err error
	if req.PeerKind == "wui_node" {
		res, err = runNativeTCPBench(ctx, req.PeerHost, req.PeerPort, req.PeerToken, streams, durSec)
	} else {
		res, err = runIperf3Bench(ctx, req.PeerHost, req.PeerPort, streams, durSec)
	}
	if err == nil && res != nil {
		mb := float64(res.BytesSent) / (1024.0 * 1024.0)
		t.updateTask(func(st *TaskState) {
			st.TrafficMB = math.Round((st.TrafficMB+mb)*10) / 10
		})
	}
	return res, err
}

var errQueueRestore = errors.New("临时队列恢复失败")

func restoreTaskQueue(taskErr error, restore func() error) error {
	if err := restore(); err != nil {
		return errors.Join(taskErr, fmt.Errorf("%w: %w", errQueueRestore, err))
	}
	return taskErr
}

func (t *Tuner) runTaskWorker(ctx context.Context, req TaskRequest) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dur := req.DurationSec

	// For public/custom iperf3 peers, ensure iperf3 is installed and auto-select fastest public peer if none specified.
	if req.PeerKind == "iperf3" && !t.dryRunSystem {
		if !hasBin("iperf3") {
			t.updateTask(func(st *TaskState) {
				st.Stage = "准备环境 · 正在自动安装 iperf3 测速组件..."
				st.ProgressPct = 8
			})
			t.logTask("检测到节点未安装 iperf3，正在通过系统包管理器自动安装...")
			if _, ierr := t.InstallIperf3(ctx); ierr != nil {
				return fmt.Errorf("自动安装 iperf3 失败: %w（可改选集群内另一台 W-UI 节点免安装互测）", ierr)
			}
			t.logTask("iperf3 安装完成")
		}
		if strings.TrimSpace(req.PeerHost) == "" {
			t.updateTask(func(st *TaskState) {
				st.Stage = "准备环境 · 正在并行探测 18 个公共测速节点..."
				st.ProgressPct = 10
			})
			t.logTask("正在并行探测 18 个公共 iperf3 节点延迟并优选最近节点...")
			peers := t.PickPeers(ctx)
			var picked *PublicPeer
			for i := range peers {
				if peers[i].Online {
					picked = &peers[i]
					break
				}
			}
			if picked == nil {
				return errors.New("18 个公共 iperf3 节点当前均不可达，请稍后重试或指定自定义测速主机")
			}
			req.PeerHost = picked.Host
			req.PeerPort = picked.Port
			req.PeerLabel = fmt.Sprintf("%s (%.1fms)", picked.Label, picked.RTTMs)
			t.updateTask(func(st *TaskState) {
				st.PeerLabel = req.PeerLabel
			})
			t.logTask(fmt.Sprintf("已自动优选最快公共节点: %s (%s:%d)", req.PeerLabel, picked.Host, picked.Port))
		}
	}

	// --- 只有即将改变队列时才登记恢复操作。环境准备失败不会触碰原队列 ---
	if err := ctx.Err(); err != nil {
		return err
	}
	var iface string
	committed := false
	if req.Mode != "verify" && !t.dryRunSystem {
		saved, saveErr := t.saveQdiscState()
		if saveErr != nil {
			return saveErr
		}
		if req.Mode == "auto" || (req.Mode == "sweep" && req.ApplyResult) {
			t.opMu.Lock()
			err := t.ensureFactoryArchive()
			t.opMu.Unlock()
			if err != nil {
				return err
			}
		}
		iface = saved.Iface
		if req.Mode != "probe" || saved.HadShaper {
			_, rxQ, _ := detectNICDetails(iface)
			if err := ctx.Err(); err != nil {
				return err
			}
			defer func() {
				if !committed {
					err = restoreTaskQueue(err, func() error { return t.restoreQdiscState(saved) })
				}
			}()
			if err := setPureFQ(iface, rxQ); err != nil {
				return err
			}
		}
	}
	switch req.Mode {
	case "verify":
		t.updateTask(func(st *TaskState) {
			st.Stage = "单流端口能力验证 (1 stream)"
			st.ProgressPct = 20
		})
		t.logTask(fmt.Sprintf("开始单流验证 (%ds)...", dur))
		r1, err := t.runBenchStep(ctx, req, 1, dur)
		if err != nil {
			return err
		}
		t.updateTask(func(st *TaskState) {
			st.VerifySingle = r1
			st.Stage = "四流并发端口能力验证 (4 streams)"
			st.ProgressPct = 60
		})
		t.logTask(fmt.Sprintf("单流完成: %.1f Mbps · 重传 %d · 丢包率 %.3f%% (%s)", r1.GoodputMbps, r1.Retrans, r1.LossPct, r1.Verdict))

		r4, err := t.runBenchStep(ctx, req, 4, dur)
		if err != nil {
			return err
		}
		t.logTask(fmt.Sprintf("四流完成: %.1f Mbps · 重传 %d · 丢包率 %.3f%% (%s)", r4.GoodputMbps, r4.Retrans, r4.LossPct, r4.Verdict))
		summary := fmt.Sprintf("单流 %.1f Mbps (丢包 %.3f%%) · 四流 %.1f Mbps (丢包 %.3f%%) · 结论：%s",
			r1.GoodputMbps, r1.LossPct, r4.GoodputMbps, r4.LossPct, r4.Verdict)
		t.updateTask(func(st *TaskState) {
			st.VerifyMulti = r4
			st.Stage = "验证完成"
			st.ProgressPct = 100
			st.Summary = summary
		})

	case "probe":
		t.updateTask(func(st *TaskState) {
			st.Stage = "无整形 4 流带宽探测"
			st.ProgressPct = 25
		})
		r4, err := t.runBenchStep(ctx, req, 4, dur)
		if err != nil {
			return err
		}
		t.logTask(fmt.Sprintf("无整形 4 流实测: %.1f Mbps · RTT %.1f ms · 重传 %d · 丢包 %.3f%%", r4.GoodputMbps, r4.RTTMs, r4.Retrans, r4.LossPct))
		t.updateTask(func(st *TaskState) {
			st.UnshapedProbe = r4
			st.VerifyMulti = r4
			st.Stage = "单流基线测试"
			st.ProgressPct = 65
		})
		r1, err := t.runBenchStep(ctx, req, 1, dur)
		if err == nil {
			t.updateTask(func(st *TaskState) { st.VerifySingle = r1 })
			t.logTask(fmt.Sprintf("单流实测: %.1f Mbps · 重传 %d · 丢包 %.3f%%", r1.GoodputMbps, r1.Retrans, r1.LossPct))
		}
		bwEst := int(math.Max(10, math.Round(r4.GoodputMbps)))
		rttEst := req.RTTMs
		if rttEst <= 0 {
			if r4.RTTMs > 1 {
				rttEst = int(math.Round(r4.RTTMs))
			} else {
				rttEst = 150
			}
		}
		prof := t.detectMachineProfile()
		plan := DeriveParams(TuneOptions{Role: req.Role, BWMbps: bwEst, RTTMs: rttEst}, prof.RAMMB, prof.BBRAvailable)
		verdictNote := "链路重传极低，无需额外限速整形，建议应用 BDP 推导参数 + 纯 FQ"
		if r4.LossPct > 0.2 {
			verdictNote = "无整形重传偏高，疑似存在上游硬限速器 (Policer)，建议运行「拐点扫描」寻找最佳出向整形点"
		}
		t.updateTask(func(st *TaskState) {
			st.Derived = &plan
			st.Stage = "探测完成"
			st.ProgressPct = 100
			st.Summary = fmt.Sprintf("实测口子 ~%d Mbps · RTT %d ms · BDP %.2f MB · 推荐缓冲 %d MB · %s",
				bwEst, rttEst, float64(plan.BDPBytes)/(1024*1024), plan.BufMaxBytes/(1024*1024), verdictNote)
		})

	case "sweep", "auto":
		committed, err = t.runSweepOrAuto(ctx, req, iface, dur)
		return err
	}
	return nil
}

// --- 任务内部的持久化操作沿用配置锁，获得锁后再确认取消状态 ---
func (t *Tuner) tuneForTask(ctx context.Context, opts TuneOptions) (DerivedPlan, error) {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return DerivedPlan{}, err
	}
	plan, _, err := t.tuneLocked(opts)
	return plan, err
}

func (t *Tuner) shapeForTask(ctx context.Context, rate int) error {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if rate > 0 {
		_, err := t.shapeLocked(rate)
		return err
	}
	_, err := t.shapeOffLocked()
	return err
}

func (t *Tuner) runSweepOrAuto(ctx context.Context, req TaskRequest, iface string, dur int) (bool, error) {
	t.updateTask(func(st *TaskState) {
		st.Stage = "阶段 1/4 · 无整形原始带宽与重传基线探测"
		st.ProgressPct = 12
	})
	t.logTask("切至纯 FQ，运行无整形 4 流基线探测...")
	unshaped, err := t.runBenchStep(ctx, req, 4, dur)
	if err != nil {
		return false, err
	}
	t.logTask(fmt.Sprintf("无整形基线: %.1f Mbps · RTT %.1f ms · 重传 %d · 丢包 %.3f%%", unshaped.GoodputMbps, unshaped.RTTMs, unshaped.Retrans, unshaped.LossPct))

	bwMeasured := int(math.Max(20, math.Round(unshaped.GoodputMbps)))
	rttMeasured := req.RTTMs
	if rttMeasured <= 0 {
		if unshaped.RTTMs >= 2 {
			rttMeasured = int(math.Round(unshaped.RTTMs))
		} else {
			rttMeasured = 150
		}
	}

	t.updateTask(func(st *TaskState) {
		st.UnshapedProbe = unshaped
		st.SweepPoints = append(st.SweepPoints, SweepPoint{
			RateMbit:    0,
			Phase:       "unshaped",
			GoodputMbps: unshaped.GoodputMbps,
			Retrans:     unshaped.Retrans,
			LossPct:     unshaped.LossPct,
			RTTMs:       unshaped.RTTMs,
			Clean:       unshaped.LossPct <= 0.15,
			Verdict:     unshaped.Verdict,
		})
	})

	// In auto mode, apply BDP-derived base tuning immediately using measured BW & RTT!
	if req.Mode == "auto" {
		t.updateTask(func(st *TaskState) {
			st.Stage = "阶段 2/4 · 按实测 BDP 应用 31 项内核参数与 initcwnd=32"
			st.ProgressPct = 30
		})
		enableIC := true
		plan, tuneErr := t.tuneForTask(ctx, TuneOptions{
			Role:           req.Role,
			BWMbps:         bwMeasured,
			RTTMs:          rttMeasured,
			EnableInitCWND: &enableIC,
		})
		if tuneErr != nil {
			return false, fmt.Errorf("应用基础调优失败: %w", tuneErr)
		}
		t.updateTask(func(st *TaskState) { st.Derived = &plan })
		t.logTask(fmt.Sprintf("已写入 31 项 BDP 内核参数 (rmem_max=%d MB, cc=%s, initcwnd=32)", plan.BufMaxBytes/(1024*1024), plan.CongestionControl))
	}

	// If auto mode & unshaped loss is super clean & user didn't force sweep, skip heavy sweep to save traffic!
	needSweep := req.Mode == "sweep" || req.ForceSweep || unshaped.LossPct > 0.15
	committedQdisc := false
	recommendedShape := 0
	policerDetected := false
	inflectionMbit := 0

	if needSweep {
		ceiling := req.MaxBWMbps
		if ceiling <= 0 {
			ceiling = bwMeasured
		}
		if ceiling < 20 {
			ceiling = 20
		}

		// Compute dynamic loss threshold: max(0.10%, min(1.00%, baseline_low * 5))
		// First sample a low anchor (~30% of ceiling) to determine clean network baseline loss.
		step := CalcStep(ceiling)
		startRate := step
		if startRate < 10 {
			startRate = 10
		}
		if startRate > ceiling/3 && ceiling >= 30 {
			startRate = (ceiling / 3 / 5) * 5
			if startRate < 10 {
				startRate = 10
			}
		}

		lossThresh := 0.15
		t.updateTask(func(st *TaskState) {
			st.Stage = fmt.Sprintf("阶段 3/4 · 粗扫限速器拐点 (%d -> %d Mbit, 步长 %d Mbit)", startRate, ceiling, step)
			st.ProgressPct = 42
			st.LossThresholdPct = lossThresh
		})
		t.logTask(fmt.Sprintf("开始粗扫限速器拐点: %d -> %d Mbit (步长 %d Mbit, 每档 %ds)...", startRate, ceiling, step, dur))

		lastClean := 0
		firstDirty := 0
		firstPoint := true

		for rate := startRate; rate <= ceiling; rate += step {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if !t.dryRunSystem {
				if err := applyHTBShaper(iface, rate); err != nil {
					return false, err
				}
			}
			r, err := t.runBenchStep(ctx, req, 4, dur)
			if err != nil {
				return false, err
			}
			if firstPoint {
				firstPoint = false
				baseLoss := r.LossPct
				lossThresh = math.Max(0.10, math.Min(1.0, baseLoss*5.0))
				if lossThresh < 0.15 {
					lossThresh = 0.15
				}
				lossThresh = math.Round(lossThresh*1000) / 1000
				t.updateTask(func(st *TaskState) { st.LossThresholdPct = lossThresh })
			}
			clean := r.LossPct <= lossThresh
			pt := SweepPoint{
				RateMbit:    rate,
				Phase:       "coarse",
				GoodputMbps: r.GoodputMbps,
				Retrans:     r.Retrans,
				LossPct:     r.LossPct,
				RTTMs:       r.RTTMs,
				Clean:       clean,
				Verdict:     classifyLossVerdict(r.LossPct),
			}
			t.updateTask(func(st *TaskState) {
				st.SweepPoints = append(st.SweepPoints, pt)
				prog := 42 + int(float64(rate-startRate)/math.Max(1, float64(ceiling-startRate))*30.0)
				if prog > 72 {
					prog = 72
				}
				st.ProgressPct = prog
			})
			t.logTask(fmt.Sprintf("[粗扫 %d Mbit] 吞吐 %.1f Mbps · 重传 %d · 丢包 %.3f%% (%s)", rate, r.GoodputMbps, r.Retrans, r.LossPct, map[bool]string{true: "干净", false: "超阈值复测"}[clean]))

			if !clean {
				// 2x recheck against transient internet jitter (matches tcpfit's spike confirmation!)
				dirtyHits := 1
				for rc := 1; rc <= 2; rc++ {
					if ctx.Err() != nil {
						return false, ctx.Err()
					}
					rr, rerr := t.runBenchStep(ctx, req, 4, dur)
					if rerr != nil {
						return false, rerr
					}
					rcClean := rr.LossPct <= lossThresh
					if !rcClean {
						dirtyHits++
					}
					t.updateTask(func(st *TaskState) {
						st.SweepPoints = append(st.SweepPoints, SweepPoint{
							RateMbit:    rate,
							Phase:       "recheck",
							GoodputMbps: rr.GoodputMbps,
							Retrans:     rr.Retrans,
							LossPct:     rr.LossPct,
							RTTMs:       rr.RTTMs,
							Clean:       rcClean,
							Verdict:     fmt.Sprintf("复测#%d %s", rc, classifyLossVerdict(rr.LossPct)),
						})
					})
					t.logTask(fmt.Sprintf("[复测#%d %d Mbit] 吞吐 %.1f Mbps · 丢包 %.3f%%", rc, rate, rr.GoodputMbps, rr.LossPct))
					if dirtyHits >= 2 {
						break
					}
				}
				if dirtyHits >= 2 {
					firstDirty = rate
					policerDetected = true
					break
				}
			}
			lastClean = rate
		}

		// Fine sweep between lastClean and firstDirty with 1/4 step!
		if policerDetected && lastClean > 0 && firstDirty-lastClean >= 10 {
			fineStep := step / 4
			if fineStep < 5 {
				fineStep = 5
			}
			t.updateTask(func(st *TaskState) {
				st.Stage = fmt.Sprintf("阶段 3/4 · 细扫精确拐点 (%d -> %d Mbit, 步长 %d Mbit)", lastClean+fineStep, firstDirty-fineStep, fineStep)
				st.ProgressPct = 76
			})
			t.logTask(fmt.Sprintf("锁定拐点区间 [%d, %d] Mbit，进入 %d Mbit 细扫...", lastClean, firstDirty, fineStep))
			for rate := lastClean + fineStep; rate < firstDirty; rate += fineStep {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				if !t.dryRunSystem {
					if err := applyHTBShaper(iface, rate); err != nil {
						return false, err
					}
				}
				r, err := t.runBenchStep(ctx, req, 4, dur)
				if err != nil {
					return false, err
				}
				clean := r.LossPct <= lossThresh
				t.updateTask(func(st *TaskState) {
					st.SweepPoints = append(st.SweepPoints, SweepPoint{
						RateMbit:    rate,
						Phase:       "fine",
						GoodputMbps: r.GoodputMbps,
						Retrans:     r.Retrans,
						LossPct:     r.LossPct,
						RTTMs:       r.RTTMs,
						Clean:       clean,
						Verdict:     classifyLossVerdict(r.LossPct),
					})
				})
				t.logTask(fmt.Sprintf("[细扫 %d Mbit] 吞吐 %.1f Mbps · 丢包 %.3f%% (%s)", rate, r.GoodputMbps, r.LossPct, map[bool]string{true: "干净", false: "撞限速器"}[clean]))
				if !clean {
					firstDirty = rate
					break
				}
				lastClean = rate
			}
		}

		if policerDetected {
			inflectionMbit = firstDirty
			anchor := lastClean
			if anchor <= 0 {
				anchor = int(math.Max(10, float64(firstDirty)*0.85))
			}
			margin := CalcMargin(anchor)
			recommendedShape = anchor - margin
			if recommendedShape < 10 {
				recommendedShape = 10
			}
			t.logTask(fmt.Sprintf("检出限速器拐点 %d Mbit · 最高干净速率 %d Mbit · 扣除安全余量 %d Mbit -> 推荐整形 %d Mbit",
				inflectionMbit, anchor, margin, recommendedShape))
		} else {
			t.logTask(fmt.Sprintf("全程 %d Mbit 未触及硬限速器拐点，推荐保持纯 FQ 不额外限速", ceiling))
		}
	} else {
		t.logTask(fmt.Sprintf("无整形基线丢包仅 %.3f%%（极干净），跳过耗时拐点扫描以节省流量，保持纯 FQ 发挥满口子性能", unshaped.LossPct))
	}

	// --- 无需持久化的队列统一由工作函数退出时恢复 ---
	appliedShape := 0
	shouldApply := req.ApplyResult || req.Mode == "auto"
	if shouldApply {
		if policerDetected && recommendedShape > 0 {
			if !t.dryRunSystem {
				if err := t.shapeForTask(ctx, recommendedShape); err != nil {
					return false, err
				}
			}
			appliedShape = recommendedShape
			committedQdisc = true
			t.logTask(fmt.Sprintf("已持久化应用 HTB + FQ 出向整形: %d Mbit", appliedShape))
		} else if !t.dryRunSystem {
			if err := t.shapeForTask(ctx, 0); err != nil {
				return false, err
			}
			committedQdisc = true
			t.logTask("已确认纯 FQ 无整形模式并移除多余限速规则")
		}
	}

	var v1, v4 *BenchResult
	if shouldApply {
		t.updateTask(func(st *TaskState) {
			st.Stage = "阶段 4/4 · 调优后端口能力复验"
			st.ProgressPct = 88
			st.PolicerDetected = policerDetected
			st.InflectionMbit = inflectionMbit
			st.RecommendedShapeMbit = recommendedShape
			st.AppliedShapeMbit = appliedShape
		})
		v1, _ = t.runBenchStep(ctx, req, 1, dur)
		v4, _ = t.runBenchStep(ctx, req, 4, dur)
	} else {
		t.updateTask(func(st *TaskState) {
			st.PolicerDetected = policerDetected
			st.InflectionMbit = inflectionMbit
			st.RecommendedShapeMbit = recommendedShape
			st.AppliedShapeMbit = 0
		})
	}

	var savedID string
	if shouldApply {
		label := fmt.Sprintf("auto-fq-%dM", bwMeasured)
		if appliedShape > 0 {
			label = fmt.Sprintf("auto-shape-%dM", appliedShape)
		}
		t.opMu.Lock()
		arch, err := t.saveArchiveLocked(label, NormalizeRole(req.Role), bwMeasured, rttMeasured)
		t.opMu.Unlock()
		if err != nil {
			return committedQdisc, fmt.Errorf("调优已应用，自动保存存档失败: %w", err)
		}
		savedID = arch.ID
		t.logTask(fmt.Sprintf("已自动保存调优存档 #%s (%s)", arch.ID, arch.Name))
	}

	summary := ""
	if policerDetected {
		summary = fmt.Sprintf("检出限速器拐点 %d Mbit，推荐出向整形 %d Mbit", inflectionMbit, recommendedShape)
		if appliedShape > 0 {
			summary += fmt.Sprintf("（已持久化应用 %d Mbit HTB+FQ）", appliedShape)
		} else {
			summary += "（仅探测，未改动当前队列配置）"
		}
	} else if shouldApply {
		summary = fmt.Sprintf("实测口子 %d Mbps，未触及限速器拐点，已采用纯 FQ 释放满带宽", bwMeasured)
	} else {
		summary = fmt.Sprintf("实测口子 %d Mbps，扫描区间内未触及限速器拐点（仅探测，已恢复原队列）", bwMeasured)
	}
	if v4 != nil {
		summary += fmt.Sprintf(" · 复验 4 流 %.1f Mbps (丢包 %.3f%%)", v4.GoodputMbps, v4.LossPct)
	}

	t.updateTask(func(st *TaskState) {
		st.VerifySingle = v1
		st.VerifyMulti = v4
		st.SavedArchiveID = savedID
		st.Summary = summary
		st.Stage = "调优与验证全部完成"
		st.ProgressPct = 100
	})
	return committedQdisc, nil
}
