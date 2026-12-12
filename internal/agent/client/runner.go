package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"

	"w-ui/internal/agent/brutal"
	"w-ui/internal/agent/checker"
	"w-ui/internal/agent/firewall"
	"w-ui/internal/agent/probe"
	"w-ui/internal/agent/sysctl"
	"w-ui/internal/core/xray"
	"w-ui/pkg/protocol"
)

const authFileName = "agent_auth.json"

// AuthCredentials are persisted on disk (0600) after one-time install-token registration.
type AuthCredentials struct {
	NodeID     uint   `json:"node_id"`
	NodeSecret string `json:"node_secret"`
	MasterWS   string `json:"master_ws"`
}

// RunnerConfig configures an Agent daemon instance (remote or local standalone).
type RunnerConfig struct {
	DataDir      string
	MasterWSURL  string // e.g. wss://panel.example.com/ws/agent or ws://127.0.0.1:12889/ws/agent
	InstallToken string // Optional one-time token for initial registration
	NodeID       uint   // Optional pre-provisioned credentials (used by --standalone mode)
	NodeSecret   string
	AgentVersion string
	TelemetrySec int  // Default 2s
	BillingSec   int  // Default 30s
	MonitorOnly  bool // Pure lightweight monitoring agent (skips embedded proxy core)
	Embedded     bool // True when running in-process inside w-ui-master --standalone
}

// Runner runs the full Agent lifecycle: offline snapshot boot, WSS reconnect loop,
// embedded Xray sync, Hysteria2 port-hopping sync, sysctl/SNI commands, 2s telemetry, and 30s billing.
type Runner struct {
	cfg           RunnerConfig
	snapStore     *SnapshotStore
	engine        *xray.Engine
	collector     *probe.Collector
	tuner         *sysctl.Tuner
	brutalMgr     *brutal.Manager
	fwMgr         *firewall.Manager
	processBootID string

	mu               sync.RWMutex
	runCtx           context.Context
	nodeID           uint
	probeTargets     []protocol.ProbeTargetSpec
	carrierSchedules map[protocol.ProbeTargetSpec]*carrierSchedule
	lastCarriers     []protocol.CarrierSample
	lastProxyHash    string
	hadPortHopRules  bool
	nicBillingMu     sync.Mutex
	nicRxAccum       int64
	nicTxAccum       int64
	peakSpeedBps     int64
	watchLive        atomic.Bool
	monitorOnly      atomic.Bool
	telemetrySec     atomic.Int64
	billingSec       atomic.Int64
	reportSeq        atomic.Int64
	lastBootID       string
	selfUpdating     atomic.Bool
	urgentBillingCh  chan struct{}
	trafficReady     chan struct{}
	billingMu        sync.Mutex
	billingRetry     *protocol.TrafficReportPayload
	snapshotDirty    bool
}

// NewRunner wires all Agent subsystems together.
func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if cfg.TelemetrySec <= 0 {
		cfg.TelemetrySec = 2
	}
	if cfg.BillingSec <= 0 {
		cfg.BillingSec = 30
	}
	if cfg.AgentVersion == "" {
		cfg.AgentVersion = "1.0.0"
	}

	snapStore, err := NewSnapshotStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}

	tuner := sysctl.NewTuner(filepath.Join(cfg.DataDir, "backups"))
	brutalMgr := brutal.NewManager(cfg.DataDir)
	brutalMgr.SetSuggestedRateProvider(func() (int, string) {
		if task := tuner.GetTaskStatus(); task.Status == "done" {
			if task.VerifyMulti != nil && task.VerifyMulti.GoodputMbps >= 10 {
				return int(task.VerifyMulti.GoodputMbps + 0.5), "TCPFit 并发复验实测"
			}
			if task.RecommendedShapeMbit >= 10 {
				return task.RecommendedShapeMbit, "TCPFit 拐点扫描建议"
			}
			if task.UnshapedProbe != nil && task.UnshapedProbe.GoodputMbps >= 10 {
				return int(task.UnshapedProbe.GoodputMbps + 0.5), "TCPFit 出口探测实测"
			}
		}
		st := tuner.Detect()
		if st.Profile.ShaperRateMbit >= 10 {
			return st.Profile.ShaperRateMbit, "TCPFit 当前整形带宽"
		}
		if st.Derived.BWMbps >= 10 && st.Applied {
			return st.Derived.BWMbps, "TCPFit 已应用调优档位"
		}
		return 0, ""
	})

	eng := xray.NewEngine()
	eng.SetBrutalController(brutalMgr.Controller())

	r := &Runner{
		cfg:             cfg,
		snapStore:       snapStore,
		engine:          eng,
		collector:       probe.NewCollector(),
		tuner:           tuner,
		brutalMgr:       brutalMgr,
		fwMgr:           firewall.NewManager(),
		processBootID:   "proc-" + uuid.NewString(),
		urgentBillingCh: make(chan struct{}, 1),
		trafficReady:    make(chan struct{}, 1),
	}
	r.monitorOnly.Store(cfg.MonitorOnly)
	r.telemetrySec.Store(int64(cfg.TelemetrySec))
	r.billingSec.Store(int64(cfg.BillingSec))
	return r, nil
}

// Engine exposes the embedded Xray engine (useful for integration tests and standalone SNI lookup).
func (r *Runner) Engine() *xray.Engine {
	return r.engine
}

// Run starts offline Xray (if snapshot exists and not monitor-only), ensures registration credentials,
// and enters the resilient Master WSS control loop until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	r.mu.Lock()
	r.runCtx = ctx
	r.mu.Unlock()

	defer func() {
		r.snapshotBillingToQueue(0)
		_ = r.engine.Stop()
		r.brutalMgr.Stop()
	}()

	// 0. Probe live VPS IPv4/IPv6 egress so dual_prefer_* modes transparently fail over
	// when the VPS only has one reachable stack (e.g. IPv4-only VPS with dual_prefer_v6).
	if !r.cfg.MonitorOnly {
		if ds := checker.ProbeDualStackEgress(ctx, 2*time.Second); ds.HasIPv4 || ds.HasIPv6 {
			r.engine.SetEgressCapabilities(ds.HasIPv4, ds.HasIPv6)
		}
	}

	// 1. Offline survival: immediately start embedded Xray from last known-good snapshot.json (unless monitor-only).
	if snap, err := r.snapStore.LoadConfig(); err == nil {
		r.collector.SetNICFilter(snap.NICInterface)
		r.applyTargets(snap.ProbeTargets)
		if snap.TelemetrySec > 0 {
			r.telemetrySec.Store(int64(snap.TelemetrySec))
		}
		if snap.ReportSec > 0 {
			r.billingSec.Store(int64(snap.ReportSec))
		}
		if err := r.brutalMgr.ApplyConfig(ctx, snap.BrutalConfig); err != nil {
			log.Printf("[agent] offline brutal custom ports warning: %v", err)
		}
		if r.cfg.MonitorOnly || snap.MonitorOnly {
			r.monitorOnly.Store(true)
			if hopErr := r.syncPortHopping(nil); hopErr != nil {
				log.Printf("[agent] offline monitor-only port-hop cleanup warning: %v", hopErr)
			}
			log.Printf("[agent] loaded monitor-only offline snapshot (version=%d)", snap.Version)
		} else {
			if startErr := r.engine.Start(ctx, snap); startErr != nil {
				log.Printf("[agent] offline snapshot boot warning: %v", startErr)
			} else {
				r.mu.Lock()
				r.lastProxyHash = computeProxyConfigHash(snap)
				r.mu.Unlock()
				if hopErr := r.syncPortHopping(snap.Inbounds); hopErr != nil {
					log.Printf("[agent] offline port-hop firewall sync warning: %v", hopErr)
				}
				log.Printf("[agent] booted embedded Xray from offline snapshot (version=%d)", snap.Version)
			}
		}
	}

	// 2. Load or obtain persistent node credentials.
	creds, err := r.ensureCredentials(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.nodeID = creds.NodeID
	r.mu.Unlock()

	billingCtx, stopBilling := context.WithCancel(ctx)
	billingDone := make(chan struct{})
	go func() {
		defer close(billingDone)
		r.billingLoop(billingCtx, creds.NodeID)
	}()
	defer func() {
		stopBilling()
		<-billingDone
	}()

	// 3. Resilient WSS reconnect loop with exponential backoff (1s -> 30s max) + jitter.
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		startedAt := time.Now()
		err := r.runSession(ctx, creds)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(startedAt) >= 10*time.Second {
			backoff = time.Second
		}
		// Add ±25% random jitter to prevent thundering herd after Master restarts.
		jitterRange := backoff / 2
		wait := backoff - jitterRange/2
		if jitterRange > 0 {
			wait += time.Duration(rand.Int64N(int64(jitterRange)))
		}
		log.Printf("[agent] WSS disconnected (%v), retrying in %v...", err, wait.Round(time.Millisecond))
		select {
		case <-time.After(wait):
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *Runner) daemonCtx() context.Context {
	r.mu.RLock()
	c := r.runCtx
	r.mu.RUnlock()
	if c != nil {
		return c
	}
	return context.Background()
}

func (r *Runner) ensureCredentials(ctx context.Context) (*AuthCredentials, error) {
	// Pre-provisioned standalone mode credentials take direct precedence.
	if r.cfg.NodeID > 0 && r.cfg.NodeSecret != "" && r.cfg.MasterWSURL != "" {
		return &AuthCredentials{
			NodeID:     r.cfg.NodeID,
			NodeSecret: r.cfg.NodeSecret,
			MasterWS:   r.cfg.MasterWSURL,
		}, nil
	}

	authPath := filepath.Join(r.cfg.DataDir, authFileName)
	if b, err := os.ReadFile(authPath); err == nil {
		var saved AuthCredentials
		if json.Unmarshal(b, &saved) == nil && saved.NodeID > 0 && saved.NodeSecret != "" {
			if r.cfg.MasterWSURL != "" {
				saved.MasterWS = r.cfg.MasterWSURL
			}
			return &saved, nil
		}
	}

	if r.cfg.InstallToken == "" || r.cfg.MasterWSURL == "" {
		return nil, errors.New("missing agent_auth.json and no --token / --master provided")
	}

	creds, err := r.registerOnce(ctx, r.cfg.MasterWSURL, r.cfg.InstallToken)
	if err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(creds, "", "  ")
	if err := atomicWriteFile(authPath, b); err != nil {
		return nil, err
	}
	return creds, nil
}

func (r *Runner) registerOnce(ctx context.Context, wsURL, installToken string) (*AuthCredentials, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, fmt.Errorf("parse master URL: %w", err)
	}
	switch u.Scheme {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/register"

	hostName, _ := os.Hostname()
	ds := checker.ProbeDualStackEgress(ctx, 2*time.Second)
	pubIPs := checker.DetectPublicIPs(ctx)
	cc := checker.DetectCountryCode(ctx)

	body, _ := json.Marshal(protocol.RegisterRequest{
		InstallToken: installToken,
		Hostname:     hostName,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		PublicIPv4:   pubIPs.IPv4,
		PublicIPv6:   pubIPs.IPv6,
		HasIPv4:      ds.HasIPv4 || pubIPs.IPv4 != "",
		HasIPv6:      ds.HasIPv6 || pubIPs.IPv6 != "",
		CountryCode:  cc,
		AgentVersion: r.cfg.AgentVersion,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agent register request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agent register rejected with status %d", resp.StatusCode)
	}
	var regResp protocol.RegisterResponse
	if err := json.NewDecoder(resp.Body).Decode(&regResp); err != nil {
		return nil, err
	}
	return &AuthCredentials{
		NodeID:     regResp.NodeID,
		NodeSecret: regResp.NodeSecret,
		MasterWS:   wsURL,
	}, nil
}

func (r *Runner) runSession(ctx context.Context, creds *AuthCredentials) error {
	now := time.Now().UTC().Unix()
	sig := protocol.SignHandshake(creds.NodeID, now, creds.NodeSecret)
	headers := http.Header{}
	headers.Set(protocol.HeaderNodeID, strconv.FormatUint(uint64(creds.NodeID), 10))
	headers.Set(protocol.HeaderTimestamp, strconv.FormatInt(now, 10))
	headers.Set(protocol.HeaderSignature, sig)

	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dialCtx, creds.MasterWS, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	cancel()
	if err != nil {
		return err
	}
	conn.SetReadLimit(4 << 20)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	sessCtx, sessCancel := context.WithCancel(ctx)

	var writeM sync.Mutex
	sendEnv := func(env *protocol.Envelope) error {
		writeM.Lock()
		defer writeM.Unlock()
		wc, wcancel := context.WithTimeout(sessCtx, 10*time.Second)
		defer wcancel()
		return wsjson.Write(wc, conn, env)
	}

	// Background telemetry (every TelemetrySec) + carrier probe (every 30s) + persisted billing replay.
	go r.telemetryLoop(sessCtx, creds.NodeID, sendEnv)
	replayDone := make(chan struct{})
	go func() {
		defer close(replayDone)
		r.replayBilling(sessCtx, sendEnv)
	}()
	defer func() {
		sessCancel()
		<-replayDone
	}()

	for {
		var env protocol.Envelope
		if err := wsjson.Read(sessCtx, conn, &env); err != nil {
			return err
		}
		r.handleMasterFrame(sessCtx, &env, sendEnv)
	}
}

func computeProxyConfigHash(cfg *protocol.ConfigSyncPayload) string {
	if cfg == nil {
		return ""
	}
	type proxyOnly struct {
		MonitorOnly    bool                          `json:"monitor_only"`
		Inbounds       []protocol.InboundRuntimeSpec `json:"inbounds"`
		ChainOutbounds []protocol.ChainOutboundSpec  `json:"chain_outbounds"`
		Users          []protocol.UserPolicy         `json:"users"`
		BlockedUsers   []string                      `json:"blocked_users"`
	}
	b, err := json.Marshal(proxyOnly{
		MonitorOnly:    cfg.MonitorOnly,
		Inbounds:       cfg.Inbounds,
		ChainOutbounds: cfg.ChainOutbounds,
		Users:          cfg.Users,
		BlockedUsers:   cfg.BlockedUsers,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r *Runner) handleMasterFrame(ctx context.Context, env *protocol.Envelope, send func(*protocol.Envelope) error) {
	switch env.Type {
	case protocol.MsgConfigSync:
		var cfg protocol.ConfigSyncPayload
		if err := json.Unmarshal(env.Payload, &cfg); err != nil {
			return
		}
		r.collector.SetNICFilter(cfg.NICInterface)
		if cfg.TelemetrySec > 0 && cfg.TelemetrySec <= 60 {
			r.telemetrySec.Store(int64(cfg.TelemetrySec))
		}
		if cfg.ReportSec >= 10 && cfg.ReportSec <= 300 {
			r.billingSec.Store(int64(cfg.ReportSec))
		}
		if r.applyTargets(cfg.ProbeTargets) {
			r.refreshCarriers(ctx)
		}

		isMonOnly := r.cfg.MonitorOnly || cfg.MonitorOnly
		r.monitorOnly.Store(isMonOnly)

		var err error
		if brutalErr := r.brutalMgr.ApplyConfig(r.daemonCtx(), cfg.BrutalConfig); brutalErr != nil {
			log.Printf("[agent] apply brutal config warning: %v", brutalErr)
			err = brutalErr
		}
		var proxyErr error
		sameProxyCfg := false
		hopInbounds := cfg.Inbounds
		if isMonOnly {
			// Pure lightweight monitoring node: stop embedded proxy core and clear stale port-hop rules.
			hopInbounds = nil
			proxyErr = r.engine.Stop()
			r.mu.Lock()
			r.lastProxyHash = ""
			r.mu.Unlock()
		} else {
			nextHash := computeProxyConfigHash(&cfg)
			r.mu.RLock()
			sameProxyCfg = nextHash != "" && r.lastProxyHash == nextHash
			r.mu.RUnlock()
			if !sameProxyCfg {
				// CRITICAL: pass daemon-lifetime context (NOT WSS sessCtx) so Master restarts/disconnects
				// never tear down active proxy listeners or user connections!
				// Try zero-downtime hot policy/ACL application first; only Reload on structural changes.
				var hot bool
				hot, proxyErr = r.engine.ApplyConfigHot(r.daemonCtx(), &cfg)
				if proxyErr == nil && !hot {
					proxyErr = r.engine.Reload(r.daemonCtx(), &cfg)
				}
				r.mu.Lock()
				if proxyErr == nil {
					r.lastProxyHash = nextHash
				} else {
					r.lastProxyHash = ""
				}
				r.mu.Unlock()
			}
		}
		if proxyErr == nil {
			err = errors.Join(err, r.syncPortHopping(hopInbounds))
		} else {
			err = errors.Join(err, proxyErr)
		}
		if err == nil {
			if sameProxyCfg {
				r.engine.RememberAppliedConfig(&cfg)
			}
			if saveErr := r.saveAppliedSnapshot(&cfg); saveErr != nil {
				err = fmt.Errorf("保存完整代理快照: %w", saveErr)
			}
		}
		ack := protocol.ConfigAckPayload{Version: cfg.Version, OK: err == nil}
		if err != nil {
			ack.Error = err.Error()
		}
		if reply, merr := protocol.NewEnvelope(protocol.MsgConfigAck, env.ID, ack); merr == nil {
			_ = send(reply)
		}

	case protocol.MsgUserDelta:
		var delta protocol.UserDeltaPayload
		if err := json.Unmarshal(env.Payload, &delta); err != nil {
			return
		}
		r.invalidateProxyConfigHash()
		var opErr error
		switch delta.Action {
		case protocol.UserDeltaUpsert:
			opErr = r.engine.AddUser(delta.InboundTags, delta.User)
		case protocol.UserDeltaRemove:
			opErr = r.engine.RemoveUserByUUID(delta.InboundTags, delta.User.UserID, delta.User.UUID)
		case protocol.UserDeltaBlock:
			if delta.QuotaOnly {
				r.engine.BlockQuotaUser(delta.User.UUID)
			} else {
				opErr = r.engine.RemoveUserByUUID(delta.InboundTags, delta.User.UserID, delta.User.UUID)
			}
		default:
			opErr = errors.New("不支持的用户增量操作")
		}
		if opErr == nil {
			opErr = r.persistUserDeltaToSnapshot(delta)
		}
		ack := protocol.UserDeltaAckPayload{UserID: delta.User.UserID, OK: opErr == nil}
		if opErr != nil {
			ack.Error = opErr.Error()
		}
		if reply, merr := protocol.NewEnvelope(protocol.MsgUserDeltaAck, env.ID, ack); merr == nil {
			_ = send(reply)
		}

	case protocol.MsgWatchLive:
		var wl protocol.WatchLivePayload
		if err := json.Unmarshal(env.Payload, &wl); err == nil {
			r.watchLive.Store(wl.Enabled)
		}

	case protocol.MsgTrafficAck:
		var ack protocol.TrafficAckPayload
		if err := json.Unmarshal(env.Payload, &ack); err != nil || !ack.OK {
			return
		}
		// Authoritative fallback blocklist + remaining quota threshold refresh.
		r.engine.SetBlockedUsers(ack.BlockedClients)
		r.engine.UpdateQuotaRemaining(ack.QuotaRemaining)
		r.invalidateProxyConfigHash()

		if snap := r.engine.SaveQuotaBlockList(ack.BlockedClients, r.snapshotDirty); snap != nil {
			if err := r.saveAppliedSnapshot(snap); err != nil {
				log.Printf("[agent] 保存额度阻断快照失败: %v", err)
				return
			}
		}
		if err := r.snapStore.AckTrafficBatch(ack.BatchID); err != nil {
			log.Printf("[agent] 确认计费批次 %s 失败: %v", ack.BatchID, err)
		}

	case protocol.MsgCmdExec:
		var cmd protocol.CmdExecPayload
		if err := json.Unmarshal(env.Payload, &cmd); err != nil {
			return
		}
		go func() {
			res := r.execCommand(ctx, cmd)
			if reply, merr := protocol.NewEnvelope(protocol.MsgCmdResult, cmd.CmdID, res); merr == nil {
				_ = send(reply)
			}
		}()
	}
}

func (r *Runner) invalidateProxyConfigHash() {
	r.mu.Lock()
	r.lastProxyHash = ""
	r.mu.Unlock()
}

func applyUserDeltaToConfig(snap *protocol.ConfigSyncPayload, delta protocol.UserDeltaPayload) {
	u := delta.User
	switch delta.Action {
	case protocol.UserDeltaUpsert:
		found := false
		for i := range snap.Users {
			if snap.Users[i].UserID == u.UserID {
				snap.Users[i] = u
				found = true
				break
			}
		}
		if !found {
			snap.Users = append(snap.Users, u)
		}
		// Update BlockedUsers slice
		filtered := snap.BlockedUsers[:0]
		for _, bu := range snap.BlockedUsers {
			if bu != u.UUID {
				filtered = append(filtered, bu)
			}
		}
		if !u.Enabled && u.UUID != "" {
			filtered = append(filtered, u.UUID)
		}
		snap.BlockedUsers = filtered
		// Update per-inbound UserIDs ACL
		tagSet := make(map[string]struct{}, len(delta.InboundTags))
		for _, t := range delta.InboundTags {
			tagSet[t] = struct{}{}
		}
		for i := range snap.Inbounds {
			inb := &snap.Inbounds[i]
			if inb.UserIDs == nil {
				continue
			}
			_, want := tagSet[inb.Tag]
			if len(tagSet) == 0 {
				want = true
			}
			want = want && u.Enabled
			has := false
			nextIDs := make([]uint, 0, len(inb.UserIDs)+1)
			for _, id := range inb.UserIDs {
				if id == u.UserID {
					has = true
					if !want {
						continue
					}
				}
				nextIDs = append(nextIDs, id)
			}
			if want && !has {
				nextIDs = append(nextIDs, u.UserID)
			}
			inb.UserIDs = nextIDs
		}

	case protocol.UserDeltaRemove, protocol.UserDeltaBlock:
		if delta.Action == protocol.UserDeltaRemove {
			if len(delta.InboundTags) == 0 {
				nextUsers := snap.Users[:0]
				for _, existing := range snap.Users {
					if existing.UserID != u.UserID {
						nextUsers = append(nextUsers, existing)
					}
				}
				snap.Users = nextUsers
			}
		} else {
			for i := range snap.Users {
				if snap.Users[i].UserID == u.UserID {
					if delta.QuotaOnly {
						snap.Users[i].QuotaRemainingBytes = -1
					} else {
						snap.Users[i].Enabled = false
					}
				}
			}
			if u.UUID != "" {
				already := false
				for _, bu := range snap.BlockedUsers {
					if bu == u.UUID {
						already = true
						break
					}
				}
				if !already {
					snap.BlockedUsers = append(snap.BlockedUsers, u.UUID)
				}
			}
			if delta.QuotaOnly {
				return
			}
		}
		tagSet := make(map[string]struct{}, len(delta.InboundTags))
		for _, t := range delta.InboundTags {
			tagSet[t] = struct{}{}
		}
		for i := range snap.Inbounds {
			inb := &snap.Inbounds[i]
			if inb.UserIDs == nil {
				continue
			}
			if len(tagSet) > 0 {
				if _, match := tagSet[inb.Tag]; !match {
					continue
				}
			}
			nextIDs := make([]uint, 0, len(inb.UserIDs))
			for _, id := range inb.UserIDs {
				if id != u.UserID {
					nextIDs = append(nextIDs, id)
				}
			}
			inb.UserIDs = nextIDs
		}
	}
}

// saveAppliedSnapshot 把已应用的配置写入离线快照，并记录是否需要重试。
func (r *Runner) saveAppliedSnapshot(cfg *protocol.ConfigSyncPayload) error {
	err := r.snapStore.SaveConfig(cfg)
	r.snapshotDirty = err != nil
	return err
}

func (r *Runner) persistUserDeltaToSnapshot(delta protocol.UserDeltaPayload) error {
	if r.monitorOnly.Load() {
		return nil
	}
	snap := r.engine.UpdateRollbackUsers(func(next *protocol.ConfigSyncPayload) {
		applyUserDeltaToConfig(next, delta)
	})
	if snap == nil {
		return errors.New("代理运行配置尚未初始化")
	}
	if err := r.saveAppliedSnapshot(snap); err != nil {
		return fmt.Errorf("保存用户授权快照: %w", err)
	}
	return nil
}

func (r *Runner) execCommand(ctx context.Context, cmd protocol.CmdExecPayload) protocol.CmdResultPayload {
	res := protocol.CmdResultPayload{CmdID: cmd.CmdID}
	switch cmd.Action {
	case "detect_network":
		st := r.tuner.Detect()
		b, _ := json.Marshal(st)
		res.OK = true
		res.Output = b
	case "tune_network":
		var opts sysctl.TuneOptions
		if len(cmd.Payload) > 0 {
			_ = json.Unmarshal(cmd.Payload, &opts)
		}
		plan, out, err := r.tuner.Tune(opts)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"plan": plan, "output": out, "status": r.tuner.Detect()})
		res.Output = b
	case "rollback_network":
		var req struct {
			PurgeSwap bool `json:"purge_swap"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		out, err := r.tuner.RollbackWithOptions(req.PurgeSwap)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"output": out, "status": r.tuner.Detect()})
		res.Output = b
	case "shape_network":
		var req struct {
			RateMbit int  `json:"rate_mbit"`
			Off      bool `json:"off"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		var out string
		var err error
		if req.Off || req.RateMbit <= 0 {
			out, err = r.tuner.ShapeOff()
		} else {
			out, err = r.tuner.Shape(req.RateMbit)
		}
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"output": out, "status": r.tuner.Detect()})
		res.Output = b
	case "harden_swap":
		var req struct {
			SizeGB int `json:"size_gb"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		out, err := r.tuner.HardenSwap(req.SizeGB)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"output": out, "status": r.tuner.Detect()})
		res.Output = b
	case "install_iperf3":
		out, err := r.tuner.InstallIperf3(ctx)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"output": out, "status": r.tuner.Detect()})
		res.Output = b
	case "tcpfit_archives":
		var req struct {
			Op     string `json:"op"` // list | save | restore | rename | delete
			ID     string `json:"id"`
			Name   string `json:"name"`
			Role   string `json:"role"`
			BWMbps int    `json:"bw_mbps"`
			RTTMs  int    `json:"rtt_ms"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		var err error
		var msg string
		var saved *sysctl.ArchiveSummary
		switch strings.ToLower(strings.TrimSpace(req.Op)) {
		case "save":
			saved, err = r.tuner.SaveArchive(req.Name, req.Role, req.BWMbps, req.RTTMs)
			if err == nil && saved != nil {
				msg = fmt.Sprintf("已保存存档 #%s (%s)", saved.ID, saved.Name)
			}
		case "restore":
			msg, err = r.tuner.RestoreArchive(req.ID)
		case "rename":
			err = r.tuner.RenameArchive(req.ID, req.Name)
			if err == nil {
				msg = fmt.Sprintf("已重命名存档 #%s -> %s", req.ID, req.Name)
			}
		case "delete":
			err = r.tuner.DeleteArchive(req.ID)
			if err == nil {
				msg = fmt.Sprintf("已删除存档 #%s", req.ID)
			}
		default:
			msg = "ok"
		}
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{
			"message":  msg,
			"saved":    saved,
			"archives": r.tuner.ListArchives(),
			"status":   r.tuner.Detect(),
		})
		res.Output = b
	case "tcpfit_peers":
		peers := r.tuner.PickPeers(ctx)
		b, _ := json.Marshal(map[string]any{"peers": peers})
		res.OK = true
		res.Output = b
	case "tcpfit_sink_start":
		var req struct {
			Port   int    `json:"port"`
			Token  string `json:"token"`
			TTLSec int    `json:"ttl_sec"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		info, err := r.tuner.StartSink(req.Port, req.Token, req.TTLSec)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		} else {
			b, _ := json.Marshal(info)
			res.Output = b
		}
	case "tcpfit_sink_stop":
		r.tuner.StopSink()
		res.OK = true
		res.Output = []byte(`{"ok":true}`)
	case "tcpfit_start_task":
		var req sysctl.TaskRequest
		if err := json.Unmarshal(cmd.Payload, &req); err != nil {
			res.Error = "invalid task request: " + err.Error()
			return res
		}
		st, err := r.tuner.StartTask(req)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		} else {
			b, _ := json.Marshal(st)
			res.Output = b
		}
	case "tcpfit_task_status":
		st := r.tuner.GetTaskStatus()
		b, _ := json.Marshal(st)
		res.OK = true
		res.Output = b
	case "tcpfit_task_cancel":
		st := r.tuner.CancelTask()
		b, _ := json.Marshal(st)
		res.OK = true
		res.Output = b
	case "brutal_detect":
		st := r.brutalMgr.Detect()
		b, _ := json.Marshal(st)
		res.OK = true
		res.Output = b
	case "brutal_install":
		var req struct {
			Profile string `json:"profile"` // standard | extreme
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		st, err := r.brutalMgr.StartBrutalInstall(req.Profile)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(st)
		res.Output = b
	case "brutal_uninstall":
		st, err := r.brutalMgr.StartBrutalUninstall()
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(st)
		res.Output = b
	case "brutal_task_status":
		st := r.brutalMgr.TaskStatus()
		b, _ := json.Marshal(st)
		res.OK = true
		res.Output = b
	case "skyline_install":
		var req struct {
			Preset     string `json:"preset"`
			Redundancy *bool  `json:"redundancy"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		red := true
		if req.Redundancy != nil {
			red = *req.Redundancy
		}
		st, err := r.brutalMgr.StartSkylineInstall(req.Preset, red)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(st)
		res.Output = b
	case "skyline_configure":
		var req struct {
			Action        string `json:"action"` // enable | drain | ""
			Preset        string `json:"preset"`
			Redundancy    *bool  `json:"redundancy"`
			MaxPacingMbps int    `json:"max_pacing_mbps"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		out, err := r.brutalMgr.ConfigureSkyline(ctx, req.Action, req.Preset, req.Redundancy, req.MaxPacingMbps)
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(map[string]any{"output": out, "status": r.brutalMgr.Detect()})
		res.Output = b
	case "skyline_uninstall":
		st, err := r.brutalMgr.StartSkylineUninstall()
		res.OK = err == nil
		if err != nil {
			res.Error = err.Error()
		}
		b, _ := json.Marshal(st)
		res.Output = b
	case "check_sni":
		var req struct {
			Domains []string `json:"domains"`
		}
		_ = json.Unmarshal(cmd.Payload, &req)
		if len(req.Domains) == 0 {
			req.Domains = []string{"aws.amazon.com", "learn.microsoft.com", "addons.mozilla.org", "www.yahoo.com"}
		}
		results := checker.CheckBatch(ctx, req.Domains, 4*time.Second)
		b, _ := json.Marshal(results)
		res.OK = true
		res.Output = b
	case "probe_dualstack":
		ds := checker.ProbeDualStackEgress(ctx, 3*time.Second)
		if ds.HasIPv4 || ds.HasIPv6 {
			if r.engine.SetEgressCapabilities(ds.HasIPv4, ds.HasIPv6) && !r.monitorOnly.Load() {
				if snap, err := r.snapStore.LoadConfig(); err == nil {
					_ = r.engine.Reload(r.daemonCtx(), snap)
				}
			}
		}
		b, _ := json.Marshal(ds)
		res.OK = true
		res.Output = b
	case "check_env":
		env := checker.InspectHostEnv()
		b, _ := json.Marshal(env)
		res.OK = true
		res.Output = b
	case "open_firewall_port":
		var req struct {
			Port     int    `json:"port"`
			Protocol string `json:"protocol"` // tcp | udp
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil || req.Port < 1 || req.Port > 65535 {
			res.Error = "invalid port (must be 1..65535)"
			return res
		}
		proto := strings.ToLower(strings.TrimSpace(req.Protocol))
		if proto != "tcp" && proto != "udp" {
			proto = "tcp"
		}
		env := checker.InspectHostEnv()
		rule := fmt.Sprintf("%d/%s", req.Port, proto)
		backend, out, err := checker.OpenFirewallPort(ctx, env, req.Port, proto, nil)
		if err != nil {
			res.Error = err.Error()
			return res
		}
		updated := checker.InspectHostEnv()
		b, _ := json.Marshal(map[string]any{
			"backend": backend,
			"rule":    rule,
			"output":  out,
			"env":     updated,
		})
		res.OK = true
		res.Output = b
	case "self_update":
		if r.cfg.Embedded {
			res.Error = "内嵌 Agent 随 Master 一起升级"
			return res
		}
		if !r.selfUpdating.CompareAndSwap(false, true) {
			res.Error = "self_update already in progress"
			return res
		}
		var req struct {
			DownloadURL string `json:"download_url"`
			SHA256      string `json:"sha256"`
		}
		if err := json.Unmarshal(cmd.Payload, &req); err != nil || strings.TrimSpace(req.DownloadURL) == "" {
			r.selfUpdating.Store(false)
			res.Error = "missing download_url"
			return res
		}
		newVer, execPath, err := performAgentSelfUpdate(ctx, strings.TrimSpace(req.DownloadURL), strings.TrimSpace(req.SHA256))
		if err != nil {
			r.selfUpdating.Store(false)
			res.Error = err.Error()
			return res
		}
		b, _ := json.Marshal(map[string]any{"new_version": newVer, "restarting": true})
		res.OK = true
		res.Output = b
		go func() {
			time.Sleep(500 * time.Millisecond)
			r.snapshotBillingToQueue(0)
			_ = r.engine.Stop()
			time.Sleep(150 * time.Millisecond)
			if err := syscall.Exec(execPath, os.Args, os.Environ()); err != nil {
				log.Printf("[agent] self_update syscall.Exec(%s) failed: %v; exiting non-zero for supervisor restart", execPath, err)
				os.Exit(1)
			}
		}()
	default:
		res.Error = "unsupported maintenance action: " + cmd.Action
	}
	return res
}

func (r *Runner) telemetryLoop(ctx context.Context, nodeID uint, send func(*protocol.Envelope) error) {
	curTelSec := r.telemetrySec.Load()
	if curTelSec <= 0 {
		curTelSec = 2
	}
	ticker := time.NewTicker(time.Duration(curTelSec) * time.Second)
	carrierTicker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	defer carrierTicker.Stop()

	// Run initial carrier probe, public IP, and country detection asynchronously shortly after connect.
	r.refreshCarriers(ctx)
	var detectedIPs atomic.Pointer[checker.PublicIPInfo]
	var ipOnce sync.Once
	go func() {
		info := checker.DetectPublicIPs(ctx)
		info.CountryCode = checker.DetectCountryCode(ctx)
		detectedIPs.Store(&info)
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-carrierTicker.C:
			r.refreshCarriers(ctx)
		case <-ticker.C:
			if nextSec := r.telemetrySec.Load(); nextSec > 0 && nextSec != curTelSec {
				curTelSec = nextSec
				ticker.Reset(time.Duration(curTelSec) * time.Second)
			}
			tp, rxDelta, txDelta := r.collector.SampleHardwareDetailed(nodeID, r.cfg.AgentVersion)
			r.nicBillingMu.Lock()
			if rxDelta > 0 {
				r.nicRxAccum += rxDelta
			}
			if txDelta > 0 {
				r.nicTxAccum += txDelta
			}
			r.peakSpeedBps = max(r.peakSpeedBps, tp.NetUpBps+tp.NetDownBps)
			r.nicBillingMu.Unlock()

			if !r.monitorOnly.Load() {
				rt := r.engine.ActiveStats(true)
				tp.ActiveConns = rt.ActiveConns
				tp.OnlineUsers = rt.OnlineUsers
				tp.UserSpeeds = rt.UserSpeeds
				if r.engine.ShouldFlushQuotaEarly() {
					select {
					case r.urgentBillingCh <- struct{}{}:
					default:
					}
				}
			}

			if ip := detectedIPs.Load(); ip != nil && (ip.IPv4 != "" || ip.IPv6 != "" || ip.CountryCode != "") {
				ipOnce.Do(func() {
					tp.PublicIPv4 = ip.IPv4
					tp.PublicIPv6 = ip.IPv6
					tp.HasIPv4 = ip.IPv4 != ""
					tp.HasIPv6 = ip.IPv6 != ""
					tp.CountryCode = ip.CountryCode
				})
			}

			r.mu.Lock()
			if len(r.lastCarriers) > 0 {
				tp.Carriers = r.lastCarriers
				r.lastCarriers = nil // Only ship fresh carrier batch once to avoid duplicate DB rows
			}
			r.mu.Unlock()

			if env, err := protocol.NewEnvelope(protocol.MsgTelemetryPush, "", tp); err == nil {
				_ = send(env)
			}
		}
	}
}

func (r *Runner) snapshotBillingToQueue(nodeID uint) {
	r.billingMu.Lock()
	defer r.billingMu.Unlock()

	if nodeID == 0 {
		r.mu.RLock()
		nodeID = r.nodeID
		r.mu.RUnlock()
	}
	if nodeID == 0 {
		return
	}

	// Retry any previously unpersisted batch with the same BatchID/Seq before draining fresh counters.
	if batch := r.billingRetry; batch != nil {
		if err := r.snapStore.EnqueueTrafficBatch(*batch); err != nil {
			log.Printf("[agent] 重试保存计费批次 %s: %v", batch.BatchID, err)
			return
		}
		r.billingRetry = nil
	}

	bootID, deltas, proxyBytes, chainBytes := r.engine.SnapshotFullBilling()
	r.nicBillingMu.Lock()
	nicRxBytes, nicTxBytes, peak := r.nicRxAccum, r.nicTxAccum, r.peakSpeedBps
	r.nicRxAccum, r.nicTxAccum, r.peakSpeedBps = 0, 0, 0
	r.nicBillingMu.Unlock()
	nicBytes := nicRxBytes + nicTxBytes

	if nicBytes == 0 && proxyBytes == 0 && chainBytes == 0 && len(deltas) == 0 {
		return
	}
	if bootID == "" {
		// Unique per-process bootID ensures Master never drops post-restart traffic as duplicate seq.
		bootID = r.processBootID
	}

	r.mu.Lock()
	if r.lastBootID != bootID {
		r.lastBootID = bootID
		r.reportSeq.Store(0)
	}
	r.mu.Unlock()

	seq := r.reportSeq.Add(1)
	userDeltas := make([]protocol.UserTrafficDelta, 0, len(deltas))
	for _, d := range deltas {
		userDeltas = append(userDeltas, protocol.UserTrafficDelta{
			UserID:    d.UserID,
			InboundID: d.InboundID,
			UpBytes:   d.UpBytes,
			DownBytes: d.DownBytes,
		})
	}

	capturedAt := time.Now().UTC()
	batch := protocol.TrafficReportPayload{
		NodeID:           nodeID,
		XrayBootID:       bootID,
		Seq:              seq,
		BatchID:          uuid.NewString(),
		StatDate:         capturedAt.Format(time.DateOnly),
		CapturedAtUnixMS: capturedAt.UnixMilli(),
		NICDeltaBytes:    nicBytes,
		NICRxDeltaBytes:  nicRxBytes,
		NICTxDeltaBytes:  nicTxBytes,
		ProxyBytes:       proxyBytes,
		ChainBytes:       chainBytes,
		PeakSpeedBps:     peak,
		UserDeltas:       userDeltas,
	}
	if err := r.snapStore.EnqueueTrafficBatch(batch); err != nil {
		r.billingRetry = &batch
		log.Printf("[agent] 保存计费批次 %s 失败，保留待重试: %v", batch.BatchID, err)
	}
}

func (r *Runner) billingLoop(ctx context.Context, nodeID uint) {
	curRepSec := r.billingSec.Load()
	if curRepSec < 10 {
		curRepSec = 30
	}
	ticker := time.NewTicker(time.Duration(curRepSec) * time.Second)
	defer ticker.Stop()

	flush := func() {
		r.snapshotBillingToQueue(nodeID)
		select {
		case r.trafficReady <- struct{}{}:
		default:
		}
	}
	flush()

	var lastUrgent time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.urgentBillingCh:
			if time.Since(lastUrgent) < 2*time.Second {
				continue
			}
			lastUrgent = time.Now()
			flush()
		case <-ticker.C:
			if nextSec := r.billingSec.Load(); nextSec >= 10 && nextSec != curRepSec {
				curRepSec = nextSec
				ticker.Reset(time.Duration(curRepSec) * time.Second)
			}
			flush()
		}
	}
}

func (r *Runner) replayBilling(ctx context.Context, send func(*protocol.Envelope) error) {
	r.flushPendingTraffic(send)
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.trafficReady:
			r.flushPendingTraffic(send)
		}
	}
}

func (r *Runner) flushPendingTraffic(send func(*protocol.Envelope) error) {
	batches, err := r.snapStore.PendingTrafficBatches()
	if err != nil {
		log.Printf("[agent] 读取待重放的计费队列失败: %v", err)
		return
	}
	for _, b := range batches {
		env, err := protocol.NewEnvelope(protocol.MsgTrafficReport, b.BatchID, b)
		if err != nil {
			// --- 不跳过失败批次，否则主控会把较早的序号判为重复 ---
			log.Printf("[agent] 编码待重放的计费批次失败: %v", err)
			return
		}
		if err := send(env); err != nil {
			return // Stop draining on disconnect; remaining batches stay persisted for next reconnect.
		}
	}
}

type carrierSchedule struct {
	next     time.Time
	inFlight bool
}

func (r *Runner) applyTargets(targets []protocol.ProbeTargetSpec) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Equal(r.probeTargets, targets) {
		return false
	}

	next := make(map[protocol.ProbeTargetSpec]*carrierSchedule, len(targets))
	unchanged := make(map[uint]struct{}, len(targets))
	for _, target := range targets {
		schedule := r.carrierSchedules[target]
		if schedule == nil {
			schedule = new(carrierSchedule)
		} else {
			unchanged[target.TargetID] = struct{}{}
		}
		next[target] = schedule
	}

	// -------------------- 保留未变测点的待发样本 --------------------
	var pending []protocol.CarrierSample
	for _, sample := range r.lastCarriers {
		if _, keep := unchanged[sample.TargetID]; keep {
			pending = append(pending, sample)
		}
	}
	r.lastCarriers = pending
	r.probeTargets = slices.Clone(targets)
	r.carrierSchedules = next
	return len(targets) > 0
}

func (r *Runner) refreshCarriers(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, target := range r.probeTargets {
		schedule := r.carrierSchedules[target]
		if schedule.inFlight || now.Before(schedule.next) {
			continue
		}
		seconds := target.IntervalSec
		if seconds <= 0 {
			seconds = 30
		}
		schedule.next = now.Add(time.Duration(seconds) * time.Second)
		schedule.inFlight = true
		go r.collectCarrierSample(ctx, target, schedule)
	}
}

func (r *Runner) collectCarrierSample(ctx context.Context, target protocol.ProbeTargetSpec, schedule *carrierSchedule) {
	sample := probe.ProbeCarrier(ctx, target, 2*time.Second)

	r.mu.Lock()
	defer r.mu.Unlock()
	schedule.inFlight = false
	if r.carrierSchedules[target] != schedule {
		return
	}
	if ctx.Err() != nil {
		schedule.next = time.Time{}
		return
	}
	for i := range r.lastCarriers {
		if r.lastCarriers[i].TargetID == sample.TargetID {
			r.lastCarriers[i] = sample
			return
		}
	}
	r.lastCarriers = append(r.lastCarriers, sample)
}

func (r *Runner) syncPortHopping(inbounds []protocol.InboundRuntimeSpec) error {
	var rules []firewall.HopRule
	for _, inb := range inbounds {
		if !strings.HasPrefix(strings.ToLower(inb.Protocol), "hysteria") || strings.TrimSpace(inb.PortHopRange) == "" {
			continue
		}
		s, e, err := firewall.ParsePortRange(inb.PortHopRange)
		if err != nil {
			return fmt.Errorf("入站 %s 的 Hy2 跳跃端口范围 %q 无效: %w", inb.Tag, inb.PortHopRange, err)
		}
		rules = append(rules, firewall.HopRule{
			StartPort:   s,
			EndPort:     e,
			ListenPort:  inb.ListenPort,
			DisableIPv4: inb.EntryIPMode == protocol.IPModeV6Only,
			EnableIPv6:  inb.EntryIPMode != protocol.IPModeV4Only,
		})
	}
	r.mu.Lock()
	r.hadPortHopRules = r.hadPortHopRules || len(rules) > 0
	shouldSync := r.hadPortHopRules
	r.mu.Unlock()
	if !shouldSync {
		return nil
	}
	if _, err := r.fwMgr.Sync(rules); err != nil {
		return fmt.Errorf("Hy2 跳跃端口规则未生效: %w", err)
	}
	r.mu.Lock()
	r.hadPortHopRules = len(rules) > 0
	r.mu.Unlock()
	return nil
}
