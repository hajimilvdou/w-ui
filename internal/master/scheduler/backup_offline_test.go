package scheduler

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"w-ui/internal/master/store"
	"w-ui/internal/testutil"
)

func TestOfflineDailyBackupClock(t *testing.T) {
	st, err := store.Open(filepath.Join(testutil.TempDir(t), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := New(st, nil)
	ctx := t.Context()
	due := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	if s.checkBackup(ctx, due, "") != "" {
		t.Fatal("备份未启用")
	}
	if err := st.SetBackupSchedule(ctx, store.BackupSchedule{Enabled: true, Hour: 18, Keep: 1}); err != nil {
		t.Fatal(err)
	}
	if s.checkBackup(ctx, due.Add(-time.Second), "") != "" {
		t.Fatal("计划提前执行")
	}
	day := s.checkBackup(ctx, due, "")
	if day != "2026-12-31" {
		t.Fatal(day)
	}
	check := func(want string) {
		t.Helper()
		if files, err := st.ScheduledBackups(); err != nil || !slices.Equal(files, []string{want}) {
			t.Fatal(files, err)
		}
	}
	check(day)
	if s.checkBackup(ctx, due.Add(time.Minute), day) != day {
		t.Fatal("重复执行")
	}
	s.checkBackup(ctx, due.Add(25*time.Hour), day)
	check("2027-01-01")
}
