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

	// Backup snapshot with orig-node
	snapPath := filepath.Join(dir, "snapshot.db")
	if err := st.BackupTo(ctx, snapPath); err != nil {
		t.Fatalf("backup: %v", err)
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
