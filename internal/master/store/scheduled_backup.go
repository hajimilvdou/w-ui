package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// SettingBackupSchedule 是本机的备份计划，迁移到其他机器时沿用目标机配置。
const SettingBackupSchedule = "backup_schedule"

// BackupSchedule 每天按 UTC 整点生成一份快照，只轮换专属目录下的定时备份。
type BackupSchedule struct {
	Enabled bool `json:"enabled"`
	Hour    int  `json:"hour"`
	Keep    int  `json:"keep"`
}

// Validate 检查备份时间和保留数量。
func (p BackupSchedule) Validate() error {
	if p.Hour < 0 || p.Hour > 23 || p.Keep < 1 || p.Keep > 30 {
		return errors.New("请选择 0–23 点及保留 1–30 份")
	}
	return nil
}

// BackupSchedule 读取本机计划，首次使用时不占用备份空间。
func (s *Store) BackupSchedule(ctx context.Context) (BackupSchedule, error) {
	p := BackupSchedule{Hour: 19, Keep: 7}
	if raw := s.GetSetting(ctx, SettingBackupSchedule, ""); raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return p, err
		}
	}
	return p, p.Validate()
}

// SetBackupSchedule 仅更新计划，保留份数的变更在下一份备份成功后生效。
func (s *Store) SetBackupSchedule(ctx context.Context, p BackupSchedule) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, SettingBackupSchedule, string(raw))
}

const snapshotLayout = "2006-01-02.db"

func (s *Store) scheduledDir() string {
	return filepath.Join(filepath.Dir(s.dbPath), "backups", "scheduled")
}

// ScheduledBackups 只列出由计划任务生成的日期文件，最近的排在前面。
func (s *Store) ScheduledBackups() ([]string, error) {
	items, err := os.ReadDir(s.scheduledDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	dates := make([]string, 0, len(items))
	for _, item := range items {
		date, err := time.Parse(snapshotLayout, item.Name())
		if err == nil && item.Type().IsRegular() {
			dates = append(dates, date.Format(time.DateOnly))
		}
	}
	slices.Reverse(dates)
	return dates, nil
}

// OpenScheduledBackup 只接受日期，禁止跟随目录外的符号链接。
func (s *Store) OpenScheduledBackup(date string) (*os.File, error) {
	day, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return nil, err
	}
	return os.OpenInRoot(s.scheduledDir(), day.Format(snapshotLayout))
}

// RunScheduledBackup 重启后按日期去重。新快照写入成功后才清理过期文件。
func (s *Store) RunScheduledBackup(ctx context.Context, now time.Time, keep int) error {
	dir := s.scheduledDir()
	name := now.UTC().Format(snapshotLayout)
	if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := s.BackupTo(ctx, filepath.Join(dir, name)); err != nil {
		return err
	}
	dates, err := s.ScheduledBackups()
	if err != nil {
		return err
	}
	for _, day := range dates[min(keep, len(dates)):] {
		if err := os.Remove(filepath.Join(dir, day+".db")); err != nil {
			return err
		}
	}
	return nil
}
