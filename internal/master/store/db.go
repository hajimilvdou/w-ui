package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"w-ui/pkg/memlimit"
	"w-ui/pkg/protocol"
)

// Well-known SystemSetting keys.
const (
	SettingAutoFirewall         = "auto_firewall"
	SettingProbeEnabled         = "probe_enabled"      // "false" by default (Pure Proxy Panel mode)
	SettingStandaloneEnabled    = "standalone_enabled" // "true" | "false" | "" (inherit --standalone CLI flag)
	SettingProbeDomain          = "probe_domain"
	SettingPanelDomain          = "panel_domain"
	SettingAdminPath            = "admin_path"
	SettingUserPath             = "user_path"
	SettingIngressMode          = "ingress_mode" // mode_a | mode_c
	SettingCFToken              = "cf_api_token"
	SettingProbeSiteTitle       = "probe_site_title"
	SettingProbeShowBilling     = "probe_show_billing"
	SettingActiveProbeSkin      = "active_probe_skin" // "" = built-in default
	SettingProbeTheme           = "probe_builtin_theme"
	SettingProbeNight           = "probe_builtin_night"
	SettingPanelTheme           = "panel_builtin_theme"
	SettingPanelNight           = "panel_builtin_night"
	SettingFXRatesJSON          = "fx_rates_json"
	SettingSubGlobalEnabled     = "sub_global_enabled"
	SettingSubBlockBrowser      = "sub_block_browser"
	SettingSubSkipValidCAPin    = "sub_skip_valid_ca_pin"
	SettingSubHardenedSecurity  = "sub_hardened_security"
	SettingSubBlockQUIC         = "sub_block_quic"
	SettingSubForceHTTPS        = "sub_force_https"
	SettingSubIPCertEnabled     = "sub_ip_cert_enabled"
	SettingSubIPCertIP          = "sub_ip_cert_ip"
	SettingSubIPCertPEM         = "sub_ip_cert_pem"
	SettingSubIPKeyPEM          = "sub_ip_key_pem"
	SettingSubIPCertIssuer      = "sub_ip_cert_issuer"
	SettingSubIPCertNotAfter    = "sub_ip_cert_not_after"
	SettingExternalNodeFilter   = "external_node_filter_regex"
	SettingNeverBanLocalIP      = "security_never_ban_local_ip"
	SettingLoginMaxAttempts     = "security_login_max_attempts"
	SettingLoginLockMinutes     = "security_login_lock_minutes"
	SettingSubRateLimitPerMin   = "security_sub_rate_limit_per_min"
	SettingLatencyRetentionDays = "probe_latency_retention_days"
	SettingTrafficRetentionDays = "probe_traffic_retention_days"
	SettingUpdateRepo           = "system_update_repo"
	SettingUpdateManifestURL    = "system_update_manifest_url"
	SettingExternalHTTPS        = "cert_external_https_proxy"
	SettingCertAPIToken         = "cert_api_upload_token"
	SettingHTTPSAutoStart       = "https_auto_start"
	SettingHTTPSListenAddr      = "https_listen_addr"
	SettingProbeDefaultView     = "probe_default_view"
	SettingProbeDefaultLang     = "probe_default_lang"
	SettingProbeDefaultSort     = "probe_default_sort"
	SettingProbeSubtitle        = "probe_subtitle"
	SettingProbeFaviconURL      = "probe_favicon_url"
	SettingProbeFooterText      = "probe_footer_text"
	SettingProbeWSIntervalSec   = "probe_ws_interval_sec"
	SettingProbeShowSpecs       = "probe_show_specs"
	SettingProbeShowIPFlags     = "probe_show_ip_flags"
	SettingProbeShowTraffic     = "probe_show_traffic"
	SettingProbeShowExpire      = "probe_show_expire"
	SettingProbeShowCarriers    = "probe_show_carriers"
	SettingProbeAssetCurrency   = "probe_asset_currency"       // CNY | USD | EUR | HKD
	SettingProbeAssetPeriod     = "probe_asset_period"         // monthly | yearly | remaining
	SettingProbeShowRemaining   = "probe_show_remaining_value" // true | false
	SettingProbeAnnouncement    = "probe_announcement"
	SettingProbeAccessPassword  = "probe_access_password"
	SettingMetricsRetentionDays = "probe_metrics_retention_days"
	SettingAlertConfigJSON      = "alert_config_json"
	SettingAdminSessionEpoch    = "security_admin_session_epoch"
	SettingJWTSecret            = "internal_jwt_secret"
	SettingLastTrafficResetDate = "scheduler_last_reset_date"
)

// Store wraps the pure-Go SQLite WAL database with separated writer (1 conn) and concurrent read-only pools.
type Store struct {
	restoreMu    sync.Mutex
	userPortalMu sync.RWMutex
	dbMu         sync.RWMutex
	db           *gorm.DB
	readDB       *gorm.DB
	dbPath       string

	settingsWriteMu sync.Mutex
	settingsMu      sync.RWMutex
	settingsCache   map[string]string
	settingsLoaded  bool
}

// HoldUserPortalState 保持当前库及其用户认证状态，直到本次业务读写结束。
func (s *Store) HoldUserPortalState() func() {
	s.userPortalMu.RLock()
	return sync.OnceFunc(s.userPortalMu.RUnlock)
}

func openSQLiteHandles(dbPath string) (writeDB, readDB *gorm.DB, err error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
			return nil, nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	lowRAM := false
	if totalMem := memlimit.ReadSystemMemTotal(); totalMem > 0 && totalMem <= memlimit.SmallVPSMax {
		lowRAM = true
	}
	writerCacheKB := -4000
	readerCacheKB := -4000
	readMaxConns := 2
	readIdleConns := 2
	if lowRAM {
		writerCacheKB = -2000
		readerCacheKB = -2000
		readMaxConns = 1
		readIdleConns = 1
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = fmt.Sprintf("%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(%d)", dbPath, writerCacheKB)
	}

	wdb, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger:                 logger.Default.LogMode(logger.Silent),
		SkipDefaultTransaction: true,
		PrepareStmt:            true,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open sqlite: %w", err)
	}

	sqlDB, err := wdb.DB()
	if err != nil {
		return nil, nil, fmt.Errorf("get underlying sql.DB: %w", err)
	}

	// Single writer connection prevents SQLITE_BUSY contention and bounds memory below 10MB.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA temp_store = MEMORY;",
	}
	if dbPath != ":memory:" {
		pragmas = append([]string{"PRAGMA journal_mode = WAL;"}, pragmas...)
	}
	for _, p := range pragmas {
		if err := wdb.Exec(p).Error; err != nil {
			_ = sqlDB.Close()
			return nil, nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	// In file-backed WAL mode, open a dedicated concurrent read-only pool so
	// probe history/SLA/analytics reads never queue behind periodic telemetry writes.
	rdb := wdb
	if dbPath != ":memory:" {
		readDSN := fmt.Sprintf("%s?_pragma=query_only(ON)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(%d)", dbPath, readerCacheKB)
		if openedRead, rerr := gorm.Open(sqlite.Open(readDSN), &gorm.Config{
			Logger:                 logger.Default.LogMode(logger.Silent),
			SkipDefaultTransaction: true,
			PrepareStmt:            true,
		}); rerr == nil {
			if rSQL, serr := openedRead.DB(); serr == nil {
				rSQL.SetMaxOpenConns(readMaxConns)
				rSQL.SetMaxIdleConns(readIdleConns)
				rSQL.SetConnMaxLifetime(0)
				rdb = openedRead
			}
		}
	}
	return wdb, rdb, nil
}

// Open initializes a pure-Go SQLite database in WAL mode with separated write and read pools.
func Open(dbPath string) (*Store, error) {
	wdb, rdb, err := openSQLiteHandles(dbPath)
	if err != nil {
		return nil, err
	}

	s := &Store{
		db:            wdb,
		readDB:        rdb,
		dbPath:        dbPath,
		settingsCache: make(map[string]string),
	}
	if err := s.migrateAndSeed(); err != nil {
		_ = s.Close()
		return nil, err
	}
	s.reloadSettingsCache()
	return s, nil
}

func (s *Store) reloadSettingsCache() {
	var rows []SystemSetting
	if err := s.ReadDB().Find(&rows).Error; err != nil {
		return
	}
	fresh := make(map[string]string, len(rows))
	for _, r := range rows {
		fresh[r.Key] = r.Value
	}
	s.settingsMu.Lock()
	s.settingsCache = fresh
	s.settingsLoaded = true
	s.settingsMu.Unlock()
}

// DB exposes the writer *gorm.DB handle.
func (s *Store) DB() *gorm.DB {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	return s.db
}

// ReadDB exposes the concurrent read-only *gorm.DB pool (falls back to writer DB for :memory:).
func (s *Store) ReadDB() *gorm.DB {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// DBPath returns the filesystem path of the SQLite database file (or ":memory:").
func (s *Store) DBPath() string {
	return s.dbPath
}

// Close flushes WAL and closes both SQLite pools cleanly.
func (s *Store) Close() error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	return s.closeLocked()
}

func (s *Store) closeLocked() error {
	var firstErr error
	if s.readDB != nil && s.readDB != s.db {
		if rSQL, err := s.readDB.DB(); err == nil {
			if cerr := rSQL.Close(); cerr != nil && firstErr == nil {
				firstErr = cerr
			}
		}
	}
	if s.db != nil {
		if s.dbPath != ":memory:" {
			_ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);").Error
		}
		if wSQL, err := s.db.DB(); err == nil {
			if cerr := wSQL.Close(); cerr != nil && firstErr == nil {
				firstErr = cerr
			}
		}
	}
	s.readDB = nil
	s.db = nil
	return firstErr
}

// CreateTempBackup 生成已刷盘的独立快照。调用方使用后需删除返回的文件。
func (s *Store) CreateTempBackup(ctx context.Context, dir string) (string, error) {
	if s.dbPath == ":memory:" {
		return "", errors.New("cannot backup in-memory database with VACUUM INTO")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("建立备份目录: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".wui-backup-*.db")
	if err != nil {
		return "", fmt.Errorf("建立临时备份: %w", err)
	}

	// --- 导出期间固定当前数据库，查询结束后不再阻塞热恢复 ---
	s.dbMu.RLock()
	if s.db == nil {
		err = errors.New("活动数据库不可用")
	} else {
		err = s.db.WithContext(ctx).Exec("VACUUM INTO ?", tmp.Name()).Error
	}
	s.dbMu.RUnlock()
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close(), ctx.Err()); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("生成数据库备份: %w", err)
	}
	return tmp.Name(), nil
}

// BackupTo 在目标目录生成快照，成功后再替换同名旧备份。
func (s *Store) BackupTo(ctx context.Context, destPath string) error {
	if dest, err := os.Stat(destPath); err == nil {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			active, statErr := os.Stat(s.dbPath + suffix)
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return fmt.Errorf("检查活动库文件: %w", statErr)
			}
			if statErr == nil && os.SameFile(active, dest) {
				return errors.New("备份目标与活动数据库文件冲突")
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查备份目标: %w", err)
	}
	tmp, err := s.CreateTempBackup(ctx, filepath.Dir(destPath))
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, destPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("提交数据库备份: %w", err)
	}
	return nil
}

// ValidateBackupFile verifies SQLite file magic, PRAGMA integrity_check, and core W-UI tables.
func ValidateBackupFile(ctx context.Context, candidatePath string) error {
	f, err := os.Open(candidatePath)
	if err != nil {
		return fmt.Errorf("无法读取备份文件: %w", err)
	}
	header := make([]byte, 16)
	n, rerr := f.Read(header)
	_ = f.Close()
	if rerr != nil || n < 16 || string(header) != "SQLite format 3\x00" {
		return errors.New("无效的 SQLite 数据库文件（文件头不匹配）")
	}

	dsn := fmt.Sprintf("%s?_pragma=query_only(ON)&_pragma=busy_timeout(3000)", candidatePath)
	tmpDB, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return fmt.Errorf("无法打开上传的数据库文件: %w", err)
	}
	defer func() {
		if sqlDB, serr := tmpDB.DB(); serr == nil {
			_ = sqlDB.Close()
		}
	}()

	var integrity string
	if err := tmpDB.WithContext(ctx).Raw("PRAGMA integrity_check;").Scan(&integrity).Error; err != nil {
		return fmt.Errorf("数据库完整性校验失败: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		return fmt.Errorf("数据库损坏: %s", integrity)
	}

	requiredTables := []string{"admin_users", "system_settings", "nodes"}
	var found []string
	if err := tmpDB.WithContext(ctx).Raw(
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ?",
		requiredTables,
	).Scan(&found).Error; err != nil {
		return fmt.Errorf("表结构校验失败: %w", err)
	}
	if len(found) < len(requiredTables) {
		return errors.New("上传的 SQLite 文件不是有效的 W-UI 面板备份（缺少核心数据表）")
	}
	return nil
}

func copyFileStreaming(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	return writeSnapshot(src, dstPath)
}

func writeSnapshot(src io.Reader, dstPath string) error {
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(dst, src); err == nil {
		err = dst.Sync()
	}
	if err := errors.Join(err, dst.Close()); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return nil
}

// prepareRestoreCandidate migrates the staged SQLite candidate in isolation, rotates the JWT secret
// so all pre-restore Web/probe sessions must re-authenticate, checkpoints WAL, and loads its settings map.
func prepareRestoreCandidate(ctx context.Context, path string, local map[string]string) (map[string]string, error) {
	staged, err := Open(path)
	if err != nil {
		return nil, err
	}
	var rows []SystemSetting
	nextSecret, prepareErr := protocol.GenerateSecureToken(32)
	if prepareErr == nil {
		local[SettingJWTSecret] = nextSecret
		prepareErr = staged.SetSettings(ctx, local)
	}
	if prepareErr == nil {
		// 旧备份不能使已撤销的密钥重新生效。恢复后统一重新签发。
		prepareErr = staged.DB().WithContext(ctx).Exec("DELETE FROM api_keys").Error
	}
	if prepareErr == nil {
		prepareErr = staged.ReadDB().WithContext(ctx).Find(&rows).Error
	}
	if prepareErr == nil {
		var busy, pages, flushed int
		prepareErr = staged.DB().WithContext(ctx).
			Raw("PRAGMA wal_checkpoint(TRUNCATE)").
			Row().Scan(&busy, &pages, &flushed)
		if prepareErr == nil && busy != 0 {
			prepareErr = errors.New("暂存数据库 WAL 未完成检查点")
		}
	}
	if err := errors.Join(prepareErr, staged.Close()); err != nil {
		return nil, err
	}
	settings := make(map[string]string, len(rows))
	for _, row := range rows {
		settings[row.Key] = row.Value
	}
	return settings, nil
}

// RestoreFromFile validates uploadedPath, stages and migrates the candidate DB in an isolated temp
// directory on the same filesystem, snapshots the checkpointed active DB, and atomically swaps handles.
func (s *Store) RestoreFromFile(ctx context.Context, uploadedPath, backupDir string) (string, error) {
	return s.RestoreFromFileWithCutover(ctx, uploadedPath, backupDir, nil)
}

// RestoreFromFileWithCutover performs a live SQLite restore while invoking pause (if non-nil)
// right before acquiring dbMu for cutover, releasing the returned resume callback after dbMu unlocks.
func (s *Store) RestoreFromFileWithCutover(
	ctx context.Context, uploadedPath, backupDir string, pause func() func(),
) (string, error) {
	src, err := os.Open(uploadedPath)
	if err != nil {
		return "", fmt.Errorf("无法读取备份文件: %w", err)
	}
	defer func() { _ = src.Close() }()
	return s.RestoreFromReaderWithCutover(ctx, src, backupDir, pause)
}

// RestoreFromReaderWithCutover 直接暂存上传流，校验和迁移同一份副本。
// 调用方负责关闭输入流，只有候选库准备成功后才暂停业务。
func (s *Store) RestoreFromReaderWithCutover(
	ctx context.Context, src io.Reader, backupDir string, pause func() func(),
) (string, error) {
	return s.restoreSnapshot(ctx, src, backupDir, pause, false)
}

// MigrateFromReader 在候选库中保留新机网关与本地运行方式，沿用备份中的账号与二步验证。
func (s *Store) MigrateFromReader(ctx context.Context, src io.Reader, backupDir string, pause func() func()) (string, error) {
	return s.restoreSnapshot(ctx, src, backupDir, pause, true)
}

func (s *Store) restoreSnapshot(ctx context.Context, src io.Reader, backupDir string, pause func() func(), migrate bool) (string, error) {
	if s.dbPath == ":memory:" {
		return "", errors.New("in-memory database cannot be restored from file")
	}
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if backupDir == "" {
		backupDir = filepath.Join(filepath.Dir(s.dbPath), "backups")
	}

	// Stage, migrate, rotate JWT secret, and WAL-checkpoint the candidate database before closing the active store.
	stageDir, err := os.MkdirTemp(filepath.Dir(s.dbPath), ".wui-restore-")
	if err != nil {
		return "", fmt.Errorf("建立恢复暂存目录: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()
	stagedPath := filepath.Join(stageDir, "candidate.db")
	if err := writeSnapshot(src, stagedPath); err != nil {
		return "", fmt.Errorf("写入候选库: %w", err)
	}
	if err := ValidateBackupFile(ctx, stagedPath); err != nil {
		return "", err
	}
	local := make(map[string]string)
	if migrate {
		settings := s.AllSettings()
		for _, key := range []string{
			SettingAdminPath, SettingUserPath, SettingPanelDomain, SettingProbeDomain, SettingIngressMode,
			SettingExternalHTTPS, SettingHTTPSAutoStart, SettingHTTPSListenAddr, SettingCertAPIToken,
			SettingSubIPCertEnabled, SettingSubIPCertIP, SettingSubIPCertPEM, SettingSubIPKeyPEM,
			SettingSubIPCertIssuer, SettingSubIPCertNotAfter, SettingStandaloneEnabled, SettingAutoFirewall,
			SettingProbeEnabled, SettingActiveProbeSkin, SettingBackupSchedule,
		} {
			local[key] = settings[key]
		}
	}
	fresh, err := prepareRestoreCandidate(ctx, stagedPath, local)
	if err != nil {
		return "", fmt.Errorf("准备候选库失败: %w", err)
	}

	suffix := strings.TrimPrefix(filepath.Base(stageDir), ".wui-restore-")
	backupPath := filepath.Join(backupDir, fmt.Sprintf("pre-restore-%s-%s.db",
		time.Now().UTC().Format("20060102-150405"), suffix))
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		return "", fmt.Errorf("建立恢复前快照目录: %w", err)
	}

	s.userPortalMu.Lock()
	defer s.userPortalMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if pause != nil {
		resume := pause()
		defer resume()
	}

	// Atomically close active DB, snapshot it, swap candidate in, and reopen handles.
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var preBackup string
	reopen := func(cause error) (string, error) {
		writeDB, readDB, err := openSQLiteHandles(s.dbPath)
		if err != nil {
			return preBackup, errors.Join(cause, fmt.Errorf("重新打开活动库: %w", err))
		}
		s.db, s.readDB = writeDB, readDB
		return preBackup, cause
	}
	if err := s.closeLocked(); err != nil {
		return reopen(fmt.Errorf("关闭活动库失败: %w", err))
	}
	for _, walSuffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(s.dbPath + walSuffix); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return reopen(fmt.Errorf("检查活动库 %s: %w", walSuffix, err))
			}
			return reopen(fmt.Errorf("活动库仍有 %s 文件，请结束其他连接后重试", walSuffix))
		}
	}
	backupTemp := backupPath + ".tmp"
	if err := copyFileStreaming(s.dbPath, backupTemp); err != nil {
		return reopen(fmt.Errorf("生成恢复前快照: %w", err))
	}
	if err := os.Rename(backupTemp, backupPath); err != nil {
		_ = os.Remove(backupTemp)
		return reopen(fmt.Errorf("提交恢复前快照: %w", err))
	}
	preBackup = backupPath
	// --- 替换前最后一次检查取消状态，替换后必须完成重开或回滚 ---
	if err := ctx.Err(); err != nil {
		return reopen(err)
	}
	if err := os.Rename(stagedPath, s.dbPath); err != nil {
		return reopen(fmt.Errorf("替换数据库文件: %w", err))
	}
	writeDB, readDB, err := openSQLiteHandles(s.dbPath)
	if err != nil {
		cause := fmt.Errorf("打开候选库失败: %w", err)
		rollbackPath := filepath.Join(stageDir, "rollback.db")
		if copyErr := copyFileStreaming(preBackup, rollbackPath); copyErr != nil {
			return preBackup, errors.Join(cause, fmt.Errorf("准备回滚文件: %w", copyErr))
		}
		for _, walSuffix := range []string{"-wal", "-shm"} {
			if rmErr := os.Remove(s.dbPath + walSuffix); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return preBackup, errors.Join(cause, fmt.Errorf("清理候选库 %s: %w", walSuffix, rmErr))
			}
		}
		if swapErr := os.Rename(rollbackPath, s.dbPath); swapErr != nil {
			return preBackup, errors.Join(cause, fmt.Errorf("还原恢复前快照: %w", swapErr))
		}
		return reopen(cause)
	}
	s.db, s.readDB = writeDB, readDB
	s.settingsMu.Lock()
	s.settingsCache = fresh
	s.settingsLoaded = true
	s.settingsMu.Unlock()
	return preBackup, nil
}

// ProbePurgeCounts records the number of history rows removed during an atomic probe purge.
type ProbePurgeCounts struct {
	Latency int64
	Metrics int64
}

// PurgeProbeHistory atomically disables the probe module, clears active skin pointer,
// and wipes both latency and hardware metrics history tables in a single SQLite transaction.
func (s *Store) PurgeProbeHistory(ctx context.Context) (ProbePurgeCounts, error) {
	var counts ProbePurgeCounts
	err := s.UpdateWithSettings(ctx, map[string]string{
		SettingProbeEnabled:    "false",
		SettingActiveProbeSkin: "",
	}, func(tx *gorm.DB) error {
		latency := tx.Where("1=1").Delete(&NodeLatencyLog{})
		if latency.Error != nil {
			return latency.Error
		}
		metrics := tx.Where("1=1").Delete(&NodeMetricsHistory{})
		if metrics.Error != nil {
			return metrics.Error
		}
		if err := tx.Model(&ProbeSkin{}).Where("active = ?", true).Update("active", false).Error; err != nil {
			return err
		}
		counts = ProbePurgeCounts{Latency: latency.RowsAffected, Metrics: metrics.RowsAffected}
		return nil
	})
	if err != nil {
		return ProbePurgeCounts{}, err
	}
	return counts, nil
}

// UserSessionScope binds a user-portal read or write to the authenticated session epoch and enabled state.
func UserSessionScope(db *gorm.DB, userID uint, epoch int64) *gorm.DB {
	return db.Model(&User{}).Where("id = ? AND enabled = ? AND session_epoch = ?", userID, true, epoch)
}

// ResetUserSubscriptionToken rotates a user's subscription token and returns it only after SQLite confirms the update.
func (s *Store) ResetUserSubscriptionToken(ctx context.Context, userID uint) (string, error) {
	q := s.DB().WithContext(ctx).Model(&User{}).Where("id = ?", userID)
	return resetUserSubscriptionToken(q)
}

// ResetUserSubscriptionTokenForSession rotates a user's subscription token only while the session epoch remains valid.
func (s *Store) ResetUserSubscriptionTokenForSession(ctx context.Context, userID uint, epoch int64) (string, error) {
	return resetUserSubscriptionToken(UserSessionScope(s.DB().WithContext(ctx), userID, epoch).Where("portal_access & ? != 0", PortalReset))
}

func resetUserSubscriptionToken(q *gorm.DB) (string, error) {
	token, err := protocol.GenerateSecureToken(16)
	if err != nil {
		return "", err
	}
	res := q.Update("sub_token", token)
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		return "", gorm.ErrRecordNotFound
	}
	return token, nil
}

// AllSettings returns a snapshot copy of all SystemSetting key-value pairs directly from RAM cache.
func (s *Store) AllSettings() map[string]string {
	s.settingsMu.RLock()
	out := make(map[string]string, len(s.settingsCache))
	for k, v := range s.settingsCache {
		out[k] = v
	}
	s.settingsMu.RUnlock()
	return out
}

// GetSetting reads a SystemSetting key with a fallback default using the authoritative in-memory cache.
func (s *Store) GetSetting(ctx context.Context, key, fallback string) string {
	s.settingsMu.RLock()
	if v, ok := s.settingsCache[key]; ok {
		s.settingsMu.RUnlock()
		return v
	}
	loaded := s.settingsLoaded
	s.settingsMu.RUnlock()
	if loaded {
		return fallback
	}

	var row SystemSetting
	if err := s.ReadDB().WithContext(ctx).First(&row, "key = ?", key).Error; err != nil {
		return fallback
	}
	s.settingsMu.Lock()
	s.settingsCache[key] = row.Value
	s.settingsMu.Unlock()
	return row.Value
}

// SetSetting upserts a SystemSetting key-value pair and updates the in-memory cache atomically.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if s.db == nil {
		return errors.New("active database unavailable")
	}
	row := SystemSetting{Key: key, Value: value, UpdatedAt: time.Now().UTC()}
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		return err
	}
	s.settingsMu.Lock()
	s.settingsCache[key] = value
	s.settingsMu.Unlock()
	return nil
}

// SetSettings atomically upserts multiple SystemSetting pairs in a single SQLite transaction
// and refreshes the in-memory cache once committed.
func (s *Store) SetSettings(ctx context.Context, kv map[string]string) error {
	return s.UpdateWithSettings(ctx, kv, nil)
}

// UpdateWithSettings commits an optional business DB mutation together with SystemSetting updates
// inside one SQLite transaction and refreshes the settings cache under dbMu.RLock once committed.
func (s *Store) UpdateWithSettings(ctx context.Context, kv map[string]string, update func(*gorm.DB) error) error {
	if len(kv) == 0 && update == nil {
		return nil
	}
	return s.UpdateWithDynamicSettings(ctx, func(tx *gorm.DB) (map[string]string, error) {
		if update != nil {
			if err := update(tx); err != nil {
				return nil, err
			}
		}
		return kv, nil
	})
}

// UpdateWithDynamicSettings runs update inside a SQLite transaction and atomically persists any
// SystemSetting key-values returned by update within the SAME transaction before refreshing cache (L01).
func (s *Store) UpdateWithDynamicSettings(ctx context.Context, update func(*gorm.DB) (map[string]string, error)) error {
	if update == nil {
		return nil
	}
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if s.db == nil {
		return errors.New("active database unavailable")
	}
	now := time.Now().UTC()
	var kv map[string]string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var uerr error
		kv, uerr = update(tx)
		if uerr != nil {
			return uerr
		}
		for key, value := range kv {
			row := SystemSetting{Key: key, Value: value, UpdatedAt: now}
			if err := tx.Save(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(kv) > 0 {
		s.settingsMu.Lock()
		for key, value := range kv {
			s.settingsCache[key] = value
		}
		s.settingsMu.Unlock()
	}
	return nil
}

// IsProbeEnabled reports whether the optional public probe & carrier latency module is enabled.
// Defaults to false (Pure Proxy Panel mode) until explicitly turned on in Settings or installer.
func (s *Store) IsProbeEnabled(ctx context.Context) bool {
	return strings.EqualFold(strings.TrimSpace(s.GetSetting(ctx, SettingProbeEnabled, "false")), "true")
}

func (s *Store) migrateAndSeed() error {
	return s.migrateAndSeedLocked()
}

func (s *Store) migrateAndSeedLocked() error {
	models := []any{
		&AdminUser{},
		&APIKey{},
		&SystemSetting{},
		&ProbeSkin{},
		&SubTemplate{},
		&Plan{},
		&User{},
		&UserPlanTerm{},
		&Node{},
		&Inbound{},
		&ChainRoute{},
		&ExternalSub{},
		&TrafficDaily{},
		&LineUsage{},
		&NodeTrafficDaily{},
		&AgentReportState{},
		&AgentReportBootState{},
		&ProbeTarget{},
		&NodeLatencyLog{},
		&NodeMetricsHistory{},
		&AlertEvent{},
		&AuditLog{},
		&DNSProvider{},
		&ManagedCertificate{},
	}
	if err := s.db.AutoMigrate(models...); err != nil {
		return fmt.Errorf("auto-migrate schema: %w", err)
	}
	// --- 仅在首次升级时补齐旧业务管理员权限，保留显式空权限。之后缺失权限不再自动授权。 ---
	const accessMigrated = "admin_access_migrated"
	if err := s.db.Exec(`UPDATE admin_users SET access = ?
		WHERE operator_revision > 0 AND access IS NULL
		  AND NOT EXISTS (SELECT 1 FROM system_settings WHERE key = ?)`,
		`{"traffic":"read","servers":"write","nodes":"write","chains":"write","plans":"write","users":"write","templates":"write"}`, accessMigrated).Error; err != nil {
		return fmt.Errorf("迁移业务管理员权限: %w", err)
	}
	if err := s.db.Exec(`
		INSERT OR IGNORE INTO agent_report_boot_states
		    (node_id, xray_boot_id, last_seq, last_batch_id, updated_at)
		SELECT legacy.node_id, legacy.xray_boot_id, legacy.last_seq, legacy.last_batch_id, legacy.updated_at
		FROM agent_report_states AS legacy
		JOIN nodes ON nodes.id = legacy.node_id
		WHERE legacy.xray_boot_id <> '' AND legacy.last_seq > 0
	`).Error; err != nil {
		return fmt.Errorf("迁移 Agent 计费水位: %w", err)
	}

	// Clean up superseded non-covering latency indexes replaced by covering composite indexes.
	_ = s.db.Exec("DROP INDEX IF EXISTS idx_latency_node_time;").Error
	_ = s.db.Exec("DROP INDEX IF EXISTS idx_latency_node_target_time;").Error
	_ = s.db.Exec("DROP INDEX IF EXISTS idx_node_latency_logs_target_id;").Error
	_ = s.db.Exec("PRAGMA optimize;").Error

	// Seed default settings once without overwriting existing values.
	adminRand, err := protocol.GenerateSecureToken(6)
	if err != nil {
		return err
	}
	userRand, err := protocol.GenerateSecureToken(6)
	if err != nil {
		return err
	}
	certAPITok, err := protocol.GenerateSecureToken(18)
	if err != nil {
		return err
	}

	defaults := map[string]string{
		accessMigrated:              "true",
		firewallDefaultMigrated:     "true",
		SettingAutoFirewall:         "true",
		SettingProbeEnabled:         "false", // Default off: Pure Proxy Panel mode; toggle on anytime in Settings or installer
		SettingProbeDomain:          "",
		SettingPanelDomain:          "",
		SettingUpdateRepo:           "hajimilvdou/w-ui",
		SettingAdminPath:            "/w-" + adminRand,
		SettingUserPath:             "/u-" + userRand,
		SettingIngressMode:          "mode_a",
		SettingExternalHTTPS:        "false",
		SettingCertAPIToken:         "wui_cert_" + certAPITok,
		SettingHTTPSAutoStart:       "false",
		SettingHTTPSListenAddr:      ":443",
		SettingProbeSiteTitle:       "Server Monitor", // Zero proxy/W-UI keywords
		SettingProbeShowBilling:     "false",          // Safe default; admin can toggle on
		SettingActiveProbeSkin:      "",
		SettingProbeTheme:           "classic",
		SettingProbeNight:           "true",
		SettingProbeDefaultView:     "grid",
		SettingProbeDefaultLang:     "zh",
		SettingProbeDefaultSort:     "default",
		SettingProbeSubtitle:        "",
		SettingProbeFaviconURL:      "",
		SettingProbeFooterText:      "",
		SettingProbeWSIntervalSec:   "2",
		SettingProbeShowSpecs:       "true",
		SettingProbeShowIPFlags:     "true",
		SettingProbeShowTraffic:     "true",
		SettingProbeShowExpire:      "true",
		SettingProbeShowCarriers:    "true",
		SettingProbeAssetCurrency:   "CNY",
		SettingProbeAssetPeriod:     "monthly",
		SettingProbeShowRemaining:   "true",
		SettingProbeAnnouncement:    "",
		SettingProbeAccessPassword:  "",
		SettingMetricsRetentionDays: "7",
		SettingAlertConfigJSON:      "{}",
		SettingAdminSessionEpoch:    "0",
		SettingPanelTheme:           "classic",
		SettingPanelNight:           "false",
		SettingSubGlobalEnabled:     "true",
		SettingSubBlockBrowser:      "false",
		SettingSubSkipValidCAPin:    "true",  // Prevent Let's Encrypt 90-day renewal breakage
		SettingSubHardenedSecurity:  "true",  // Zero-DNS-leak encrypted DoH + sniffer + proxy-tunneled rulesets
		SettingSubBlockQUIC:         "true",  // Block UDP/443 QUIC to prevent plaintext SNI leak & force TCP proxy tunnel
		SettingSubForceHTTPS:        "false", // Opt-in strict HTTPS-only subscription delivery once panel TLS is enabled
		SettingExternalNodeFilter:   "剩余|流量|到期|订阅|时间|重置",
		SettingNeverBanLocalIP:      "true", // Prevent proxy/docker lockout
		SettingLoginMaxAttempts:     "5",
		SettingLoginLockMinutes:     "15",
		SettingSubRateLimitPerMin:   "60",
		SettingLatencyRetentionDays: "7",
		SettingTrafficRetentionDays: "90",
		SettingFXRatesJSON:          `{"CNY":1.0,"USD":7.25,"EUR":7.85,"GBP":9.20,"HKD":0.93,"JPY":0.048,"TWD":0.225,"SGD":5.40,"AUD":4.75,"CAD":5.20}`,
	}
	var existingKeys []string
	if err := s.db.Model(&SystemSetting{}).Pluck("key", &existingKeys).Error; err != nil {
		return fmt.Errorf("读取已有设置: %w", err)
	}
	existingSet := make(map[string]struct{}, len(existingKeys))
	for _, k := range existingKeys {
		existingSet[k] = struct{}{}
	}
	var toSeed []SystemSetting
	now := time.Now().UTC()
	for k, v := range defaults {
		if _, ok := existingSet[k]; !ok {
			toSeed = append(toSeed, SystemSetting{Key: k, Value: v, UpdatedAt: now})
		}
	}
	if len(toSeed) > 0 {
		// --- 旧版升级默认关闭。策略、配置版本与迁移标记一起提交，之后尊重管理员的选择。 ---
		if err := s.db.Transaction(func(tx *gorm.DB) error {
			if _, done := existingSet[firewallDefaultMigrated]; !done {
				_, hasPolicy := existingSet[SettingAutoFirewall]
				if err := migrateFirewallDefault(tx, hasPolicy); err != nil {
					return err
				}
			}
			return tx.Create(&toSeed).Error
		}); err != nil {
			return fmt.Errorf("seed default settings: %w", err)
		}
	}

	// Seed 3 built-in visual subscription templates (zero generic emoji).
	if err := s.seedBuiltinTemplates(); err != nil {
		return err
	}

	// Seed default 6-carrier probe targets matching the reference probe layout.
	if err := s.seedDefaultProbeTargets(); err != nil {
		return err
	}

	return nil
}

type builtinGroupSpec struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"` // select | url-test | fallback | load-balance
	IncludeAll    bool     `json:"include_all"`
	Filter        string   `json:"filter,omitempty"`
	ExcludeFilter string   `json:"exclude_filter,omitempty"`
	IncludeType   string   `json:"include_type,omitempty"`
	Proxies       []string `json:"proxies,omitempty"`
	URL           string   `json:"url,omitempty"`
	Interval      int      `json:"interval,omitempty"`
	Tolerance     int      `json:"tolerance,omitempty"`
}

func (s *Store) seedBuiltinTemplates() error {
	var count int64
	s.db.Model(&SubTemplate{}).Count(&count)
	if count > 0 {
		return nil
	}

	toJSON := func(groups []builtinGroupSpec) string {
		b, _ := json.Marshal(groups)
		return string(b)
	}

	builtins := []SubTemplate{
		{
			Name:         "MetaCubeX 官方二进制分流",
			ClientFamily: "clash",
			RuleSource:   "metacubex_official",
			CDNMirror:    "fastly_jsdelivr",
			IsBuiltin:    true,
			UserVisible:  true,
			GroupsSpecJSON: toJSON([]builtinGroupSpec{
				{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "DIRECT"}},
				{Name: "自动选择", Type: "url-test", IncludeAll: true, ExcludeFilter: "测试|过期|到期", URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
				{Name: "AI 服务", Type: "select", IncludeAll: true, Proxies: []string{"节点选择", "自动选择"}},
				{Name: "流媒体", Type: "select", IncludeAll: true, Proxies: []string{"节点选择", "自动选择"}},
				{Name: "Telegram", Type: "select", IncludeAll: true, Proxies: []string{"节点选择", "自动选择"}},
			}),
		},
		{
			Name:         "Blackmatrix7 AI 与流媒体精细",
			ClientFamily: "clash",
			RuleSource:   "blackmatrix7",
			CDNMirror:    "fastly_jsdelivr",
			IsBuiltin:    true,
			UserVisible:  true,
			GroupsSpecJSON: toJSON([]builtinGroupSpec{
				{Name: "节点选择", Type: "select", IncludeAll: true, Proxies: []string{"自动选择", "香港节点", "日本节点", "美国节点", "新加坡节点"}},
				{Name: "自动选择", Type: "url-test", IncludeAll: true, ExcludeFilter: "测试|过期|到期", URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
				{Name: "AI 服务专用", Type: "select", Proxies: []string{"美国节点", "日本节点", "新加坡节点", "节点选择"}},
				{Name: "流媒体平台", Type: "select", Proxies: []string{"香港节点", "日本节点", "美国节点", "节点选择"}},
				{Name: "Telegram", Type: "select", Proxies: []string{"新加坡节点", "香港节点", "节点选择"}},
				{Name: "香港节点", Type: "url-test", IncludeAll: true, Filter: `香港|(^|[^a-z])hk([^a-z]|$)|Hong Kong`, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
				{Name: "日本节点", Type: "url-test", IncludeAll: true, Filter: `日本|(^|[^a-z])(jp|jpn)([^a-z]|$)|大阪|东京|Japan`, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
				{Name: "美国节点", Type: "url-test", IncludeAll: true, Filter: `美国|(^|[^a-z])(us|usa|la|vmiss)([^a-z]|$)|洛杉矶|America`, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
				{Name: "新加坡节点", Type: "url-test", IncludeAll: true, Filter: `新加坡|(^|[^a-z])sg([^a-z]|$)|Singapore`, URL: "https://cp.cloudflare.com/generate_204", Interval: 300, Tolerance: 50},
			}),
		},
		{
			Name:         "Loyalsoldier 经典自动优选",
			ClientFamily: "clash",
			RuleSource:   "loyalsoldier",
			CDNMirror:    "fastly_jsdelivr",
			IsBuiltin:    true,
			UserVisible:  true,
			GroupsSpecJSON: toJSON([]builtinGroupSpec{
				{Name: "全自动优选", Type: "url-test", IncludeAll: true, ExcludeFilter: "测试|过期|到期", URL: "https://cp.cloudflare.com/generate_204", Interval: 180, Tolerance: 30},
				{Name: "故障备用", Type: "fallback", IncludeAll: true, ExcludeFilter: "测试|过期|到期", URL: "https://cp.cloudflare.com/generate_204", Interval: 300},
				{Name: "Telegram", Type: "select", IncludeAll: true, Proxies: []string{"全自动优选", "故障备用"}},
			}),
		},
	}

	return s.db.Create(&builtins).Error
}

func (s *Store) seedDefaultProbeTargets() error {
	var count int64
	s.db.Model(&ProbeTarget{}).Count(&count)
	if count > 0 {
		return nil
	}
	targets := []ProbeTarget{
		{Name: "广东电信", HostPort: "gd-ct-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 1, Enabled: true},
		{Name: "广东联通", HostPort: "gd-cu-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 2, Enabled: true},
		{Name: "广东移动", HostPort: "gd-cm-dualstack.ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 3, Enabled: true},
		{Name: "阿里华东", HostPort: "223.5.5.5:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 4, Enabled: true},
		{Name: "腾讯华南", HostPort: "119.29.29.29:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 5, Enabled: true},
		{Name: "BGP 综合", HostPort: "ip.zstaticcdn.com:443", ProbeType: "tcping", IntervalSec: 30, SortOrder: 6, Enabled: true},
	}
	return s.db.Create(&targets).Error
}
