package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWALReadPoolAuditAndLiveRestore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wui.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open file store: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	if st.ReadDB() == st.DB() {
		t.Fatalf("expected dedicated ReadDB pool for file-backed SQLite")
	}

	// Seed node + audit log
	n1 := Node{Name: "orig-node", PublicVisible: true}
	if err := st.DB().Create(&n1).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	st.RecordAudit(ctx, "admin", "admin", "node.create", "orig-node", "initial", "127.0.0.1", "ok")
	rows, total, err := st.QueryAuditLogs(ctx, AuditQueryOptions{Query: "orig-node"})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("unexpected audit query: rows=%d total=%d err=%v", len(rows), total, err)
	}

	// --- 快照包含密钥，恢复后不能让已经撤销的访问权限复活。 ---
	key := APIKey{Name: "snapshot", Scopes: []string{"plans.read"}}
	if err := st.DB().Create(&key).Error; err != nil {
		t.Fatal(err)
	}

	snapPath := filepath.Join(dir, "snapshot.db")
	if err := st.BackupTo(ctx, snapPath); err != nil {
		t.Fatalf("backup: %v", err)
	}

	if err := st.DB().Delete(&key).Error; err != nil {
		t.Fatal(err)
	}

	// Mutate DB after backup (add a second node)
	n2 := Node{Name: "post-backup-node", PublicVisible: true}
	if err := st.DB().Create(&n2).Error; err != nil {
		t.Fatalf("create node 2: %v", err)
	}

	// Reject bogus non-SQLite file
	badPath := filepath.Join(dir, "bad.db")
	_ = os.WriteFile(badPath, []byte("not a sqlite database"), 0o600)
	if _, err := st.RestoreFromFile(ctx, badPath, filepath.Join(dir, "backups")); err == nil {
		t.Fatalf("expected invalid sqlite file to be rejected")
	}

	// Restore snapshot live in-process -> post-backup-node should disappear & pre-restore snapshot must exist!
	preBackup, err := st.RestoreFromFile(ctx, snapPath, filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatalf("RestoreFromFile failed: %v", err)
	}
	if _, statErr := os.Stat(preBackup); statErr != nil {
		t.Fatalf("expected pre-restore backup snapshot at %s: %v", preBackup, statErr)
	}

	var keys int64
	if err := st.ReadDB().Model(&APIKey{}).Count(&keys).Error; err != nil || keys != 0 {
		t.Fatalf("恢复后应重新签发密钥，实际 %d 条，错误 %v", keys, err)
	}

	var nodes []Node
	if err := st.ReadDB().Find(&nodes).Error; err != nil {
		t.Fatalf("query restored nodes: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != "orig-node" {
		t.Fatalf("expected only orig-node after restore, got %+v", nodes)
	}

	// Audit pruning works cleanly
	if _, err := st.PruneOldAuditLogs(ctx, 24*time.Hour, 100); err != nil {
		t.Fatalf("prune audit logs: %v", err)
	}
}

func TestRestoreFailurePreservesActiveDBAndConcurrentRestores(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "active.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open active store: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	if err := st.DB().Create(&Node{Name: "live-node", PublicVisible: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, SettingProbeSiteTitle, "LiveTitle"); err != nil {
		t.Fatal(err)
	}

	// 1. Build a candidate backup that passes ValidateBackupFile (valid SQLite + core tables)
	//    but fails schema migration (a VIEW named agent_report_boot_states blocks INSERT).
	badCandPath := filepath.Join(dir, "bad_migration.db")
	badSt, err := Open(badCandPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := badSt.DB().Exec("DROP TABLE agent_report_boot_states").Error; err != nil {
		t.Fatal(err)
	}
	if err := badSt.DB().Exec("CREATE VIEW agent_report_boot_states AS SELECT 1 AS node_id").Error; err != nil {
		t.Fatal(err)
	}
	if err := badSt.DB().Create(&Node{Name: "bad-cand-node", PublicVisible: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := badSt.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := st.RestoreFromFile(ctx, badCandPath, filepath.Join(dir, "backups")); err == nil {
		t.Fatal("expected RestoreFromFile to fail when candidate migration fails")
	}

	// Active DB and settings cache must still be intact and queryable!
	var nodes []Node
	if err := st.ReadDB().Find(&nodes).Error; err != nil {
		t.Fatalf("active ReadDB broken after failed restore: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != "live-node" {
		t.Fatalf("expected live-node preserved after failed restore, got %+v", nodes)
	}
	if got := st.GetSetting(ctx, SettingProbeSiteTitle, ""); got != "LiveTitle" {
		t.Fatalf("expected LiveTitle preserved in settings cache, got %q", got)
	}

	// 2. Build a legacy backup (has legacy agent_report_states, missing agent_report_boot_states).
	legacyPath := filepath.Join(dir, "legacy.db")
	legSt, err := Open(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	legNode := Node{Name: "legacy-node", PublicVisible: true}
	if err := legSt.DB().Create(&legNode).Error; err != nil {
		t.Fatal(err)
	}
	if err := legSt.DB().Create(&AgentReportState{
		NodeID:      legNode.ID,
		XrayBootID:  "legacy-boot-1",
		LastSeq:     7,
		LastBatchID: "legacy-batch-7",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := legSt.DB().Exec("DROP TABLE agent_report_boot_states").Error; err != nil {
		t.Fatal(err)
	}
	if err := legSt.SetSetting(ctx, SettingProbeSiteTitle, "LegacyRestored"); err != nil {
		t.Fatal(err)
	}
	if err := legSt.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Fire two concurrent restores within the same second; both must succeed with distinct snapshots.
	backupDir := filepath.Join(dir, "backups")
	type res struct {
		backup string
		err    error
	}
	ch := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			p, e := st.RestoreFromFile(ctx, legacyPath, backupDir)
			ch <- res{backup: p, err: e}
		}()
	}
	r1, r2 := <-ch, <-ch
	if r1.err != nil || r2.err != nil {
		t.Fatalf("concurrent restores failed: r1=%v r2=%v", r1.err, r2.err)
	}
	if r1.backup == "" || r2.backup == "" || r1.backup == r2.backup {
		t.Fatalf("expected two distinct pre-restore snapshots, got %q and %q", r1.backup, r2.backup)
	}
	if got := st.GetSetting(ctx, SettingProbeSiteTitle, ""); got != "LegacyRestored" {
		t.Fatalf("expected refreshed setting LegacyRestored, got %q", got)
	}

	// Verify migrated AgentReportBootState is readable via ReadDB immediately after restore.
	var boot AgentReportBootState
	if err := st.ReadDB().Where("node_id = ? AND xray_boot_id = ?", legNode.ID, "legacy-boot-1").Take(&boot).Error; err != nil {
		t.Fatalf("expected migrated AgentReportBootState in restored DB: %v", err)
	}
	if boot.LastSeq != 7 || boot.LastBatchID != "legacy-batch-7" {
		t.Fatalf("unexpected migrated watermark: %+v", boot)
	}
}
