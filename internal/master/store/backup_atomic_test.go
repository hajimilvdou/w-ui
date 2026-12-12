package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"gorm.io/gorm"
)

func snapshotWithNewerLiveData(t *testing.T) (*Store, string) {
	t.Helper()
	st := openTestStore(t)
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := st.SetSetting(t.Context(), SettingProbeSiteTitle, "snapshot"); err != nil {
		t.Fatal(err)
	}
	if err := st.BackupTo(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(t.Context(), SettingProbeSiteTitle, "live"); err != nil {
		t.Fatal(err)
	}
	return st, path
}

func checkRestoreTitle(t *testing.T, st *Store, want string) {
	t.Helper()
	if got := st.GetSetting(t.Context(), SettingProbeSiteTitle, ""); got != want {
		t.Fatalf("缓存标题=%q，预期 %q", got, want)
	}
	var row SystemSetting
	if err := st.ReadDB().First(&row, "key = ?", SettingProbeSiteTitle).Error; err != nil || row.Value != want {
		t.Fatalf("数据库标题=%q，预期 %q，错误=%v", row.Value, want, err)
	}
}

func TestBackupFailurePreservesPreviousSnapshot(t *testing.T) {
	st, path := snapshotWithNewerLiveData(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// --- 在 SQLite 开始导出时模拟失败，旧快照应保持原样 ---
	failure := errors.New("模拟热备份写入失败")
	fail := true
	if err := st.DB().Callback().Raw().Before("gorm:raw").Register("test:fail_export", func(tx *gorm.DB) {
		if fail {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	err = st.BackupTo(t.Context(), path)
	fail = false
	if !errors.Is(err, failure) {
		t.Fatalf("未返回导出错误: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("导出失败后原备份丢失或改变: %v", err)
	}
	if err := st.BackupTo(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("备份目录有残留: %v, %v", entries, err)
	}
	if _, err := st.RestoreFromFile(t.Context(), path, ""); err != nil {
		t.Fatal(err)
	}
	checkRestoreTitle(t, st, "live")
}

func TestBackupRejectsActiveFiles(t *testing.T) {
	st := openTestStore(t)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := st.DBPath() + suffix
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		if err := st.BackupTo(t.Context(), path); err == nil {
			t.Fatalf("不应覆盖活动库文件 %s", filepath.Base(path))
		}
	}
}

func TestRestoreInterruptedUpload(t *testing.T) {
	st := openTestStore(t)
	original := st.DB()
	failure := errors.New("模拟上传中断")
	src := io.MultiReader(bytes.NewReader([]byte("partial")), iotest.ErrReader(failure))
	_, err := st.RestoreFromReaderWithCutover(t.Context(), src, "", func() func() {
		t.Fatal("上传失败时不应暂停业务")
		return nil
	})
	if !errors.Is(err, failure) || st.DB() != original {
		t.Fatalf("未正确处理上传中断: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(st.DBPath()), ".wui-restore-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("暂存目录没有清理: %v, %v", matches, err)
	}
}

func TestRestoreCancelledAtCutover(t *testing.T) {
	st, path := snapshotWithNewerLiveData(t)
	original := st.DB()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resumed := false
	backup, err := st.RestoreFromFileWithCutover(ctx, path, "", func() func() {
		cancel()
		return func() { resumed = true }
	})
	if !errors.Is(err, context.Canceled) || !resumed || backup != "" || st.DB() != original {
		t.Fatalf("取消时不应切换活动库: 恢复回调=%v，已切换=%v，错误=%v", resumed, st.DB() != original, err)
	}
	checkRestoreTitle(t, st, "live")
}

func TestRestoreCancelledWhileClosingReopensLiveDB(t *testing.T) {
	st, path := snapshotWithNewerLiveData(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// --- 活动库关闭前执行 WAL 检查点，此时已经进入切换临界区 ---
	if err := st.DB().Callback().Raw().Before("gorm:raw").Register("test:cancel_checkpoint", func(*gorm.DB) {
		cancel()
	}); err != nil {
		t.Fatal(err)
	}
	backup, err := st.RestoreFromFile(ctx, path, "")
	if !errors.Is(err, context.Canceled) || backup == "" || st.DB() == nil {
		t.Fatalf("关闭期间取消后未重开原库: %v", err)
	}
	checkRestoreTitle(t, st, "live")
}

func TestRestoreReopenFailureRollsBack(t *testing.T) {
	st, path := snapshotWithNewerLiveData(t)
	// --- 仅破坏测试库暂存副本，模拟切换后 SQLite 无法打开候选库 ---
	backup, err := st.RestoreFromFileWithCutover(t.Context(), path, "", func() func() {
		matches, err := filepath.Glob(filepath.Join(filepath.Dir(st.DBPath()), ".wui-restore-*", "candidate.db"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("找不到唯一暂存文件: %v", err)
		}
		if err := os.WriteFile(matches[0], []byte("broken candidate"), 0o600); err != nil {
			t.Fatal(err)
		}
		return func() {}
	})
	if err == nil || backup == "" {
		t.Fatalf("重开失败时应保留恢复前快照: %v", err)
	}
	if err := ValidateBackupFile(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	checkRestoreTitle(t, st, "live")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(st.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	checkRestoreTitle(t, reopened, "live")
}
