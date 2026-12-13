package sysctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"w-ui/pkg/sysenv"
)

const factoryArchiveID = "0000"

// ArchiveEntry 保存面板管理的参数和可恢复的配置，0000 为只读出厂基线。
type ArchiveEntry struct {
	ArchiveSummary
	DropInContent string            `json:"dropin_content,omitempty"`
	SysctlValues  map[string]string `json:"sysctl_values,omitempty"`
	Meta          *persistedMeta    `json:"meta,omitempty"`
	InitRWND      *int              `json:"initrwnd,omitempty"`
}

// ArchiveSummary is the lightweight list item returned in Detect() and archive list APIs.
type ArchiveSummary struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	CreatedAt         string `json:"created_at"`
	Role              string `json:"role,omitempty"`
	BWMbps            int    `json:"bw_mbps,omitempty"`
	RTTMs             int    `json:"rtt_ms,omitempty"`
	ShaperRateMbit    int    `json:"shaper_rate_mbit"`
	InitCWND          int    `json:"initcwnd"`
	CongestionControl string `json:"congestion_control"`
	RmemMax           string `json:"rmem_max"`
	IsFactory         bool   `json:"is_factory"`
	IsCurrent         bool   `json:"is_current"`
}

func (t *Tuner) archivesDir() string {
	return filepath.Join(t.backupDir, "tcpfit-archives")
}

func (t *Tuner) archivePath(id string) string {
	return filepath.Join(t.archivesDir(), id+".json")
}

// --- 存档与调优共用 opMu，持锁期间只调用内部方法，避免嵌套加锁 ---
func (t *Tuner) captureArchive() ArchiveEntry {
	vals := make(map[string]string, len(AllTunedKeys))
	if t.readParam != nil {
		for _, k := range AllTunedKeys {
			if v := strings.TrimSpace(t.readParam(k)); v != "" {
				vals[k] = v
			}
		}
	}
	var rate, cwnd, rwnd int
	if !t.dryRunSystem {
		_, rate, _ = detectActiveQdiscAndShaper(detectDefaultIface())
		cwnd, rwnd = detectRouteCWND()
	}
	return ArchiveEntry{
		ArchiveSummary: ArchiveSummary{
			CreatedAt:      time.Now().UTC().Format(time.RFC3339),
			ShaperRateMbit: rate, InitCWND: cwnd,
			CongestionControl: vals["net.ipv4.tcp_congestion_control"], RmemMax: vals["net.core.rmem_max"],
		},
		InitRWND: &rwnd, SysctlValues: vals,
	}
}

func (t *Tuner) readArchive(id string) (ArchiveEntry, error) {
	var entry ArchiveEntry
	b, err := os.ReadFile(t.archivePath(id))
	if err != nil {
		return entry, err
	}
	if json.Unmarshal(b, &entry) != nil || entry.ID != id || entry.IsFactory != (id == factoryArchiveID) {
		return ArchiveEntry{}, fmt.Errorf("存档 %s 损坏或编号不符", id)
	}
	return entry, entry.validate()
}

func (t *Tuner) writeArchive(entry ArchiveEntry) error {
	if err := entry.validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	return sysenv.WriteFileAtomic(t.archivePath(entry.ID), b, 0600)
}

// --- 仅当 0000 缺失时读取旧版备份，损坏的基线不得被当前值覆盖 ---
func (t *Tuner) factoryBaseline() (ArchiveEntry, error) {
	entry, err := t.readArchive(factoryArchiveID)
	if !errors.Is(err, os.ErrNotExist) {
		return entry, err
	}
	return t.legacyBaseline()
}

func (t *Tuner) legacyBaseline() (ArchiveEntry, error) {
	var entry ArchiveEntry
	data, err := os.ReadFile(filepath.Join(t.backupDir, "sysctl_prev.json"))
	if err != nil {
		return entry, err
	}
	if json.Unmarshal(data, &entry.SysctlValues) != nil {
		return entry, errors.New("旧版出厂参数备份损坏")
	}
	entry.ID, entry.IsFactory, entry.Name = factoryArchiveID, true, "出厂原始状态"
	entry.CongestionControl = entry.SysctlValues["net.ipv4.tcp_congestion_control"]
	entry.RmemMax = entry.SysctlValues["net.core.rmem_max"]
	return entry, entry.validate()
}

func (t *Tuner) ensureFactoryArchive() error {
	if _, err := t.readArchive(factoryArchiveID); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entry, err := t.legacyBaseline()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		entry = t.captureArchive()
		entry.ID, entry.Name, entry.IsFactory = factoryArchiveID, "出厂原始状态", true
	} else {
		entry.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := os.MkdirAll(t.archivesDir(), 0750); err != nil {
		return err
	}
	return t.writeArchive(entry)
}

func (t *Tuner) nextArchiveID() (string, error) {
	entries, err := os.ReadDir(t.archivesDir())
	if err != nil {
		return "", err
	}
	maxID := 0
	for _, file := range entries {
		if name, ok := strings.CutSuffix(file.Name(), ".json"); ok {
			if n, err := strconv.Atoi(name); err == nil && n > maxID && sanitizeArchiveID(name) == name {
				maxID = n
			}
		}
	}
	if maxID >= 99999999 {
		return "", errors.New("存档编号已用完")
	}
	return fmt.Sprintf("%04d", maxID+1), nil
}

// ListArchives 按编号返回存档，比较完整参数，避免不同配置都显示为当前状态。
func (t *Tuner) ListArchives() []ArchiveSummary {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	return t.listArchives(t.captureArchive())
}

func (t *Tuner) listArchives(current ArchiveEntry) []ArchiveSummary {
	entries, err := os.ReadDir(t.archivesDir())
	if err != nil {
		return nil
	}
	var list []ArchiveSummary
	for _, file := range entries {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || id == "" || sanitizeArchiveID(id) != id || !file.Type().IsRegular() {
			continue
		}
		item, err := t.readArchive(id)
		if err != nil {
			continue
		}
		item.IsCurrent = item.ShaperRateMbit == current.ShaperRateMbit && item.InitCWND == current.InitCWND &&
			(item.InitRWND == nil || *item.InitRWND == *current.InitRWND)
		for k, v := range item.SysctlValues {
			if current.SysctlValues[k] != v {
				item.IsCurrent = false
				break
			}
		}
		list = append(list, item.ArchiveSummary)
	}
	sort.Slice(list, func(i, j int) bool {
		if len(list[i].ID) != len(list[j].ID) {
			return len(list[i].ID) < len(list[j].ID)
		}
		return list[i].ID < list[j].ID
	})
	return list
}

func archiveName(name string) string {
	chars := []rune(strings.TrimSpace(name))
	return string(chars[:min(len(chars), 64)])
}

// SaveArchive 在同一把锁内读取配置、分配编号并发布存档。
func (t *Tuner) SaveArchive(name, role string, bwMbps, rttMs int) (*ArchiveSummary, error) {
	if err := t.lockManual(); err != nil {
		return nil, err
	}
	defer t.opMu.Unlock()
	if err := t.ensureFactoryArchive(); err != nil {
		return nil, err
	}
	return t.saveArchiveLocked(name, role, bwMbps, rttMs)
}

func (t *Tuner) saveArchiveLocked(name, role string, bwMbps, rttMs int) (*ArchiveSummary, error) {
	id, err := t.nextArchiveID()
	if err != nil {
		return nil, err
	}
	entry, err := t.captureConfig()
	if err != nil {
		return nil, err
	}
	entry.ID, entry.Name = id, archiveName(name)
	if entry.Name == "" {
		entry.Name = "snapshot-" + time.Now().Format("0102-1504")
	}
	entry.Role, entry.BWMbps, entry.RTTMs = role, bwMbps, rttMs
	if err := t.writeArchive(entry); err != nil {
		return nil, err
	}
	entry.IsCurrent = true
	return &entry.ArchiveSummary, nil
}

// RenameArchive 更新存档名称，保留完整的中文字符。
func (t *Tuner) RenameArchive(id, newName string) error {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	id = sanitizeArchiveID(id)
	if id == "" || id == factoryArchiveID {
		return errors.New("无效编号或出厂存档不可重命名")
	}
	name := archiveName(newName)
	if name == "" {
		return errors.New("存档名称不能为空")
	}
	entry, err := t.readArchive(id)
	if err != nil {
		return err
	}
	entry.Name = name
	return t.writeArchive(entry)
}

// DeleteArchive deletes a user archive (0000 is immutable).
func (t *Tuner) DeleteArchive(id string) error {
	t.opMu.Lock()
	defer t.opMu.Unlock()
	id = sanitizeArchiveID(id)
	if id == "" || id == factoryArchiveID {
		return errors.New("0000 出厂存档受保护，不可删除")
	}
	if err := os.Remove(t.archivePath(id)); err != nil {
		return fmt.Errorf("删除存档 %s 失败: %w", id, err)
	}
	return nil
}

func sanitizeArchiveID(id string) string {
	s := strings.TrimSpace(id)
	if len(s) == 0 || len(s) > 8 {
		return ""
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return ""
		}
	}
	if n, err := strconv.Atoi(s); err == nil {
		return fmt.Sprintf("%04d", n)
	}
	return ""
}
