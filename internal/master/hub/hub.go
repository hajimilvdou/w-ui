package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

const (
	maxCarrierHistoryPoints = 28
	maxSpeedHistoryPoints   = 60
	maxProbeViewers         = 200
	defaultAgentPushTimeout = 20 * time.Second
)

// LiveSpeedPoint stores one timestamped aggregate upload/download sample for dashboard charts.
type LiveSpeedPoint struct {
	Timestamp int64 `json:"ts"`
	UpBps     int64 `json:"up_bps"`
	DownBps   int64 `json:"down_bps"`
}

// NodeLiveState holds in-memory telemetry & ring buffers for one node (zero SQLite write churn).
type NodeLiveState struct {
	Online           bool
	OfflineSince     *time.Time
	LastConfigError  string
	LastTelemetry    protocol.TelemetryPushPayload
	LastUpdated      time.Time
	CarrierHistory   map[uint][]float64 // targetID -> last 28 RTT samples (-1 = loss)
	CarrierHistoryTS map[uint][]int64   // targetID -> last 28 sample unix timestamps
	SpeedHistory     []LiveSpeedPoint
	UserSpeeds       map[uint]protocol.UserLiveSpeed
}

var errAgentRetired = errors.New("Agent 连接已结束")

type agentConn struct {
	nodeID           uint
	conn             *websocket.Conn
	done             chan struct{}
	writeGate        chan struct{}
	deltaRepairID    string // 由 h.mu 保护，同一连接只等待一次增量修复回执。
	deltaRepairUntil time.Time
}

type pendingAgentCommand struct {
	owner  *agentConn
	result chan protocol.CmdResultPayload
}

// 调用方持有 h.mu，ac 仍是这个节点的当前连接。
func (ac *agentConn) markRetired() {
	if ac.done != nil {
		close(ac.done)
	}
}

func (a *agentConn) send(ctx context.Context, env *protocol.Envelope) error {
	return a.sendBuilt(ctx, func(context.Context) (*protocol.Envelope, error) {
		return env, nil
	})
}

func (a *agentConn) sendBuilt(ctx context.Context, build func(context.Context) (*protocol.Envelope, error)) error {
	return a.sendFramesBuilt(ctx, func(ctx context.Context) ([]*protocol.Envelope, error) {
		frame, err := build(ctx)
		if err != nil || frame == nil {
			return nil, err
		}
		return []*protocol.Envelope{frame}, nil
	})
}

func (a *agentConn) sendFramesBuilt(ctx context.Context, build func(context.Context) ([]*protocol.Envelope, error)) error {
	select {
	case a.writeGate <- struct{}{}:
		defer func() { <-a.writeGate }()
	case <-a.done:
		return errAgentRetired
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-a.done:
		return errAgentRetired
	default:
	}
	frames, err := build(ctx)
	if err != nil || len(frames) == 0 {
		return err
	}
	select {
	case <-a.done:
		return errAgentRetired
	default:
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, frame := range frames {
		if err := wsjson.Write(writeCtx, a.conn, frame); err != nil {
			select {
			case <-a.done:
				return errAgentRetired
			default:
				return err
			}
		}
	}
	return nil
}

type probeViewer struct {
	conn   *websocket.Conn
	sendCh chan []byte
	done   chan struct{}
}

type observedNodeMeta struct {
	ipv4 string
	ipv6 string
	cc   string
}

func appendBounded[T any](s []T, max int, v T) []T {
	if max <= 0 {
		return s[:0]
	}
	if len(s) < max {
		if cap(s) < max {
			ns := make([]T, len(s), max)
			copy(ns, s)
			s = ns
		}
		return append(s, v)
	}
	copy(s, s[1:])
	s[max-1] = v
	return s[:max]
}

// Hub orchestrates all Agent WSS sessions, real-time telemetry RingBuffers,
// on-demand live speed observation, and strictly sanitized public probe broadcasts.
type Hub struct {
	store *store.Store

	agentStoreMu     sync.RWMutex
	mu               sync.RWMutex
	agents           map[uint]*agentConn
	liveStates       map[uint]*NodeLiveState
	metricsBuckets   map[uint]*minuteMetricsBucket
	nodeSpecSynced   map[uint]bool
	lastObservedMeta map[uint]observedNodeMeta
	globalSpeedBuf   []LiveSpeedPoint
	pendingCmds      map[string]pendingAgentCommand
	probeViewers     map[*probeViewer]struct{}

	broadcastMu        sync.Mutex
	lastBroadcastAt    time.Time
	broadcastScheduled bool

	probeAuthMu     sync.Mutex
	probeAuthFails  map[string][]time.Time
	probeAuthLocked map[string]time.Time

	slaCacheMu  sync.RWMutex
	sla24hCache map[uint]float64
	slaCacheAt  time.Time

	liveWatchers atomic.Int32
	pushTimeout  time.Duration
}

func (h *Hub) agentPushTimeout() time.Duration {
	if h.pushTimeout > 0 {
		return h.pushTimeout
	}
	return defaultAgentPushTimeout
}

// NewHub constructs the Master WebSocket & Telemetry Hub.
func NewHub(st *store.Store) *Hub {
	return &Hub{
		store:            st,
		agents:           make(map[uint]*agentConn),
		liveStates:       make(map[uint]*NodeLiveState),
		metricsBuckets:   make(map[uint]*minuteMetricsBucket),
		nodeSpecSynced:   make(map[uint]bool),
		lastObservedMeta: make(map[uint]observedNodeMeta),
		pendingCmds:      make(map[string]pendingAgentCommand),
		probeViewers:     make(map[*probeViewer]struct{}),
		probeAuthFails:   make(map[string][]time.Time),
		probeAuthLocked:  make(map[string]time.Time),
	}
}

// ServeAgentHTTP dispatches POST /ws/agent/register and GET /ws/agent WebSocket upgrades.
func (h *Hub) ServeAgentHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ws/agent/register" && r.Method == http.MethodPost {
		h.handleAgentRegister(w, r)
		return
	}
	if r.URL.Path == "/ws/agent" {
		h.handleAgentWS(w, r)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (h *Hub) handleAgentRegister(w http.ResponseWriter, r *http.Request) {
	var req protocol.RegisterRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid register payload", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.InstallToken) == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	reply, status, message := h.registerAgentCredentials(r.Context(), req)
	if status != http.StatusOK {
		if message == "" {
			w.WriteHeader(status)
		} else {
			http.Error(w, message, status)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func (h *Hub) registerAgentCredentials(ctx context.Context, req protocol.RegisterRequest) (protocol.RegisterResponse, int, string) {
	h.agentStoreMu.Lock()
	defer h.agentStoreMu.Unlock()
	var reply protocol.RegisterResponse
	tokenHash := protocol.HashToken(strings.TrimSpace(req.InstallToken))
	var node store.Node
	if err := h.store.DB().WithContext(ctx).First(&node, "install_token_hash = ?", tokenHash).Error; err != nil {
		return reply, http.StatusNotFound, ""
	}
	secret, err := protocol.GenerateSecureToken(24)
	if err != nil {
		return reply, http.StatusInternalServerError, "keygen failed"
	}
	now := time.Now().UTC()
	updates := map[string]any{
		"secret":             secret,
		"secret_hash":        protocol.HashToken(secret),
		"install_token_hash": "", // One-time token immediately invalidated
		"has_ipv4":           req.HasIPv4,
		"has_ipv6":           req.HasIPv6,
		"last_seen_at":       &now,
	}
	if req.PublicIPv4 != "" && (node.PublicIPv4 == "" || node.PublicIPv4 == "127.0.0.1") {
		updates["public_ipv4"] = req.PublicIPv4
	}
	if req.PublicIPv6 != "" && (node.PublicIPv6 == "" || node.PublicIPv6 == "::1") {
		updates["public_ipv6"] = req.PublicIPv6
	}
	if cc := normalizeCountryCode(req.CountryCode); cc != "" && (strings.TrimSpace(node.RegionCode) == "" || strings.EqualFold(strings.TrimSpace(node.RegionCode), "AUTO")) {
		updates["region_code"] = cc
	}
	result := h.store.DB().WithContext(ctx).Model(&store.Node{}).
		Where("id = ? AND install_token_hash = ?", node.ID, tokenHash).
		Updates(updates)
	if result.Error != nil {
		return reply, http.StatusInternalServerError, "persist node credentials failed"
	}
	if result.RowsAffected == 0 {
		return reply, http.StatusNotFound, ""
	}
	h.mu.Lock()
	previous := h.agents[node.ID]
	disconnected := previous != nil && h.detachAgentLocked(previous, now)
	h.mu.Unlock()
	if disconnected {
		if previous.conn != nil {
			_ = previous.conn.CloseNow()
		}
		h.scheduleProbeBroadcast()
	}
	reply.NodeID = node.ID
	reply.NodeSecret = secret
	return reply, http.StatusOK, ""
}

func (h *Hub) acceptAgent(w http.ResponseWriter, r *http.Request) *agentConn {
	h.agentStoreMu.RLock()
	defer h.agentStoreMu.RUnlock()

	nodeIDStr := r.Header.Get(protocol.HeaderNodeID)
	tsStr := r.Header.Get(protocol.HeaderTimestamp)
	sig := r.Header.Get(protocol.HeaderSignature)

	nid, err := strconv.ParseUint(nodeIDStr, 10, 64)
	if err != nil || nid == 0 {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	nodeID := uint(nid)

	var node store.Node
	if err := h.store.ReadDB().WithContext(r.Context()).First(&node, nodeID).Error; err != nil || node.Secret == "" {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}

	if err := protocol.VerifyHandshake(nodeID, tsStr, sig, node.Secret, time.Now().UTC()); err != nil {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Authenticated strictly via HMAC headers
	})
	if err != nil {
		return nil
	}
	wsConn.SetReadLimit(4 << 20) // 4 MiB ceiling for config/telemetry frames

	ac := &agentConn{
		nodeID:    nodeID,
		conn:      wsConn,
		done:      make(chan struct{}),
		writeGate: make(chan struct{}, 1),
	}
	h.registerAgent(ac, node)
	return ac
}

func (h *Hub) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	ac := h.acceptAgent(w, r)
	if ac == nil {
		return
	}
	wsConn := ac.conn
	defer h.unregisterAgent(ac)

	sessCtx, sessCancel := context.WithCancel(r.Context())
	defer sessCancel()

	// Periodic WebSocket ping detects silent half-open TCP peers (e.g. abrupt VPS power loss).
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(sessCtx, 10*time.Second)
				perr := wsConn.Ping(pctx)
				pcancel()
				if perr != nil {
					sessCancel()
					_ = wsConn.Close(websocket.StatusGoingAway, "ping timeout")
					return
				}
			}
		}
	}()

	// Push full authoritative config snapshot immediately on connect.
	initCtx, initCancel := context.WithTimeout(sessCtx, h.agentPushTimeout())
	err := h.pushConfigToAgent(initCtx, ac)
	initCancel()
	if err != nil {
		if !errors.Is(err, errAgentRetired) && sessCtx.Err() == nil {
			log.Printf("[hub] 节点 %d 首次配置下发失败: %v", ac.nodeID, err)
		}
		return
	}
	// If any dashboard admin is actively watching, enable high-frequency live speed push.
	if h.liveWatchers.Load() > 0 {
		if env, err := protocol.NewEnvelope(protocol.MsgWatchLive, "", protocol.WatchLivePayload{Enabled: true}); err == nil {
			_ = ac.send(sessCtx, env)
		}
	}

	for {
		readCtx, readCancel := context.WithTimeout(sessCtx, 90*time.Second)
		var env protocol.Envelope
		err := wsjson.Read(readCtx, wsConn, &env)
		readCancel()
		if err != nil {
			return
		}
		if err := h.handleCurrentAgentFrame(sessCtx, ac, &env); err != nil {
			log.Printf("[hub] 节点 %d 的 Agent 会话中断: %v", ac.nodeID, err)
			return
		}
	}
}

func (h *Hub) loadRecentCarrierHistory(ctx context.Context, node store.Node) (map[uint][]float64, map[uint][]int64) {
	histories := make(map[uint][]float64)
	timestamps := make(map[uint][]int64)
	if h.store == nil || !h.IsProbeEnabled(ctx) {
		return histories, timestamps
	}

	db := h.store.ReadDB().WithContext(ctx)
	var global []store.ProbeTarget
	if err := db.Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&global).Error; err != nil {
		log.Printf("[hub] 读取探针目标失败: %v", err)
		return histories, timestamps
	}
	for _, target := range ResolveNodeProbeTargets(node, global) {
		var rows []store.NodeLatencyLog
		if err := db.Select("rtt_ms", "sampled_at").
			Where("node_id = ? AND target_id = ?", node.ID, target.TargetID).
			Order("sampled_at desc, id desc").Limit(maxCarrierHistoryPoints).Find(&rows).Error; err != nil {
			log.Printf("[hub] 读取节点 %d 测点 %d 历史失败: %v", node.ID, target.TargetID, err)
			continue
		}
		history := make([]float64, len(rows))
		stamps := make([]int64, len(rows))
		for i, row := range rows {
			j := len(rows) - 1 - i
			history[j], stamps[j] = row.RTTMs, row.SampledAt.UTC().Unix()
		}
		histories[target.TargetID], timestamps[target.TargetID] = history, stamps
	}
	return histories, timestamps
}

func (h *Hub) registerAgent(ac *agentConn, node store.Node) {
	// Preload recent latency logs before acquiring write lock so Master restarts keep full 28-block history.
	preHist, preTS := h.loadRecentCarrierHistory(context.Background(), node)

	var replacedConn *websocket.Conn
	h.mu.Lock()
	if old, ok := h.agents[ac.nodeID]; ok && old != ac {
		old.markRetired()
		replacedConn = old.conn
	}
	h.agents[ac.nodeID] = ac
	st, ok := h.liveStates[ac.nodeID]
	if !ok {
		st = &NodeLiveState{
			CarrierHistory:   preHist,
			CarrierHistoryTS: preTS,
			UserSpeeds:       make(map[uint]protocol.UserLiveSpeed),
		}
		h.liveStates[ac.nodeID] = st
	} else {
		if st.CarrierHistory == nil {
			st.CarrierHistory = make(map[uint][]float64)
		}
		if st.CarrierHistoryTS == nil {
			st.CarrierHistoryTS = make(map[uint][]int64)
		}
		for id, vals := range preHist {
			if len(st.CarrierHistory[id]) == 0 {
				st.CarrierHistory[id] = vals
				st.CarrierHistoryTS[id] = preTS[id]
			}
		}
	}
	st.Online = true
	st.OfflineSince = nil
	st.LastUpdated = time.Now().UTC()
	h.mu.Unlock()

	// Close replaced WebSocket connection OUTSIDE h.mu to prevent blocking all Hub operations.
	if replacedConn != nil {
		_ = replacedConn.Close(websocket.StatusGoingAway, "replaced by newer session")
	}

	now := time.Now().UTC()
	if db := h.store.DB(); db != nil {
		_ = db.Model(&store.Node{}).Where("id = ?", ac.nodeID).Update("last_seen_at", &now).Error
	}
}

func (h *Hub) detachAgentLocked(ac *agentConn, now time.Time) bool {
	if h.agents[ac.nodeID] != ac {
		return false
	}
	ac.markRetired()
	delete(h.agents, ac.nodeID)
	delete(h.nodeSpecSynced, ac.nodeID)
	delete(h.lastObservedMeta, ac.nodeID)
	if state := h.liveStates[ac.nodeID]; state != nil {
		state.Online = false
		state.OfflineSince = &now
		state.UserSpeeds = make(map[uint]protocol.UserLiveSpeed)
	}
	return true
}

func (h *Hub) unregisterAgent(ac *agentConn) {
	now := time.Now().UTC()
	h.mu.Lock()
	disconnected := h.detachAgentLocked(ac, now)
	h.mu.Unlock()
	_ = ac.conn.Close(websocket.StatusNormalClosure, "")
	if disconnected {
		h.broadcastProbeSnapshot(context.Background())
	}
}

// RemoveNode 提交节点删除并退役对应 Agent。
func (h *Hub) RemoveNode(nodeID uint, deleteDB func() error) error {
	ac, err := func() (*agentConn, error) {
		h.agentStoreMu.Lock()
		defer h.agentStoreMu.Unlock()
		if err := deleteDB(); err != nil {
			return nil, err
		}

		h.mu.Lock()
		defer h.mu.Unlock()
		active := h.agents[nodeID]
		if active != nil {
			active.markRetired()
		}
		delete(h.agents, nodeID)
		delete(h.liveStates, nodeID)
		delete(h.metricsBuckets, nodeID)
		delete(h.nodeSpecSynced, nodeID)
		delete(h.lastObservedMeta, nodeID)
		return active, nil
	}()
	if err != nil {
		return err
	}
	if ac != nil && ac.conn != nil {
		_ = ac.conn.CloseNow()
	}
	h.broadcastProbeSnapshot(context.Background())
	return nil
}

// DisconnectProbeViewers forcefully closes all active public probe WebSocket viewers (e.g. after setting a probe password).
func (h *Hub) DisconnectProbeViewers() {
	h.mu.Lock()
	viewers := make([]*probeViewer, 0, len(h.probeViewers))
	for v := range h.probeViewers {
		viewers = append(viewers, v)
		delete(h.probeViewers, v)
	}
	h.mu.Unlock()

	for _, v := range viewers {
		_ = v.conn.Close(websocket.StatusPolicyViolation, "probe access policy changed")
	}
}

func buildForCurrentAgent[T any](h *Hub, ac *agentConn, build func() (T, error)) (T, error) {
	var zero T
	h.agentStoreMu.RLock()
	defer h.agentStoreMu.RUnlock()
	if !h.isCurrentAgent(ac) {
		return zero, errAgentRetired
	}
	return build()
}

func (h *Hub) handleCurrentAgentFrame(ctx context.Context, ac *agentConn, env *protocol.Envelope) error {
	if env.Type == protocol.MsgTrafficReport {
		return h.handleTrafficReport(ctx, ac, env)
	}
	// --- 补发配置先等发送通道，再由 buildForCurrentAgent 读取当前库 ---
	if env.Type == protocol.MsgUserDeltaAck {
		return h.handleAgentFrame(ctx, ac, env)
	}
	h.agentStoreMu.RLock()
	defer h.agentStoreMu.RUnlock()
	if !h.isCurrentAgent(ac) {
		return errors.New("Agent 会话已更换")
	}
	return h.handleAgentFrame(ctx, ac, env)
}

func (h *Hub) isCurrentAgent(ac *agentConn) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.agents[ac.nodeID] == ac
}

// PauseAgentsForRestore disconnects all authenticated agent sessions and blocks new handshakes
// or frame processing until the returned unlock function is called after DB cutover completes.
func (h *Hub) PauseAgentsForRestore() func() {
	h.agentStoreMu.Lock()
	h.mu.Lock()
	previous := h.agents
	for _, agent := range previous {
		agent.markRetired()
	}
	h.agents = make(map[uint]*agentConn)
	clear(h.liveStates)
	clear(h.nodeSpecSynced)
	clear(h.lastObservedMeta)
	clear(h.metricsBuckets)
	h.globalSpeedBuf = nil
	h.mu.Unlock()

	for _, agent := range previous {
		if agent.conn != nil {
			_ = agent.conn.CloseNow()
		}
	}
	return h.agentStoreMu.Unlock
}

func (h *Hub) handleAgentFrame(ctx context.Context, ac *agentConn, env *protocol.Envelope) error {
	switch env.Type {
	case protocol.MsgConfigAck:
		var ack protocol.ConfigAckPayload
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			return nil
		}
		h.mu.Lock()
		if h.agents[ac.nodeID] != ac {
			h.mu.Unlock()
			return errAgentRetired
		}
		if ac.awaitingDeltaRepair() && ac.deltaRepairID != env.ID {
			h.mu.Unlock()
			return nil
		}
		ac.deltaRepairID = ""
		if st, exists := h.liveStates[ac.nodeID]; exists {
			if ack.OK {
				st.LastConfigError = ""
			} else {
				st.LastConfigError = ack.Error
			}
		}
		h.mu.Unlock()
		if !ack.OK {
			log.Printf("[hub] node %d config sync v%d FAILED: %s", ac.nodeID, ack.Version, ack.Error)
		}

	case protocol.MsgUserDeltaAck:
		var ack protocol.UserDeltaAckPayload
		if err := json.Unmarshal(env.Payload, &ack); err != nil || ack.OK {
			return nil
		}
		id := h.beginDeltaRepair(ac)
		if id == "" {
			return nil
		}
		log.Printf("[hub] 节点 %d 用户 %d 增量更新失败，补发完整配置", ac.nodeID, ack.UserID)
		sendCtx, cancel := context.WithTimeout(ctx, h.agentPushTimeout())
		defer cancel()
		if err := h.pushConfigWithID(sendCtx, ac, id); err != nil {
			// 发送失败交给现有连接重建流程，避免在故障节点上循环补发。
			return fmt.Errorf("补发完整配置失败: %w", err)
		}

	case protocol.MsgTelemetryPush:
		var tp protocol.TelemetryPushPayload
		if err := json.Unmarshal(env.Payload, &tp); err != nil {
			return nil
		}
		tp.NodeID = ac.nodeID
		h.recordTelemetry(ctx, tp)

	case protocol.MsgTrafficReport:
		return h.handleTrafficReport(ctx, ac, env)

	case protocol.MsgCmdResult:
		var cr protocol.CmdResultPayload
		if err := json.Unmarshal(env.Payload, &cr); err != nil {
			return nil
		}
		h.mu.Lock()
		want, ok := h.pendingCmds[cr.CmdID]
		if ok && want.owner == ac && h.agents[ac.nodeID] == ac {
			delete(h.pendingCmds, cr.CmdID)
			want.result <- cr
		}
		h.mu.Unlock()
	}
	return nil
}

func (h *Hub) handleTrafficReport(ctx context.Context, ac *agentConn, env *protocol.Envelope) error {
	var tr protocol.TrafficReportPayload
	if err := json.Unmarshal(env.Payload, &tr); err != nil {
		return fmt.Errorf("解码计费上报帧失败: %w", err)
	}
	tr.NodeID = ac.nodeID
	var ledgerDB *gorm.DB
	var res *store.IngestTrafficResult
	var ingestErr error
	ackErr := ac.sendBuilt(ctx, func(sendCtx context.Context) (*protocol.Envelope, error) {
		return buildForCurrentAgent(h, ac, func() (*protocol.Envelope, error) {
			ledgerDB = h.store.DB()
			res, ingestErr = h.store.IngestTrafficReport(sendCtx, tr, time.Now().UTC())
			ack := protocol.TrafficAckPayload{BatchID: tr.BatchID, OK: ingestErr == nil}
			if res != nil {
				ack.Duplicate = res.Duplicate
				ack.BlockedClients = res.BlockedClients
				ack.QuotaRemaining = res.QuotaRemaining
			}
			return protocol.NewEnvelope(protocol.MsgTrafficAck, env.ID, ack)
		})
	})
	if ingestErr != nil {
		return fmt.Errorf("计费批次 %s 入账或读取策略失败: %w", tr.BatchID, ingestErr)
	}
	if res != nil && len(res.NewlyBlockedUsers) > 0 {
		go h.pushCurrentQuotaBlocks(ledgerDB, res.NewlyBlockedUsers)
	}
	if ackErr != nil {
		return fmt.Errorf("发送计费批次 %s 回执: %w", tr.BatchID, ackErr)
	}
	return nil
}

func (h *Hub) recordTelemetry(ctx context.Context, tp protocol.TelemetryPushPayload) {
	probeEnabled := h.IsProbeEnabled(ctx)
	now := time.Now().UTC()
	nowUnix := now.Unix()
	obsMeta := observedNodeMeta{
		ipv4: tp.PublicIPv4,
		ipv6: tp.PublicIPv6,
		cc:   normalizeCountryCode(tp.CountryCode),
	}

	h.mu.Lock()
	st, ok := h.liveStates[tp.NodeID]
	if !ok {
		st = &NodeLiveState{
			CarrierHistory:   make(map[uint][]float64),
			CarrierHistoryTS: make(map[uint][]int64),
			UserSpeeds:       make(map[uint]protocol.UserLiveSpeed),
		}
		h.liveStates[tp.NodeID] = st
	}
	if st.CarrierHistory == nil {
		st.CarrierHistory = make(map[uint][]float64)
	}
	if st.CarrierHistoryTS == nil {
		st.CarrierHistoryTS = make(map[uint][]int64)
	}
	// Preserve previously known static specs if an incoming tick omits them.
	if tp.OS == "" {
		tp.OS = st.LastTelemetry.OS
	}
	if tp.Arch == "" {
		tp.Arch = st.LastTelemetry.Arch
	}
	if tp.Kernel == "" {
		tp.Kernel = st.LastTelemetry.Kernel
	}
	if tp.CPUModel == "" {
		tp.CPUModel = st.LastTelemetry.CPUModel
	}
	if tp.Virtualization == "" {
		tp.Virtualization = st.LastTelemetry.Virtualization
	}

	st.Online = true
	st.OfflineSince = nil
	st.LastTelemetry = tp
	st.LastUpdated = now

	needSpecPersist := false
	if (tp.OS != "" || tp.CPUModel != "") && !h.nodeSpecSynced[tp.NodeID] {
		h.nodeSpecSynced[tp.NodeID] = true
		needSpecPersist = true
	}

	needMetaCheck := false
	if (obsMeta.ipv4 != "" || obsMeta.ipv6 != "" || obsMeta.cc != "") && h.lastObservedMeta[tp.NodeID] != obsMeta {
		h.lastObservedMeta[tp.NodeID] = obsMeta
		needMetaCheck = true
	}

	pt := LiveSpeedPoint{Timestamp: nowUnix, UpBps: tp.NetUpBps, DownBps: tp.NetDownBps}
	st.SpeedHistory = appendBounded(st.SpeedHistory, maxSpeedHistoryPoints, pt)

	next := make(map[uint]protocol.UserLiveSpeed, len(tp.UserSpeeds))
	for _, us := range tp.UserSpeeds {
		next[us.UserID] = us
	}
	st.UserSpeeds = next

	if probeEnabled {
		for _, c := range tp.Carriers {
			id := c.TargetID
			if id == 0 {
				continue
			}
			hist := appendBounded(st.CarrierHistory[id], maxCarrierHistoryPoints, c.RTTMs)
			tsHist := appendBounded(st.CarrierHistoryTS[id], maxCarrierHistoryPoints, nowUnix)
			// Keep timestamps aligned 1:1 with RTT history even if pre-existing slices differed.
			if len(tsHist) < len(hist) {
				pad := len(hist) - len(tsHist)
				aligned := make([]int64, len(hist), maxCarrierHistoryPoints)
				for i := 0; i < pad; i++ {
					aligned[i] = nowUnix - int64(len(hist)-i)*30
				}
				copy(aligned[pad:], tsHist)
				tsHist = aligned
			} else if len(tsHist) > len(hist) {
				copy(tsHist, tsHist[len(tsHist)-len(hist):])
				tsHist = tsHist[:len(hist)]
			}
			st.CarrierHistory[id], st.CarrierHistoryTS[id] = hist, tsHist
		}
	}

	// Recompute aggregate global speed point across all online nodes, coalescing sub-2s multi-node bursts.
	var totalUp, totalDown int64
	for _, s := range h.liveStates {
		if s.Online {
			totalUp += s.LastTelemetry.NetUpBps
			totalDown += s.LastTelemetry.NetDownBps
		}
	}
	gPt := LiveSpeedPoint{Timestamp: nowUnix, UpBps: totalUp, DownBps: totalDown}
	if n := len(h.globalSpeedBuf); n > 0 && nowUnix-h.globalSpeedBuf[n-1].Timestamp < 2 {
		h.globalSpeedBuf[n-1] = gPt
	} else {
		h.globalSpeedBuf = appendBounded(h.globalSpeedBuf, maxSpeedHistoryPoints, gPt)
	}
	h.mu.Unlock()

	// Fold 2s telemetry into 1-minute aggregated NodeMetricsHistory rows only when probe module is enabled.
	if probeEnabled {
		h.foldMetricsBucket(ctx, tp, now)
	}

	if needSpecPersist && h.store != nil {
		patch := map[string]any{}
		if tp.OS != "" {
			patch["os_info"] = tp.OS
		}
		if tp.Arch != "" {
			patch["arch"] = tp.Arch
		}
		if tp.Kernel != "" {
			patch["kernel_version"] = tp.Kernel
		}
		if tp.CPUModel != "" {
			patch["cpu_model"] = tp.CPUModel
		}
		if tp.Virtualization != "" {
			patch["virtualization"] = tp.Virtualization
		}
		if len(patch) > 0 {
			_ = h.store.DB().WithContext(ctx).Model(&store.Node{}).Where("id = ?", tp.NodeID).Updates(patch).Error
		}
	}

	if needMetaCheck && h.store != nil {
		var node store.Node
		if err := h.store.ReadDB().WithContext(ctx).Select("id, public_ipv4, public_ipv6, region_code").First(&node, tp.NodeID).Error; err == nil {
			patch := map[string]any{}
			if obsMeta.ipv4 != "" && (node.PublicIPv4 == "" || node.PublicIPv4 == "127.0.0.1") {
				patch["public_ipv4"] = obsMeta.ipv4
				patch["has_ipv4"] = true
			}
			if obsMeta.ipv6 != "" && (node.PublicIPv6 == "" || node.PublicIPv6 == "::1") {
				patch["public_ipv6"] = obsMeta.ipv6
				patch["has_ipv6"] = true
			}
			if obsMeta.cc != "" && (strings.TrimSpace(node.RegionCode) == "" || strings.EqualFold(strings.TrimSpace(node.RegionCode), "AUTO")) {
				patch["region_code"] = obsMeta.cc
			}
			if len(patch) > 0 {
				_ = h.store.DB().WithContext(ctx).Model(&store.Node{}).Where("id = ?", tp.NodeID).Updates(patch).Error
			}
		}
	}

	// Persist periodic carrier latency samples into SQLite only when probe module is enabled.
	if probeEnabled && len(tp.Carriers) > 0 {
		logs := make([]store.NodeLatencyLog, 0, len(tp.Carriers))
		for _, c := range tp.Carriers {
			if c.TargetID == 0 {
				continue
			}
			logs = append(logs, store.NodeLatencyLog{
				NodeID:    tp.NodeID,
				TargetID:  c.TargetID,
				RTTMs:     c.RTTMs,
				LossRate:  c.LossRate,
				SampledAt: now,
			})
		}
		if len(logs) > 0 {
			_ = h.store.DB().WithContext(ctx).Create(&logs).Error
		}
	}

	// Broadcast sanitized snapshot to connected public probe viewers (coalesced).
	if probeEnabled {
		h.scheduleProbeBroadcast()
	}
}

// 调用方持有 h.mu。回执丢失时允许下一次失败重新触发补发。
func (ac *agentConn) awaitingDeltaRepair() bool {
	return ac.deltaRepairID != "" && time.Now().Before(ac.deltaRepairUntil)
}

// beginDeltaRepair 合并同一批失败回执，旧连接不能覆盖新连接的同步状态。
func (h *Hub) beginDeltaRepair(ac *agentConn) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agents[ac.nodeID] != ac || ac.awaitingDeltaRepair() {
		return ""
	}
	ac.deltaRepairID = uuid.NewString()
	ac.deltaRepairUntil = time.Now().Add(h.agentPushTimeout())
	if st := h.liveStates[ac.nodeID]; st != nil {
		st.LastConfigError = "用户增量更新失败，等待完整配置同步"
	}
	return ac.deltaRepairID
}

func (h *Hub) pushConfigToAgent(ctx context.Context, ac *agentConn) error {
	return h.pushConfigWithID(ctx, ac, uuid.NewString())
}

func (h *Hub) pushConfigWithID(ctx context.Context, ac *agentConn, id string) error {
	if ac == nil {
		return nil // Agent offline; will auto-sync on next reconnect.
	}
	return ac.sendBuilt(ctx, func(sendCtx context.Context) (*protocol.Envelope, error) {
		return buildForCurrentAgent(h, ac, func() (*protocol.Envelope, error) {
			cfg, err := BuildNodeConfig(sendCtx, h.store, ac.nodeID)
			if err != nil {
				return nil, err
			}
			return protocol.NewEnvelope(protocol.MsgConfigSync, id, cfg)
		})
	})
}

// PushConfigSync builds and pushes the latest ConfigSyncPayload to one connected Agent.
func (h *Hub) PushConfigSync(ctx context.Context, nodeID uint) error {
	h.mu.RLock()
	ac := h.agents[nodeID]
	h.mu.RUnlock()
	return h.pushConfigToAgent(ctx, ac)
}

// BroadcastConfigSync pushes refreshed configurations concurrently to all currently connected Agents.
func (h *Hub) BroadcastConfigSync(ctx context.Context) {
	h.mu.RLock()
	ids := make([]uint, 0, len(h.agents))
	for id := range h.agents {
		ids = append(ids, id)
	}
	h.mu.RUnlock()
	if len(ids) == 0 {
		return
	}
	timeout := h.agentPushTimeout()
	pushOne := func(nodeID uint) {
		nodeCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := h.PushConfigSync(nodeCtx, nodeID); err != nil &&
			ctx.Err() == nil && !errors.Is(err, errAgentRetired) {
			log.Printf("[hub] 节点 %d 配置同步失败: %v", nodeID, err)
		}
	}
	if len(ids) == 1 {
		pushOne(ids[0])
		return
	}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, id := range ids {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		nodeID := id
		wg.Go(func() {
			defer func() { <-sem }()
			pushOne(nodeID)
		})
	}
	wg.Wait()
}

// PushUserDelta hot-pushes a single-user change concurrently to all connected Agents without interrupting other users.
func (h *Hub) PushUserDelta(ctx context.Context, action protocol.UserDeltaAction, user protocol.UserPolicy, tags []string) {
	env, err := protocol.NewEnvelope(protocol.MsgUserDelta, uuid.NewString(), protocol.UserDeltaPayload{
		Action: action, User: user, InboundTags: tags,
	})
	if err != nil {
		return
	}
	h.forEachAgent(ctx, func(nodeCtx context.Context, ac *agentConn) error {
		return ac.sendBuilt(nodeCtx, func(context.Context) (*protocol.Envelope, error) {
			return buildForCurrentAgent(h, ac, func() (*protocol.Envelope, error) {
				return env, nil
			})
		})
	})
}

func (h *Hub) forEachAgent(ctx context.Context, send func(context.Context, *agentConn) error) {
	h.mu.RLock()
	conns := make([]*agentConn, 0, len(h.agents))
	for _, ac := range h.agents {
		conns = append(conns, ac)
	}
	h.mu.RUnlock()
	if len(conns) == 0 {
		return
	}

	timeout := h.agentPushTimeout()
	run := func(ac *agentConn) {
		nodeCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := send(nodeCtx, ac); err != nil &&
			ctx.Err() == nil && !errors.Is(err, errAgentRetired) {
			log.Printf("[hub] 向节点 %d 下发策略失败: %v", ac.nodeID, err)
		}
	}
	if len(conns) == 1 {
		run(conns[0])
		return
	}
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, ac := range conns {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		target := ac
		wg.Go(func() {
			defer func() { <-sem }()
			run(target)
		})
	}
	wg.Wait()
}

func (h *Hub) pushCurrentQuotaBlocks(ledgerDB *gorm.DB, users []store.User) {
	if len(users) == 0 || h.store == nil {
		return
	}
	h.forEachAgent(context.Background(), func(nodeCtx context.Context, ac *agentConn) error {
		for batch := range slices.Chunk(users, 128) {
			err := ac.sendFramesBuilt(nodeCtx, func(ctx context.Context) ([]*protocol.Envelope, error) {
				return buildForCurrentAgent(h, ac, func() ([]*protocol.Envelope, error) {
					if h.store == nil || h.store.DB() != ledgerDB {
						return nil, nil
					}
					ids := make([]uint, 0, len(batch))
					for _, u := range batch {
						ids = append(ids, u.ID)
					}
					var current []store.User
					err := h.store.ReadDB().WithContext(ctx).
						Select("id", "uuid", "username", "enabled", "expire_at", "plan_id",
							"traffic_used_bytes", "traffic_limit_override").
						Preload("Plan", func(tx *gorm.DB) *gorm.DB {
							return tx.Select("id", "traffic_limit_bytes")
						}).Where("id IN ?", ids).Find(&current).Error
					if err != nil {
						return nil, err
					}
					byID := make(map[uint]store.User, len(current))
					for _, u := range current {
						byID[u.ID] = u
					}
					now := time.Now().UTC()
					frames := make([]*protocol.Envelope, 0, len(current))
					for _, previous := range batch {
						u, exists := byID[previous.ID]
						if !exists || u.UUID != previous.UUID || !u.IsBlockedAt(now) {
							continue
						}
						quotaOnly := u.ProxyEnabledAt(now)
						frame, err := protocol.NewEnvelope(protocol.MsgUserDelta, uuid.NewString(), protocol.UserDeltaPayload{
							Action:    protocol.UserDeltaBlock,
							QuotaOnly: quotaOnly,
							User: protocol.UserPolicy{
								UserID:   u.ID,
								UUID:     u.UUID,
								Username: u.Username,
								Enabled:  quotaOnly,
							},
						})
						if err != nil {
							return nil, err
						}
						frames = append(frames, frame)
					}
					return frames, nil
				})
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// PushPlanScopedUserDelta re-reads the user's current DB authorization policy inside each connected Agent's
// write gate and sends any paired remove/upsert deltas atomically within one write window.
func (h *Hub) PushPlanScopedUserDelta(ctx context.Context, user *store.User) {
	if user == nil || h.store == nil {
		return
	}
	id, key := user.ID, user.UUID
	h.forEachAgent(ctx, func(nodeCtx context.Context, ac *agentConn) error {
		return ac.sendFramesBuilt(nodeCtx, func(sendCtx context.Context) ([]*protocol.Envelope, error) {
			return buildForCurrentAgent(h, ac, func() ([]*protocol.Envelope, error) {
				return h.buildCurrentUserDelta(sendCtx, ac.nodeID, id, key)
			})
		})
	})
}

func (h *Hub) buildCurrentUserDelta(ctx context.Context, nodeID, userID uint, key string) ([]*protocol.Envelope, error) {
	rawReadDB := h.store.ReadDB()
	if rawReadDB == nil {
		return nil, errors.New("database unavailable")
	}
	db := rawReadDB.WithContext(ctx)
	var user store.User
	err := queryAuthorizedUsers(db).Where("id = ? AND uuid = ?", userID, key).Take(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	blocked := user.IsBlockedAt(now)
	policy := protocol.UserPolicy{
		UserID:          user.ID,
		Username:        user.Username,
		UUID:            user.UUID,
		Password:        deriveSS2022UserKey(user.UUID),
		SpeedLimitKbps:  user.EffectiveSpeedLimitKbps(),
		MaxConnections:  user.Plan.MaxConnections,
		MaxOnlineIPs:    user.Plan.MaxOnlineIPs,
		OverLimitAction: user.Plan.OverLimitAction,
		Enabled:         !blocked,
	}

	frames := make([]*protocol.Envelope, 0, 2)
	add := func(action protocol.UserDeltaAction, tags []string) error {
		frame, err := protocol.NewEnvelope(protocol.MsgUserDelta, uuid.NewString(), protocol.UserDeltaPayload{
			Action: action, InboundTags: tags, User: policy,
		})
		if err == nil {
			frames = append(frames, frame)
		}
		return err
	}
	if blocked {
		if !user.ProxyEnabledAt(now) {
			err := add(protocol.UserDeltaBlock, nil)
			return frames, err
		}
		var node store.Node
		err := db.Select("id", "monitor_only").First(&node, nodeID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if node.MonitorOnly {
			return nil, nil
		}
		cfg, err := BuildNodeConfig(ctx, h.store, nodeID)
		if err != nil {
			return nil, err
		}
		frame, err := protocol.NewEnvelope(protocol.MsgConfigSync, uuid.NewString(), cfg)
		if err != nil {
			return nil, err
		}
		return []*protocol.Envelope{frame}, nil
	}

	var node store.Node
	err = db.Select("id", "name", "monitor_only", "traffic_multiplier").First(&node, nodeID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if node.MonitorOnly {
		return nil, nil
	}
	policy.QuotaRemainingBytes = store.ComputeQuotaRemainingBytes(&user, node.TrafficMultiplier, now)

	var inbounds []store.Inbound
	if err := db.Select("id", "tag", "tags_json").
		Where("node_id = ? AND enabled = ?", nodeID, true).
		Order("id asc").Find(&inbounds).Error; err != nil {
		return nil, err
	}
	acl := compilePlanACL(user.Plan)
	nodeName := strings.ToLower(node.Name)
	var allow, deny []string
	for _, inb := range inbounds {
		if acl.allows(inb.ID, parseLowerTags(inb.TagsJSON), nodeName) {
			allow = append(allow, inb.Tag)
		} else {
			deny = append(deny, inb.Tag)
		}
	}
	if len(deny) > 0 {
		if err := add(protocol.UserDeltaRemove, deny); err != nil {
			return nil, err
		}
	}
	if len(allow) > 0 {
		if err := add(protocol.UserDeltaUpsert, allow); err != nil {
			return nil, err
		}
	} else if len(deny) == 0 {
		if err := add(protocol.UserDeltaRemove, nil); err != nil {
			return nil, err
		}
	}
	return frames, nil
}

// SendCommand executes a structured maintenance action on an online Agent and awaits its result.
func (h *Hub) SendCommand(ctx context.Context, nodeID uint, action string, payload any) (*protocol.CmdResultPayload, error) {
	h.mu.RLock()
	ac := h.agents[nodeID]
	h.mu.RUnlock()
	if ac == nil {
		return nil, errors.New("node agent is offline")
	}
	if action == "self_update" {
		if h.store == nil {
			return nil, errors.New("数据库暂不可用，无法确认节点类型")
		}
		db := h.store.ReadDB()
		if db == nil {
			return nil, errors.New("数据库暂不可用，无法确认节点类型")
		}
		var node store.Node
		if err := db.WithContext(ctx).Select("is_standalone").First(&node, nodeID).Error; err != nil {
			return nil, fmt.Errorf("检查节点类型: %w", err)
		}
		if node.IsStandalone {
			return nil, errors.New("内嵌 Agent 随 Master 一起升级")
		}
	}

	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	cmdID := uuid.NewString()
	resCh := make(chan protocol.CmdResultPayload, 1)

	h.mu.Lock()
	if h.agents[nodeID] != ac {
		h.mu.Unlock()
		return nil, errAgentRetired
	}
	h.pendingCmds[cmdID] = pendingAgentCommand{owner: ac, result: resCh}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pendingCmds, cmdID)
		h.mu.Unlock()
	}()

	env, err := protocol.NewEnvelope(protocol.MsgCmdExec, cmdID, protocol.CmdExecPayload{
		CmdID:   cmdID,
		Action:  action,
		Payload: raw,
	})
	if err != nil {
		return nil, err
	}
	if err := ac.send(ctx, env); err != nil {
		return nil, err
	}

	timeout := 30 * time.Second
	switch action {
	case "install_iperf3", "harden_swap":
		timeout = 180 * time.Second
	case "self_update":
		// 预留下载、自检和备份后的回执时间。
		timeout = 120 * time.Second
	case "rollback_network", "tune_network", "tcpfit_archives":
		timeout = 90 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-resCh:
		return &res, nil
	case <-ac.done:
		select {
		case res := <-resCh:
			return &res, nil
		default:
			return nil, errors.New("Agent 连接已结束，命令结果未知")
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("agent command timed out")
	}
}

// AcquireLiveWatcher increments observer count and tells online Agents to stream per-user live speeds.
func (h *Hub) AcquireLiveWatcher(ctx context.Context) func() {
	if h.liveWatchers.Add(1) == 1 {
		h.broadcastWatchLive(ctx, true)
	}
	return func() {
		if h.liveWatchers.Add(-1) == 0 {
			h.broadcastWatchLive(context.Background(), false)
		}
	}
}

func (h *Hub) broadcastWatchLive(ctx context.Context, enabled bool) {
	env, err := protocol.NewEnvelope(protocol.MsgWatchLive, "", protocol.WatchLivePayload{Enabled: enabled})
	if err != nil {
		return
	}
	h.forEachAgent(ctx, func(nodeCtx context.Context, ac *agentConn) error {
		return ac.send(nodeCtx, env)
	})
}

// LiveSnapshot returns a deep-copied read-only snapshot of all nodes' in-memory live telemetry.
func (h *Hub) LiveSnapshot() (map[uint]*NodeLiveState, []LiveSpeedPoint) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[uint]*NodeLiveState, len(h.liveStates))
	for id, st := range h.liveStates {
		cp := *st
		if st.OfflineSince != nil {
			t := *st.OfflineSince
			cp.OfflineSince = &t
		}
		cp.SpeedHistory = append([]LiveSpeedPoint(nil), st.SpeedHistory...)
		cp.UserSpeeds = make(map[uint]protocol.UserLiveSpeed, len(st.UserSpeeds))
		for uid, us := range st.UserSpeeds {
			cp.UserSpeeds[uid] = us
		}
		cp.CarrierHistory = make(map[uint][]float64, len(st.CarrierHistory))
		for k, s := range st.CarrierHistory {
			cp.CarrierHistory[k] = append([]float64(nil), s...)
		}
		cp.CarrierHistoryTS = make(map[uint][]int64, len(st.CarrierHistoryTS))
		for k, s := range st.CarrierHistoryTS {
			cp.CarrierHistoryTS[k] = append([]int64(nil), s...)
		}
		out[id] = &cp
	}
	gbuf := append([]LiveSpeedPoint(nil), h.globalSpeedBuf...)
	return out, gbuf
}

// LiveSummarySnapshot returns a lightweight read-only copy of online status, latest telemetry,
// and active per-user speeds without copying carrier/speed history rings.
func (h *Hub) LiveSummarySnapshot(includeGlobalSpeed bool) (map[uint]*NodeLiveState, []LiveSpeedPoint) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[uint]*NodeLiveState, len(h.liveStates))
	for id, st := range h.liveStates {
		cp := &NodeLiveState{
			Online:          st.Online,
			LastTelemetry:   st.LastTelemetry,
			LastUpdated:     st.LastUpdated,
			LastConfigError: st.LastConfigError,
		}
		if st.OfflineSince != nil {
			t := *st.OfflineSince
			cp.OfflineSince = &t
		}
		if len(st.UserSpeeds) > 0 {
			cp.UserSpeeds = make(map[uint]protocol.UserLiveSpeed, len(st.UserSpeeds))
			for uid, us := range st.UserSpeeds {
				cp.UserSpeeds[uid] = us
			}
		}
		out[id] = cp
	}
	var gbuf []LiveSpeedPoint
	if includeGlobalSpeed && len(h.globalSpeedBuf) > 0 {
		gbuf = append([]LiveSpeedPoint(nil), h.globalSpeedBuf...)
	}
	return out, gbuf
}

// LiveArchitectures 返回上报过的节点架构。
func (h *Hub) LiveArchitectures() map[uint]string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[uint]string, len(h.liveStates))
	for id, state := range h.liveStates {
		if arch := state.LastTelemetry.Arch; arch != "" {
			out[id] = arch
		}
	}
	return out
}

type AgentVersionState struct {
	Online  bool
	Version string
	Arch    string
}

// LiveAgentVersions 读取版本页面需要的在线状态和构建信息。
func (h *Hub) LiveAgentVersions() map[uint]AgentVersionState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	versions := make(map[uint]AgentVersionState, len(h.liveStates))
	for id, node := range h.liveStates {
		versions[id] = AgentVersionState{
			Online:  node.Online,
			Version: node.LastTelemetry.AgentVersion,
			Arch:    node.LastTelemetry.Arch,
		}
	}
	return versions
}

type AlertNodeState struct {
	Online              bool
	OfflineSince        time.Time
	CPUPercent, Load1   float64
	MemUsed, MemTotal   uint64
	DiskUsed, DiskTotal uint64
}

// AlertSnapshot 读取告警评估需要的状态与资源字段。
func (h *Hub) AlertSnapshot() map[uint]AlertNodeState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	state := make(map[uint]AlertNodeState, len(h.liveStates))
	for id, node := range h.liveStates {
		t := node.LastTelemetry
		item := AlertNodeState{
			Online: node.Online, CPUPercent: t.CPUPercent, Load1: t.Load1,
			MemUsed: t.MemUsed, MemTotal: t.MemTotal,
			DiskUsed: t.DiskUsed, DiskTotal: t.DiskTotal,
		}
		if node.OfflineSince != nil {
			item.OfflineSince = *node.OfflineSince
		}
		state[id] = item
	}
	return state
}

func addLiveSpeed(total *protocol.UserLiveSpeed, sample protocol.UserLiveSpeed) {
	total.UpBps += sample.UpBps
	total.DownBps += sample.DownBps
	total.ActiveConns += sample.ActiveConns
	total.OnlineIPs += sample.OnlineIPs
}

// LiveUserTotal aggregates live speeds, active connections, and reported online IPs
// for a single user across all currently online nodes without cloning node maps.
func (h *Hub) LiveUserTotal(userID uint) protocol.UserLiveSpeed {
	h.mu.RLock()
	defer h.mu.RUnlock()
	total := protocol.UserLiveSpeed{UserID: userID}
	for _, node := range h.liveStates {
		if node.Online {
			addLiveSpeed(&total, node.UserSpeeds[userID])
		}
	}
	return total
}

// LiveUserTotals aggregates per-user live speeds, active connections, and reported online IPs
// across all currently online nodes in a single read-locked pass without copying node maps.
func (h *Hub) LiveUserTotals() map[uint]protocol.UserLiveSpeed {
	h.mu.RLock()
	defer h.mu.RUnlock()
	totals := make(map[uint]protocol.UserLiveSpeed)
	for _, node := range h.liveStates {
		if !node.Online {
			continue
		}
		for userID, speed := range node.UserSpeeds {
			total := totals[userID]
			total.UserID = userID
			addLiveSpeed(&total, speed)
			totals[userID] = total
		}
	}
	return totals
}

// IsNodeOnline reports whether an Agent currently maintains an active WSS session.
func (h *Hub) IsNodeOnline(nodeID uint) bool {
	h.mu.RLock()
	_, ok := h.agents[nodeID]
	h.mu.RUnlock()
	return ok
}

// ComputeMonthlyNodeTraffic calculates monthly (used, rx, tx) bytes for a node
// applying manual calibration offsets and configured TrafficCalcMode (both | up_only | down_only | max).
func ComputeMonthlyNodeTraffic(node store.Node, rawTotal, rawRx, rawTx int64) (used, rx, tx int64) {
	if rawRx == 0 && rawTx == 0 && rawTotal > 0 {
		rawRx = rawTotal / 2
		rawTx = rawTotal - rawRx
	}
	rx = rawRx + node.TrafficOffsetRx
	tx = rawTx + node.TrafficOffsetTx
	if rx < 0 {
		rx = 0
	}
	if tx < 0 {
		tx = 0
	}
	switch strings.ToLower(strings.TrimSpace(node.TrafficCalcMode)) {
	case "up_only":
		used = tx
	case "down_only":
		used = rx
	case "max":
		if tx > rx {
			used = tx
		} else {
			used = rx
		}
	default: // both
		used = rx + tx
	}
	return used, rx, tx
}

// PruneStaleCarriers removes deleted, disabled, or renamed probe targets from in-memory ring buffers
// across all live nodes and immediately broadcasts a synchronized probe snapshot.
func (h *Hub) PruneStaleCarriers(ctx context.Context) {
	if h.store == nil {
		return
	}
	rdb := h.store.ReadDB().WithContext(ctx)
	var enabledTargets []store.ProbeTarget
	_ = rdb.Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&enabledTargets).Error
	var nodes []store.Node
	_ = rdb.Find(&nodes).Error
	nodeByID := make(map[uint]store.Node, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	h.mu.Lock()
	for nid, st := range h.liveStates {
		if st == nil {
			continue
		}
		allowed := make(map[uint]struct{})
		if node, ok := nodeByID[nid]; ok {
			for _, target := range ResolveNodeProbeTargets(node, enabledTargets) {
				allowed[target.TargetID] = struct{}{}
			}
		} else {
			for _, target := range enabledTargets {
				allowed[target.ID] = struct{}{}
			}
		}
		for id := range st.CarrierHistory {
			if _, keep := allowed[id]; !keep {
				delete(st.CarrierHistory, id)
			}
		}
		for id := range st.CarrierHistoryTS {
			if _, keep := allowed[id]; !keep {
				delete(st.CarrierHistoryTS, id)
			}
		}
	}
	h.mu.Unlock()

	h.broadcastProbeSnapshot(ctx)
}

func normalizeCountryCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if len(s) != 2 {
		return ""
	}
	if s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
		return ""
	}
	return s
}

// BuildPublicProbeSnapshot compiles the strictly sanitized ProbeSnapshot consumed by built-in
// and user-uploaded custom probe skins. Real IPs, proxy ports, internal remarks, and user metrics are NEVER included.
func (h *Hub) BuildPublicProbeSnapshot(ctx context.Context) protocol.ProbeSnapshot {
	now := time.Now().UTC()
	siteTitle := h.store.GetSetting(ctx, store.SettingProbeSiteTitle, "Server Monitor")
	subtitle := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeSubtitle, ""))
	faviconURL := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeFaviconURL, ""))
	footerText := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeFooterText, ""))
	showBilling := strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowBilling, "false"), "true")
	showSpecs := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowSpecs, "true"), "false")
	showIPFlags := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowIPFlags, "true"), "false")
	showTraffic := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowTraffic, "true"), "false")
	showExpire := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowExpire, "true"), "false")
	showCarriers := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowCarriers, "true"), "false")
	showRemaining := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeShowRemaining, "true"), "false")
	assetCurrency := strings.ToUpper(strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeAssetCurrency, "CNY")))
	if assetCurrency == "" {
		assetCurrency = "CNY"
	}
	assetSymbol := CurrencySymbol(assetCurrency)
	assetPeriod := strings.ToLower(strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeAssetPeriod, "monthly")))
	if assetPeriod != "yearly" && assetPeriod != "remaining" {
		assetPeriod = "monthly"
	}
	builtinTheme := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeTheme, "classic"))
	if builtinTheme == "" {
		builtinTheme = "classic"
	}
	builtinNight := !strings.EqualFold(h.store.GetSetting(ctx, store.SettingProbeNight, "true"), "false")
	defaultView := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeDefaultView, "grid"))
	if defaultView == "" {
		defaultView = "grid"
	}
	defaultLang := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeDefaultLang, "zh"))
	if defaultLang == "" {
		defaultLang = "zh"
	}
	defaultSort := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeDefaultSort, "default"))
	if defaultSort == "" {
		defaultSort = "default"
	}
	announcement := strings.TrimSpace(h.store.GetSetting(ctx, store.SettingProbeAnnouncement, ""))

	fxRates := LoadFXRates(ctx, h.store)

	var nodes []store.Node
	_ = h.store.ReadDB().WithContext(ctx).Where("public_visible = ?", true).Order("sort_order asc, id asc").Find(&nodes).Error

	// Query each node's real monthly cycle traffic respecting its individual QuotaResetDay (1..28).
	var cycleTraffic map[uint]NodeCycleTraffic
	if showTraffic {
		cycleTraffic = QueryNodesCycleTraffic(ctx, h.store, nodes, now)
	}

	// Authoritative enabled global probe targets — guarantees Settings <-> Homepage 1:1 parity!
	var enabledTargets []store.ProbeTarget
	if showCarriers {
		_ = h.store.ReadDB().WithContext(ctx).Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&enabledTargets).Error
	}

	sla24hMap := h.getCached24hSLAMap(ctx, nodes, now)

	h.mu.RLock()
	snap := protocol.ProbeSnapshot{
		SiteTitle:       siteTitle,
		Subtitle:        subtitle,
		FaviconURL:      faviconURL,
		FooterText:      footerText,
		BuiltinTheme:    builtinTheme,
		BuiltinNight:    &builtinNight,
		DefaultView:     defaultView,
		DefaultLang:     defaultLang,
		DefaultSort:     defaultSort,
		ShowSpecs:       showSpecs,
		ShowIPFlags:     showIPFlags,
		ShowTraffic:     showTraffic,
		ShowExpire:      showExpire,
		ShowCarriers:    showCarriers,
		ShowRemaining:   showRemaining,
		AssetCurrency:   assetCurrency,
		AssetSymbol:     assetSymbol,
		AssetPeriod:     assetPeriod,
		Announcement:    announcement,
		BillingVisible:  showBilling,
		TotalCount:      len(nodes),
		GeneratedAtUnix: now.Unix(),
		Nodes:           make([]protocol.ProbeNodePublic, 0, len(nodes)),
	}

	var totalMonthlyCNY, totalYearlyCNY, totalRemainingCNY float64
	for _, n := range nodes {
		st := h.liveStates[n.ID]
		online := st != nil && st.Online
		if online {
			snap.OnlineCount++
		}

		var tags []string
		if strings.TrimSpace(n.TagsJSON) != "" && n.TagsJSON != "[]" {
			_ = json.Unmarshal([]byte(n.TagsJSON), &tags)
		}

		regCode := strings.ToUpper(strings.TrimSpace(n.RegionCode))
		if regCode == "" {
			regCode = "AUTO"
		}

		var uptime24h *float64
		if pct, ok := sla24hMap[n.ID]; ok {
			v := pct
			uptime24h = &v
		}

		pub := protocol.ProbeNodePublic{
			ID:           n.ID,
			Alias:        n.Name,
			GroupName:    n.GroupName,
			RegionCode:   regCode,
			SortOrder:    n.SortOrder,
			Tags:         tags,
			Online:       online,
			HasIPv4:      showIPFlags && n.HasIPv4,
			HasIPv6:      showIPFlags && n.HasIPv6,
			Uptime24hPct: uptime24h,
		}
		if showTraffic {
			ct := cycleTraffic[n.ID]
			calcMode := n.TrafficCalcMode
			if calcMode == "" {
				calcMode = "both"
			}
			resetDay := n.QuotaResetDay
			if resetDay < 1 || resetDay > 28 {
				resetDay = 1
			}
			pub.MonthlyQuotaBytes = n.MonthlyQuotaBytes
			pub.MonthlyUsedBytes = ct.Used
			pub.MonthlyRxBytes = ct.Rx
			pub.MonthlyTxBytes = ct.Tx
			pub.TrafficCalcMode = calcMode
			pub.TrafficResetDay = resetDay
		}
		if showSpecs {
			pub.OS = n.OSInfo
			pub.Arch = n.Arch
			pub.Kernel = n.KernelVersion
			pub.CPUModel = n.CPUModel
			pub.Virtualization = n.Virtualization
		}

		val := ComputeNodeAssetValuation(n, fxRates, now)
		if showExpire {
			pub.ExpireDays = val.ExpireDays
			pub.ExpireDate = val.ExpireDate
		}
		if showBilling {
			totalMonthlyCNY += val.MonthlyCNY
			totalYearlyCNY += val.YearlyCNY
			totalRemainingCNY += val.RemainingCNY

			remConverted := ConvertFromCNY(val.RemainingCNY, assetCurrency, fxRates)
			remLabel := ""
			if showRemaining && remConverted > 0 {
				remLabel = fmt.Sprintf("%s%.2f", assetSymbol, remConverted)
			}
			expDate := ""
			var expDays *int
			if showExpire {
				expDate = val.ExpireDate
				expDays = val.ExpireDays
			}
			pub.Billing = &protocol.ProbeBillingPublic{
				Currency:       n.BillingCurrency,
				Amount:         n.BillingAmount,
				Cycle:          n.BillingCycle,
				AutoRenew:      n.BillingAutoRenew,
				DisplayLabel:   FormatBillingBadge(n.BillingCurrency, n.BillingAmount, n.BillingCycle),
				ExpireDays:     expDays,
				ExpireDate:     expDate,
				RemainingValue: remConverted,
				RemainingLabel: remLabel,
			}
		}

		if st != nil {
			t := st.LastTelemetry
			pub.CPUPercent = math.Round(t.CPUPercent*100) / 100
			pub.MemUsed = t.MemUsed
			pub.MemTotal = t.MemTotal
			pub.SwapUsed = t.SwapUsed
			pub.SwapTotal = t.SwapTotal
			pub.DiskUsed = t.DiskUsed
			pub.DiskTotal = t.DiskTotal
			pub.DiskReadBps = t.DiskReadBps
			pub.DiskWriteBps = t.DiskWriteBps
			pub.DiskReadIOPS = t.DiskReadIOPS
			pub.DiskWriteIOPS = t.DiskWriteIOPS
			pub.DiskUtilPct = t.DiskUtilPct
			pub.Load1 = t.Load1
			pub.Load5 = t.Load5
			pub.Load15 = t.Load15
			pub.NetUpBps = t.NetUpBps
			pub.NetDownBps = t.NetDownBps
			if showTraffic {
				pub.NetOutTotal = t.NetOutTotal
				pub.NetInTotal = t.NetInTotal
			}
			pub.TCPConns = t.TCPConns
			pub.UDPConns = t.UDPConns
			pub.Processes = t.Processes
			if showSpecs {
				pub.CPUCores = t.CPUCores
				if t.OS != "" {
					pub.OS = t.OS
				}
				if t.Arch != "" {
					pub.Arch = t.Arch
				}
				if t.Kernel != "" {
					pub.Kernel = t.Kernel
				}
				if t.CPUModel != "" {
					pub.CPUModel = t.CPUModel
				}
				if t.Virtualization != "" {
					pub.Virtualization = t.Virtualization
				}
				pub.GPUName = t.GPUName
				pub.GPUUtilPct = t.GPUUtilPct
				pub.GPUMemUsed = t.GPUMemUsed
				pub.GPUMemTotal = t.GPUMemTotal
				pub.GPUTempC = t.GPUTempC
			}
			pub.UptimeDays = int(t.UptimeSec / 86400)

			if online {
				snap.TotalUpBps += t.NetUpBps
				snap.TotalDownBps += t.NetDownBps
			}
			if showTraffic {
				snap.TotalOutBytes += t.NetOutTotal
				snap.TotalInBytes += t.NetInTotal
			}
		}

		// Emit carriers STRICTLY from the node's authoritative target list when showCarriers is enabled.
		if showCarriers {
			effectiveTargets := ResolveNodeProbeTargets(n, enabledTargets)
			if len(effectiveTargets) > 0 {
				pub.Carriers = make([]protocol.ProbeCarrierPublic, 0, len(effectiveTargets))
				for _, tgt := range effectiveTargets {
					var hist []float64
					var tsSlice []int64
					if st != nil {
						hist = st.CarrierHistory[tgt.TargetID]
						tsSlice = st.CarrierHistoryTS[tgt.TargetID]
					}
					var latestPtr *float64
					lossCnt := 0
					for _, v := range hist {
						if v < 0 {
							lossCnt++
						}
					}
					if len(hist) > 0 && hist[len(hist)-1] >= 0 {
						v := math.Round(hist[len(hist)-1]*10) / 10
						latestPtr = &v
					}
					lossRate := 0.0
					if len(hist) > 0 {
						lossRate = math.Round(float64(lossCnt)/float64(len(hist))*1000) / 10
					}
					interval := tgt.IntervalSec
					if interval <= 0 {
						interval = 30
					}
					tsCopy := make([]int64, len(hist))
					if len(tsSlice) == len(hist) {
						copy(tsCopy, tsSlice)
					} else if len(hist) > 0 {
						base := now.Unix()
						if st != nil && st.LastUpdated.UTC().Unix() > 0 {
							base = st.LastUpdated.UTC().Unix()
						}
						for i := range hist {
							tsCopy[i] = base - int64(len(hist)-1-i)*int64(interval)
						}
					}
					pub.Carriers = append(pub.Carriers, protocol.ProbeCarrierPublic{
						TargetID:    tgt.TargetID,
						Name:        tgt.Name,
						LatestMs:    latestPtr,
						LossRate:    lossRate,
						HistoryMs:   append([]float64(nil), hist...),
						HistoryTS:   tsCopy,
						IntervalSec: interval,
					})
				}
			}
		}

		snap.Nodes = append(snap.Nodes, pub)
	}
	h.mu.RUnlock()

	if showBilling {
		roundedCNY := math.Round(totalMonthlyCNY*100) / 100
		snap.TotalAssetCNY = &roundedCNY
		mConv := ConvertFromCNY(totalMonthlyCNY, assetCurrency, fxRates)
		yConv := ConvertFromCNY(totalYearlyCNY, assetCurrency, fxRates)
		rConv := ConvertFromCNY(totalRemainingCNY, assetCurrency, fxRates)
		snap.TotalMonthlyAsset = &mConv
		snap.TotalYearlyAsset = &yConv
		snap.TotalRemainingValue = &rConv
	}
	return snap
}

// IsProbeEnabled reports whether the optional public probe & carrier latency module is enabled.
func (h *Hub) IsProbeEnabled(ctx context.Context) bool {
	if h.store == nil {
		return false
	}
	return h.store.IsProbeEnabled(ctx)
}

// PurgeProbeHistory atomically disables the probe module and clears both SQLite history tables
// inside the Agent store fence, then wipes in-memory probe ring buffers and SLA caches.
func (h *Hub) PurgeProbeHistory(ctx context.Context) (store.ProbePurgeCounts, error) {
	h.agentStoreMu.Lock()
	defer h.agentStoreMu.Unlock()
	counts, err := h.store.PurgeProbeHistory(ctx)
	if err == nil {
		h.ClearProbeCaches()
	}
	return counts, err
}

// ClearProbeCaches clears all in-memory carrier latency ring buffers, minute metrics buckets, and 24h SLA caches.
func (h *Hub) ClearProbeCaches() {
	h.mu.Lock()
	for _, st := range h.liveStates {
		st.CarrierHistory = make(map[uint][]float64)
		st.CarrierHistoryTS = make(map[uint][]int64)
	}
	h.metricsBuckets = make(map[uint]*minuteMetricsBucket)
	h.mu.Unlock()

	h.slaCacheMu.Lock()
	h.sla24hCache = nil
	h.slaCacheAt = time.Time{}
	h.slaCacheMu.Unlock()
}

// HandleProbeSnapshot serves GET /api/probe/snapshot for built-in and custom user-uploaded probe skins.
func (h *Hub) HandleProbeSnapshot(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !h.IsProbeAuthorized(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"auth_required": true,
			"site_title":    h.store.GetSetting(r.Context(), store.SettingProbeSiteTitle, "Server Monitor"),
		})
		return
	}
	snap := h.BuildPublicProbeSnapshot(r.Context())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(snap)
}

// HandleProbeWS upgrades WS /ws/probe and pushes strictly sanitized snapshots via a bounded writer goroutine.
func (h *Hub) HandleProbeWS(w http.ResponseWriter, r *http.Request) {
	if !h.IsProbeEnabled(r.Context()) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !h.IsProbeAuthorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	h.mu.RLock()
	viewerCount := len(h.probeViewers)
	h.mu.RUnlock()
	if viewerCount >= maxProbeViewers {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	pv := &probeViewer{
		conn:   c,
		sendCh: make(chan []byte, 1),
		done:   make(chan struct{}),
	}
	h.mu.Lock()
	if len(h.probeViewers) >= maxProbeViewers {
		h.mu.Unlock()
		_ = c.Close(websocket.StatusTryAgainLater, "too many viewers")
		return
	}
	h.probeViewers[pv] = struct{}{}
	h.mu.Unlock()

	ctx, cancel := context.WithCancel(r.Context())
	defer func() {
		cancel()
		close(pv.done)
		h.mu.Lock()
		delete(h.probeViewers, pv)
		h.mu.Unlock()
		_ = c.Close(websocket.StatusNormalClosure, "")
	}()

	// Dedicated single writer goroutine prevents unbounded goroutine growth on slow browsers.
	go func() {
		for {
			select {
			case <-pv.done:
				return
			case payload := <-pv.sendCh:
				wc, wcancel := context.WithTimeout(ctx, 3*time.Second)
				werr := c.Write(wc, websocket.MessageText, payload)
				wcancel()
				if werr != nil {
					cancel()
					_ = c.Close(websocket.StatusGoingAway, "write timeout")
					return
				}
			}
		}
	}()

	// Immediately enqueue initial sanitized snapshot.
	if b, merr := json.Marshal(h.BuildPublicProbeSnapshot(ctx)); merr == nil {
		enqueueLatest(pv.sendCh, b)
	}

	// Drain client reads until disconnect.
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
	}
}

func enqueueLatest(ch chan []byte, payload []byte) {
	select {
	case ch <- payload:
		return
	default:
		// Drop stale unsent snapshot and keep only the freshest one.
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- payload:
		default:
		}
	}
}

// BroadcastProbeRefresh pushes an immediate sanitized probe snapshot to all connected probe viewers.
func (h *Hub) BroadcastProbeRefresh(ctx context.Context) {
	h.broadcastProbeSnapshot(ctx)
}

// scheduleProbeBroadcast coalesces bursts of Agent telemetry frames into at most 1 public probe broadcast per 500ms.
func (h *Hub) scheduleProbeBroadcast() {
	h.mu.RLock()
	hasViewers := len(h.probeViewers) > 0
	h.mu.RUnlock()
	if !hasViewers {
		return
	}

	const minInterval = 500 * time.Millisecond
	now := time.Now()
	h.broadcastMu.Lock()
	elapsed := now.Sub(h.lastBroadcastAt)
	if elapsed >= minInterval {
		h.lastBroadcastAt = now
		h.broadcastMu.Unlock()
		go h.broadcastProbeSnapshot(context.Background())
		return
	}
	if !h.broadcastScheduled {
		h.broadcastScheduled = true
		wait := minInterval - elapsed
		time.AfterFunc(wait, func() {
			h.broadcastMu.Lock()
			h.broadcastScheduled = false
			h.lastBroadcastAt = time.Now()
			h.broadcastMu.Unlock()
			h.broadcastProbeSnapshot(context.Background())
		})
	}
	h.broadcastMu.Unlock()
}

func (h *Hub) broadcastProbeSnapshot(ctx context.Context) {
	h.mu.RLock()
	if len(h.probeViewers) == 0 {
		h.mu.RUnlock()
		return
	}
	viewers := make([]*probeViewer, 0, len(h.probeViewers))
	for v := range h.probeViewers {
		viewers = append(viewers, v)
	}
	h.mu.RUnlock()

	snap := h.BuildPublicProbeSnapshot(ctx)
	payload, err := json.Marshal(snap)
	if err != nil {
		return
	}
	for _, v := range viewers {
		enqueueLatest(v.sendCh, payload)
	}
}
