package localagent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
	"w-ui/pkg/version"
)

type runnerState int

const (
	stateStopped runnerState = iota
	stateRunning
	stateStopping
)

// Runner abstracts the embedded Agent lifecycle for production and offline tests.
type Runner interface {
	Run(ctx context.Context) error
}

// RunnerSpec carries the minimal parameters required to construct an embedded standalone Agent runner.
type RunnerSpec struct {
	DataDir      string
	MasterWSURL  string
	NodeID       uint
	NodeSecret   string
	AgentVersion string
	TelemetrySec int
	BillingSec   int
	Embedded     bool
}

// Config configures the Master-owned embedded local Agent manager.
type Config struct {
	ParentCtx    context.Context
	Store        *store.Store
	Hub          *hub.Hub
	DataDir      string
	LocalWSURL   string
	TelemetrySec int
	BillingSec   int
	WaitOnline   time.Duration

	NewRunner    func(RunnerSpec) (Runner, error)
	DetectIPs    func(context.Context) checker.PublicIPInfo
	DetectRegion func(context.Context) string
	Hostname     func() (string, error)
}

// Manager owns the in-process embedded standalone Agent lifecycle so Master can
// boot with --standalone OR hot-enable/stop the local node directly from the UI.
type Manager struct {
	cfg Config

	opMu    sync.Mutex // Serializes Enable / Stop transitions against local-agent state.
	stateMu sync.Mutex // Protects live runner state for non-blocking queries.
	state   runnerState
	nodeID  uint
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewManager creates a Manager bound to Master's root lifecycle context.
func NewManager(cfg Config) *Manager {
	if cfg.ParentCtx == nil {
		cfg.ParentCtx = context.Background()
	}
	if cfg.WaitOnline <= 0 {
		cfg.WaitOnline = 3 * time.Second
	}
	return &Manager{cfg: cfg}
}

// Running reports whether the in-process standalone agent is currently active.
func (m *Manager) Running() bool {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.state == stateRunning
}

// StartOnBoot starts the embedded local agent according to persisted setting and --standalone flag.
// Explicit persisted "false" (set when the user deletes the standalone node) overrides CLI --standalone,
// while persisted "true" (set via one-click UI enable) auto-starts even without CLI --standalone.
func (m *Manager) StartOnBoot(ctx context.Context, cliStandalone bool) (*store.Node, bool, error) {
	raw := strings.ToLower(strings.TrimSpace(m.cfg.Store.GetSetting(ctx, store.SettingStandaloneEnabled, "")))
	shouldStart := raw == "true" || (raw == "" && cliStandalone)
	source := "启动参数"
	if raw != "" {
		source = "面板已保存设置"
	}
	log.Printf("[standalone-agent] 本机节点启动选择 enabled=%t source=%s", shouldStart, source)
	if !shouldStart {
		return nil, false, nil
	}
	node, _, _, err := m.enable(ctx, false)
	if err != nil {
		return nil, false, err
	}
	return node, true, nil
}

// Enable provisions (or reuses) the local standalone node, persists standalone_enabled=true,
// starts the embedded agent runner if not already running, and waits briefly for online handshake.
func (m *Manager) Enable(ctx context.Context) (*store.Node, bool, bool, error) {
	return m.enable(ctx, true)
}

var errStandaloneNodeDeleted = errors.New("本机内置节点刚刚已被删除，已中止启用")

// persistStandaloneEnabledIfNodeExists verifies inside the SAME serialized dynamic-settings
// write transaction that nodeID still exists as a standalone node before writing "true" (B09).
// This eliminates the Enable-vs-Delete race where Enable could overwrite standalone_enabled="false"
// back to "true" after Delete had already committed row removal.
func (m *Manager) persistStandaloneEnabledIfNodeExists(ctx context.Context, nodeID uint) error {
	return m.cfg.Store.UpdateWithDynamicSettings(ctx, func(tx *gorm.DB) (map[string]string, error) {
		var check store.Node
		if err := tx.Select("id", "is_standalone").First(&check, nodeID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, errStandaloneNodeDeleted
			}
			return nil, err
		}
		if !check.IsStandalone {
			return nil, errStandaloneNodeDeleted
		}
		return map[string]string{store.SettingStandaloneEnabled: "true"}, nil
	})
}

func (m *Manager) enable(ctx context.Context, waitOnline bool) (*store.Node, bool, bool, error) {
	if m.cfg.Store == nil {
		return nil, false, false, errors.New("store 未初始化")
	}
	if err := m.cfg.ParentCtx.Err(); err != nil {
		return nil, false, false, errors.New("主控正在停止，无法启用本机节点")
	}

	m.opMu.Lock()
	m.stateMu.Lock()
	curState := m.state
	activeID := m.nodeID
	activeDone := m.done
	m.stateMu.Unlock()

	// L02: Never spawn an overlapping runner if a previous stop timed out and the old runner hasn't exited yet.
	if curState == stateStopping && activeDone != nil {
		select {
		case <-activeDone:
			// Old runner exited cleanly; proceed to fresh startup.
		case <-ctx.Done():
			m.opMu.Unlock()
			return nil, false, false, fmt.Errorf("上一本机内置节点仍在停止中，请稍候重试: %w", ctx.Err())
		}
	}

	if curState == stateRunning && activeID != 0 {
		var existing store.Node
		err := m.cfg.Store.DB().WithContext(ctx).First(&existing, activeID).Error
		if err == nil && existing.IsStandalone {
			if err := m.persistStandaloneEnabledIfNodeExists(ctx, existing.ID); err != nil {
				m.opMu.Unlock()
				if errors.Is(err, errStandaloneNodeDeleted) {
					return nil, false, false, err
				}
				return nil, false, false, fmt.Errorf("保存本机节点启用状态失败: %w", err)
			}
			m.opMu.Unlock()
			online := m.isNodeOnline(existing.ID)
			if !online && waitOnline {
				online = m.waitUntilOnline(ctx, existing.ID, activeDone, nil)
			}
			return &existing, true, online, nil
		}
		// L02: Only stop & recreate if the standalone record is actually gone (NOT on transient DB error!).
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			m.opMu.Unlock()
			return nil, false, false, fmt.Errorf("查询本机节点状态失败: %w", err)
		}
		if stopErr := m.stopLocked(ctx, activeID); stopErr != nil {
			m.opMu.Unlock()
			return nil, false, false, fmt.Errorf("停止旧本机内置节点超时: %w", stopErr)
		}
	}

	localNode, err := m.ensureStandaloneNode(ctx)
	if err != nil {
		m.opMu.Unlock()
		return nil, false, false, err
	}

	runnerCfg := RunnerSpec{
		DataDir:      filepath.Join(m.cfg.DataDir, "local-agent"),
		MasterWSURL:  m.cfg.LocalWSURL,
		NodeID:       localNode.ID,
		NodeSecret:   localNode.Secret,
		AgentVersion: version.Version + "-standalone",
		TelemetrySec: m.cfg.TelemetrySec,
		BillingSec:   m.cfg.BillingSec,
		Embedded:     true,
	}
	runner, err := m.buildRunner(runnerCfg)
	if err != nil {
		m.opMu.Unlock()
		return nil, false, false, fmt.Errorf("初始化本机内置节点失败: %w", err)
	}

	if err := m.persistStandaloneEnabledIfNodeExists(ctx, localNode.ID); err != nil {
		// L02/B09: Release resources created inside NewRunner (e.g. brutal controller loop) before returning!
		if closer, ok := runner.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
		m.opMu.Unlock()
		if errors.Is(err, errStandaloneNodeDeleted) {
			return nil, false, false, err
		}
		return nil, false, false, fmt.Errorf("保存本机节点启用状态失败: %w", err)
	}

	runCtx, cancel := context.WithCancel(m.cfg.ParentCtx)
	done := make(chan struct{})
	errCh := make(chan error, 1)

	m.stateMu.Lock()
	m.state = stateRunning
	m.nodeID = localNode.ID
	m.cancel = cancel
	m.done = done
	m.stateMu.Unlock()

	go func() {
		runErr := runner.Run(runCtx)
		if runErr != nil && runCtx.Err() == nil {
			log.Printf("[standalone-agent] stopped: %v", runErr)
			errCh <- runErr
		}
		m.stateMu.Lock()
		if m.done == done {
			m.state = stateStopped
			m.nodeID = 0
			m.cancel = nil
			m.done = nil
		}
		m.stateMu.Unlock()
		close(done)
	}()
	log.Printf("[master] Standalone local Agent enabled (node_id=%d, ws=%s)", localNode.ID, m.cfg.LocalWSURL)
	m.opMu.Unlock()

	if m.cfg.Hub != nil {
		go m.cfg.Hub.BroadcastProbeRefresh(context.Background())
	}

	online := m.isNodeOnline(localNode.ID)
	if waitOnline && !online {
		if fatalErr := m.waitForOnlineOrError(ctx, localNode.ID, done, errCh); fatalErr != nil {
			return nil, false, false, fatalErr
		}
		online = m.isNodeOnline(localNode.ID)
	}
	return localNode, false, online, nil
}

// Stop cancels the active embedded standalone runner and waits for clean shutdown.
func (m *Manager) Stop(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopLocked(ctx, 0)
}

// StopIfNodeID stops the active embedded standalone runner ONLY if it owns the exact nodeID (L01).
// Prevents a stale node-delete handler from stopping a freshly re-enabled standalone instance.
func (m *Manager) StopIfNodeID(ctx context.Context, nodeID uint) error {
	if nodeID == 0 {
		return nil
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopLocked(ctx, nodeID)
}

func (m *Manager) stopLocked(ctx context.Context, onlyNodeID uint) error {
	m.stateMu.Lock()
	if m.state == stateStopped || m.done == nil {
		m.stateMu.Unlock()
		return nil
	}
	if onlyNodeID != 0 && m.nodeID != onlyNodeID {
		m.stateMu.Unlock()
		return nil
	}
	// L02: Mark stopping while preserving done & ownership until runner goroutine actually exits!
	m.state = stateStopping
	cancel := m.cancel
	done := m.done
	m.stateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) buildRunner(cfg RunnerSpec) (Runner, error) {
	if m.cfg.NewRunner == nil {
		return nil, errors.New("未配置本机内置节点运行器")
	}
	return m.cfg.NewRunner(cfg)
}

func (m *Manager) isNodeOnline(nodeID uint) bool {
	if m.cfg.Hub == nil || nodeID == 0 {
		return false
	}
	snap := m.cfg.Hub.LiveNodeSnapshot(false)
	lv := snap[nodeID]
	return lv != nil && lv.Online
}

func (m *Manager) waitUntilOnline(ctx context.Context, nodeID uint, done <-chan struct{}, errCh <-chan error) bool {
	_ = m.waitForOnlineOrError(ctx, nodeID, done, errCh)
	return m.isNodeOnline(nodeID)
}

func (m *Manager) waitForOnlineOrError(ctx context.Context, nodeID uint, done <-chan struct{}, errCh <-chan error) error {
	if m.cfg.Hub == nil {
		// No Hub wired (e.g. isolated unit test): still detect immediate fatal startup errors.
		select {
		case err := <-errCh:
			return err
		case <-done:
			select {
			case err := <-errCh:
				return err
			default:
				return nil
			}
		default:
			return nil
		}
	}
	deadline := time.NewTimer(m.cfg.WaitOnline)
	defer deadline.Stop()
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	for {
		if m.isNodeOnline(nodeID) {
			return nil
		}
		select {
		case <-done:
			if errCh != nil {
				select {
				case err := <-errCh:
					return err
				default:
				}
			}
			return nil
		case <-deadline.C:
			return nil
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (m *Manager) detectPublicIPs(ctx context.Context) checker.PublicIPInfo {
	if m.cfg.DetectIPs != nil {
		return m.cfg.DetectIPs(ctx)
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return checker.DetectPublicIPs(c)
}

func (m *Manager) detectCountryCode(ctx context.Context) string {
	if m.cfg.DetectRegion != nil {
		return m.cfg.DetectRegion(ctx)
	}
	c, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	return checker.DetectCountryCode(c)
}

func (m *Manager) hostname() string {
	var host string
	if m.cfg.Hostname != nil {
		host, _ = m.cfg.Hostname()
	} else {
		host, _ = os.Hostname()
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "Local-VPS"
	}
	return host
}

func (m *Manager) pickUniqueName(ctx context.Context, base string) (string, error) {
	db := m.cfg.Store.DB().WithContext(ctx)
	candidates := []string{base}
	if base != "Local-VPS" {
		candidates = append(candidates, base+"-local", "Local-VPS")
	}
	for i := 2; i <= 50; i++ {
		candidates = append(candidates, fmt.Sprintf("Local-VPS-%d", i))
	}
	for _, cand := range candidates {
		var cnt int64
		if err := db.Model(&store.Node{}).Where("name = ?", cand).Count(&cnt).Error; err != nil {
			return "", err
		}
		if cnt == 0 {
			return cand, nil
		}
	}
	tok, err := protocol.GenerateSecureToken(4)
	if err != nil {
		return "", err
	}
	return "Local-VPS-" + tok, nil
}

func (m *Manager) ensureStandaloneNode(ctx context.Context) (*store.Node, error) {
	st := m.cfg.Store
	pubIPs := m.detectPublicIPs(ctx)
	var node store.Node
	err := st.DB().WithContext(ctx).First(&node, "is_standalone = ?", true).Error
	if err == nil {
		patch := map[string]any{}
		if node.Secret == "" {
			sec, genErr := protocol.GenerateSecureToken(24)
			if genErr != nil {
				return nil, genErr
			}
			node.Secret = sec
			node.SecretHash = protocol.HashToken(sec)
			patch["secret"] = node.Secret
			patch["secret_hash"] = node.SecretHash
		}
		if pubIPs.IPv4 != "" && (node.PublicIPv4 == "" || node.PublicIPv4 == "127.0.0.1") {
			node.PublicIPv4 = pubIPs.IPv4
			node.HasIPv4 = true
			patch["public_ipv4"] = pubIPs.IPv4
			patch["has_ipv4"] = true
		}
		if pubIPs.IPv6 != "" && (node.PublicIPv6 == "" || node.PublicIPv6 == "::1") {
			node.PublicIPv6 = pubIPs.IPv6
			node.HasIPv6 = true
			patch["public_ipv6"] = pubIPs.IPv6
			patch["has_ipv6"] = true
		}
		if len(patch) > 0 {
			if updErr := st.DB().WithContext(ctx).Model(&node).Updates(patch).Error; updErr != nil {
				return nil, updErr
			}
		}
		return &node, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("查询本机节点记录失败: %w", err)
	}

	name, err := m.pickUniqueName(ctx, m.hostname())
	if err != nil {
		return nil, err
	}
	sec, err := protocol.GenerateSecureToken(24)
	if err != nil {
		return nil, err
	}
	ipv4 := pubIPs.IPv4
	if ipv4 == "" && pubIPs.IPv6 == "" {
		ipv4 = "127.0.0.1"
	}
	region := strings.ToUpper(strings.TrimSpace(m.detectCountryCode(ctx)))
	if region == "" {
		region = "AUTO"
	}
	node = store.Node{
		Name:              name,
		GroupName:         "Default",
		RegionCode:        region,
		Secret:            sec,
		SecretHash:        protocol.HashToken(sec),
		PublicIPv4:        ipv4,
		PublicIPv6:        pubIPs.IPv6,
		HasIPv4:           ipv4 != "",
		HasIPv6:           pubIPs.IPv6 != "",
		TrafficMultiplier: 1.0,
		QuotaResetDay:     1,
		BillingCurrency:   "USD",
		BillingCycle:      "monthly",
		PublicVisible:     true,
		IsStandalone:      true,
	}
	if err := st.DB().WithContext(ctx).Create(&node).Error; err != nil {
		return nil, err
	}
	return &node, nil
}
