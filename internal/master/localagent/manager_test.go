package localagent

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/agent/checker"
	"w-ui/internal/master/store"
)

type fakeRunner struct {
	started chan struct{}
	err     error
}

func (f *fakeRunner) Run(ctx context.Context) error {
	if f.started != nil {
		close(f.started)
	}
	if f.err != nil {
		return f.err
	}
	<-ctx.Done()
	return ctx.Err()
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestLocalAgentEnableIdempotentAndStop(t *testing.T) {
	st := openTestStore(t)
	var startCount atomic.Int32
	parentCtx, parentCancel := context.WithCancel(context.Background())
	defer parentCancel()

	mgr := NewManager(Config{
		ParentCtx:  parentCtx,
		Store:      st,
		DataDir:    t.TempDir(),
		LocalWSURL: "ws://127.0.0.1:12889/ws/agent",
		WaitOnline: 50 * time.Millisecond,
		NewRunner: func(cfg RunnerSpec) (Runner, error) {
			if !cfg.Embedded || cfg.NodeID == 0 || cfg.NodeSecret == "" {
				t.Errorf("unexpected runner cfg: %+v", cfg)
			}
			startCount.Add(1)
			return &fakeRunner{started: make(chan struct{})}, nil
		},
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.10"} },
		DetectRegion: func(context.Context) string { return "US" },
		Hostname:     func() (string, error) { return "no-1", nil },
	})

	// 1. Default fresh boot without --standalone does not start.
	if _, started, err := mgr.StartOnBoot(t.Context(), false); err != nil || started || mgr.Running() {
		t.Fatalf("fresh boot without --standalone should stay idle: started=%v running=%v err=%v", started, mgr.Running(), err)
	}

	// 2. One-click Enable provisions standalone node, persists setting, and starts runner.
	node, already, _, err := mgr.Enable(t.Context())
	if err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if already || !node.IsStandalone || node.Name != "no-1" || node.PublicIPv4 != "203.0.113.10" || !mgr.Running() {
		t.Fatalf("unexpected Enable state: node=%+v already=%v running=%v", node, already, mgr.Running())
	}
	if got := st.GetSetting(t.Context(), store.SettingStandaloneEnabled, ""); got != "true" {
		t.Fatalf("expected SettingStandaloneEnabled=true, got %q", got)
	}
	if startCount.Load() != 1 {
		t.Fatalf("expected 1 runner start, got %d", startCount.Load())
	}

	// 3. Re-enabling while active is idempotent and does not spawn a second runner.
	node2, already2, _, err := mgr.Enable(t.Context())
	if err != nil {
		t.Fatalf("second Enable failed: %v", err)
	}
	if !already2 || node2.ID != node.ID || startCount.Load() != 1 {
		t.Fatalf("expected idempotent re-enable: already=%v id=%d starts=%d", already2, node2.ID, startCount.Load())
	}

	// 4. Stop cleanly stops the runner.
	if err := mgr.Stop(t.Context()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if mgr.Running() {
		t.Fatal("expected Running()=false after Stop")
	}

	// 5. Re-enabling after Stop reuses the same standalone node row.
	node3, already3, _, err := mgr.Enable(t.Context())
	if err != nil {
		t.Fatalf("re-Enable after Stop failed: %v", err)
	}
	if already3 || node3.ID != node.ID || startCount.Load() != 2 {
		t.Fatalf("expected reuse of node %d after restart: got id=%d already=%v starts=%d", node.ID, node3.ID, already3, startCount.Load())
	}
	if err := mgr.Stop(t.Context()); err != nil {
		t.Fatalf("final Stop failed: %v", err)
	}
}

func TestLocalAgentBootPersistenceAndCLIInteraction(t *testing.T) {
	makeMgr := func(st *store.Store) *Manager {
		return NewManager(Config{
			ParentCtx:  t.Context(),
			Store:      st,
			DataDir:    t.TempDir(),
			LocalWSURL: "ws://127.0.0.1:12889/ws/agent",
			WaitOnline: 20 * time.Millisecond,
			NewRunner: func(RunnerSpec) (Runner, error) {
				return &fakeRunner{}, nil
			},
			DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.20"} },
			DetectRegion: func(context.Context) string { return "JP" },
			Hostname:     func() (string, error) { return "host-boot", nil },
		})
	}

	t.Run("fresh-cli-standalone-starts", func(t *testing.T) {
		st := openTestStore(t)
		mgr := makeMgr(st)
		defer func() { _ = mgr.Stop(context.Background()) }()
		node, started, err := mgr.StartOnBoot(t.Context(), true)
		if err != nil || !started || node == nil || !mgr.Running() {
			t.Fatalf("expected --standalone boot start: started=%v node=%v err=%v", started, node, err)
		}
	})

	t.Run("persisted-true-starts-without-cli-flag", func(t *testing.T) {
		st := openTestStore(t)
		if err := st.SetSetting(t.Context(), store.SettingStandaloneEnabled, "true"); err != nil {
			t.Fatal(err)
		}
		mgr := makeMgr(st)
		defer func() { _ = mgr.Stop(context.Background()) }()
		node, started, err := mgr.StartOnBoot(t.Context(), false)
		if err != nil || !started || node == nil || !mgr.Running() {
			t.Fatalf("expected persisted true to boot local agent without CLI flag: started=%v err=%v", started, err)
		}
	})

	t.Run("persisted-false-overrides-cli-flag", func(t *testing.T) {
		st := openTestStore(t)
		if err := st.SetSetting(t.Context(), store.SettingStandaloneEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		mgr := makeMgr(st)
		node, started, err := mgr.StartOnBoot(t.Context(), true)
		if err != nil || started || node != nil || mgr.Running() {
			t.Fatalf("expected persisted false to keep local agent disabled: started=%v err=%v", started, err)
		}
	})
}

func TestLocalAgentHostnameCollisionAndFatalStart(t *testing.T) {
	st := openTestStore(t)
	// Pre-create a remote node using the exact local hostname.
	if err := st.DB().Create(&store.Node{Name: "no-1", RegionCode: "US"}).Error; err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Config{
		ParentCtx:    t.Context(),
		Store:        st,
		DataDir:      t.TempDir(),
		LocalWSURL:   "ws://127.0.0.1:12889/ws/agent",
		WaitOnline:   20 * time.Millisecond,
		NewRunner:    func(RunnerSpec) (Runner, error) { return &fakeRunner{}, nil },
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.30"} },
		DetectRegion: func(context.Context) string { return "SG" },
		Hostname:     func() (string, error) { return "no-1", nil },
	})
	defer func() { _ = mgr.Stop(context.Background()) }()

	node, _, _, err := mgr.Enable(t.Context())
	if err != nil {
		t.Fatalf("Enable with hostname collision failed: %v", err)
	}
	if node.Name != "no-1-local" || !node.IsStandalone {
		t.Fatalf("expected fallback unique name no-1-local, got %q (standalone=%v)", node.Name, node.IsStandalone)
	}

	// Fatal immediate runner error should be surfaced cleanly.
	boom := errors.New("corrupt state dir")
	st2 := openTestStore(t)
	mgrFail := NewManager(Config{
		ParentCtx:    t.Context(),
		Store:        st2,
		DataDir:      t.TempDir(),
		LocalWSURL:   "ws://127.0.0.1:12889/ws/agent",
		WaitOnline:   100 * time.Millisecond,
		NewRunner:    func(RunnerSpec) (Runner, error) { return nil, boom },
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{} },
		DetectRegion: func(context.Context) string { return "AUTO" },
		Hostname:     func() (string, error) { return "err-host", nil },
	})
	if _, _, _, err := mgrFail.Enable(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
	if mgrFail.Running() {
		t.Fatal("failed Enable must not leave Running()=true")
	}
}

type blockingRunner struct {
	release chan struct{}
	closed  atomic.Bool
}

func (b *blockingRunner) Run(ctx context.Context) error {
	<-ctx.Done()
	<-b.release
	return ctx.Err()
}

func (b *blockingRunner) Close() error {
	b.closed.Store(true)
	return nil
}

func TestLocalAgentAuditL01_L02_StopTimeoutNodeIDAndCleanup(t *testing.T) {
	st := openTestStore(t)
	release := make(chan struct{})
	var starts atomic.Int32

	mgr := NewManager(Config{
		ParentCtx:  t.Context(),
		Store:      st,
		DataDir:    t.TempDir(),
		LocalWSURL: "ws://127.0.0.1:12889/ws/agent",
		WaitOnline: 20 * time.Millisecond,
		NewRunner: func(RunnerSpec) (Runner, error) {
			starts.Add(1)
			return &blockingRunner{release: release}, nil
		},
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.40"} },
		DetectRegion: func(context.Context) string { return "US" },
		Hostname:     func() (string, error) { return "guard-host", nil },
	})

	node, _, _, err := mgr.Enable(t.Context())
	if err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	// L01: StopIfNodeID with wrong nodeID must NOT stop the active runner!
	if err := mgr.StopIfNodeID(t.Context(), node.ID+999); err != nil {
		t.Fatalf("StopIfNodeID mismatched err: %v", err)
	}
	if !mgr.Running() {
		t.Fatal("StopIfNodeID with mismatched nodeID stopped active runner")
	}

	// L02: Stop timing out while runner is still exiting must NOT allow a second overlapping Enable!
	shortCtx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := mgr.StopIfNodeID(shortCtx, node.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded on blocked Stop, got %v", err)
	}
	enableCtx, enableCancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer enableCancel()
	if _, _, _, err := mgr.Enable(enableCtx); err == nil {
		t.Fatal("Enable must refuse overlapping start while previous runner is still stopping")
	}
	if starts.Load() != 1 {
		t.Fatalf("expected only 1 runner started during blocked stop, got %d", starts.Load())
	}

	// Once the old runner exits, Enable succeeds cleanly.
	close(release)
	if err := mgr.Stop(t.Context()); err != nil {
		t.Fatalf("Stop after release failed: %v", err)
	}
	if mgr.Running() {
		t.Fatal("expected Running()=false after release")
	}

	// L02: If SetSetting fails after NewRunner, Close() MUST be called to avoid leaking goroutines.
	st2 := openTestStore(t)
	if err := st2.DB().Exec(`CREATE TRIGGER deny_standalone_setting BEFORE INSERT ON system_settings WHEN NEW.key='standalone_enabled' BEGIN SELECT RAISE(ABORT,'boom'); END`).Error; err != nil {
		t.Fatal(err)
	}
	var built *blockingRunner
	mgrLeak := NewManager(Config{
		ParentCtx:  t.Context(),
		Store:      st2,
		DataDir:    t.TempDir(),
		LocalWSURL: "ws://127.0.0.1:12889/ws/agent",
		WaitOnline: 20 * time.Millisecond,
		NewRunner: func(RunnerSpec) (Runner, error) {
			built = &blockingRunner{release: make(chan struct{})}
			return built, nil
		},
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.41"} },
		DetectRegion: func(context.Context) string { return "US" },
		Hostname:     func() (string, error) { return "leak-host", nil },
	})
	if _, _, _, err := mgrLeak.Enable(t.Context()); err == nil {
		t.Fatal("expected Enable to fail when SetSetting aborts")
	}
	if built == nil || !built.closed.Load() {
		t.Fatal("expected Close() to be called on discarded Runner when SetSetting fails")
	}
}

// TestLocalAgentAuditB09_ConcurrentDeleteDuringEnableCannotFlipSettingBackToTrue deterministically
// reproduces the B09 interleaving: Enable creates/reads standalone node -> concurrent Delete commits
// row removal + standalone_enabled="false" BEFORE Enable persists "true" -> Enable MUST see missing
// row inside UpdateWithDynamicSettings, close the discarded runner, and leave standalone_enabled="false".
func TestLocalAgentAuditB09_ConcurrentDeleteDuringEnableCannotFlipSettingBackToTrue(t *testing.T) {
	st := openTestStore(t)
	var built *blockingRunner

	mgr := NewManager(Config{
		ParentCtx:  t.Context(),
		Store:      st,
		DataDir:    t.TempDir(),
		LocalWSURL: "ws://127.0.0.1:12889/ws/agent",
		WaitOnline: 20 * time.Millisecond,
		NewRunner: func(spec RunnerSpec) (Runner, error) {
			// Simulate concurrent DELETE /api/nodes/{id} committing right after ensureStandaloneNode
			// and BEFORE Enable persists SettingStandaloneEnabled="true"!
			err := st.UpdateWithDynamicSettings(t.Context(), func(tx *gorm.DB) (map[string]string, error) {
				if derr := tx.Delete(&store.Node{}, spec.NodeID).Error; derr != nil {
					return nil, derr
				}
				return map[string]string{store.SettingStandaloneEnabled: "false"}, nil
			})
			if err != nil {
				return nil, err
			}
			built = &blockingRunner{release: make(chan struct{})}
			return built, nil
		},
		DetectIPs:    func(context.Context) checker.PublicIPInfo { return checker.PublicIPInfo{IPv4: "203.0.113.55"} },
		DetectRegion: func(context.Context) string { return "US" },
		Hostname:     func() (string, error) { return "race-host", nil },
	})

	if _, _, _, err := mgr.Enable(t.Context()); !errors.Is(err, errStandaloneNodeDeleted) {
		t.Fatalf("B09: expected errStandaloneNodeDeleted when node deleted concurrently, got %v", err)
	}
	if mgr.Running() {
		t.Fatal("B09: Enable left manager Running()=true after concurrent delete")
	}
	if built == nil || !built.closed.Load() {
		t.Fatal("B09: Enable did not Close() discarded runner after concurrent delete")
	}
	if got := st.GetSetting(t.Context(), store.SettingStandaloneEnabled, ""); got != "false" {
		t.Fatalf("B09: standalone_enabled was overwritten to %q after delete (want \"false\")", got)
	}
}
