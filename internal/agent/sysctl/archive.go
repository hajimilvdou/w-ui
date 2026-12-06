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
)

const factoryArchiveID = "0000"

// ArchiveEntry represents a saved TCPFit tuning snapshot (0000 = immutable factory baseline).
type ArchiveEntry struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	CreatedAt         string            `json:"created_at"`
	Role              string            `json:"role,omitempty"`
	BWMbps            int               `json:"bw_mbps,omitempty"`
	RTTMs             int               `json:"rtt_ms,omitempty"`
	ShaperRateMbit    int               `json:"shaper_rate_mbit"`
	InitCWND          int               `json:"initcwnd"`
	CongestionControl string            `json:"congestion_control"`
	RmemMax           string            `json:"rmem_max"`
	IsFactory         bool              `json:"is_factory"`
	IsCurrent         bool              `json:"is_current"`
	DropInContent     string            `json:"dropin_content,omitempty"`
	SysctlValues      map[string]string `json:"sysctl_values,omitempty"`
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

// ensureFactoryArchive captures the untouched pre-tuning kernel/qdisc/route state once as 0000.
func (t *Tuner) ensureFactoryArchive() error {
	if err := os.MkdirAll(t.archivesDir(), 0o750); err != nil {
		return err
	}
	p := t.archivePath(factoryArchiveID)
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	vals := make(map[string]string, len(AllTunedKeys))
	if t.readParam != nil {
		for _, k := range AllTunedKeys {
			if v := strings.TrimSpace(t.readParam(k)); v != "" {
				vals[k] = v
			}
		}
	}
	var shaperRate, ic int
	if !t.dryRunSystem {
		iface := detectDefaultIface()
		_, shaperRate, _ = detectActiveQdiscAndShaper(iface)
		ic, _ = detectRouteCWND()
	}
	entry := ArchiveEntry{
		ID:                factoryArchiveID,
		Name:              "出厂原始状态",
		CreatedAt:         time.Now().UTC().Format(time.RFC3339),
		ShaperRateMbit:    shaperRate,
		InitCWND:          ic,
		CongestionControl: vals["net.ipv4.tcp_congestion_control"],
		RmemMax:           vals["net.core.rmem_max"],
		IsFactory:         true,
		SysctlValues:      vals,
	}
	b, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func (t *Tuner) nextArchiveID() string {
	entries, err := os.ReadDir(t.archivesDir())
	if err != nil {
		return "0001"
	}
	maxID := 0
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if n, err := strconv.Atoi(name); err == nil && n > maxID {
			maxID = n
		}
	}
	return fmt.Sprintf("%04d", maxID+1)
}

// ListArchives returns all saved tuning snapshots (0000 first, then numbered ascending), marking the active state.
func (t *Tuner) ListArchives() []ArchiveSummary {
	entries, err := os.ReadDir(t.archivesDir())
	if err != nil {
		return nil
	}
	var curCC, curRmem string
	var curShaper int
	if t.readParam != nil {
		curCC = strings.TrimSpace(t.readParam("net.ipv4.tcp_congestion_control"))
		curRmem = strings.TrimSpace(t.readParam("net.core.rmem_max"))
	}
	if !t.dryRunSystem {
		iface := detectDefaultIface()
		_, curShaper, _ = detectActiveQdiscAndShaper(iface)
	}

	var list []ArchiveSummary
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(t.archivesDir(), e.Name()))
		if rerr != nil {
			continue
		}
		var item ArchiveEntry
		if json.Unmarshal(b, &item) != nil || item.ID == "" {
			continue
		}
		isCurrent := item.ShaperRateMbit == curShaper &&
			(item.CongestionControl == "" || item.CongestionControl == curCC) &&
			(item.RmemMax == "" || item.RmemMax == curRmem)
		list = append(list, ArchiveSummary{
			ID:                item.ID,
			Name:              item.Name,
			CreatedAt:         item.CreatedAt,
			Role:              item.Role,
			BWMbps:            item.BWMbps,
			RTTMs:             item.RTTMs,
			ShaperRateMbit:    item.ShaperRateMbit,
			InitCWND:          item.InitCWND,
			CongestionControl: item.CongestionControl,
			RmemMax:           item.RmemMax,
			IsFactory:         item.IsFactory || item.ID == factoryArchiveID,
			IsCurrent:         isCurrent,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list
}

// SaveArchive captures the current active tuning state (sysctl + qdisc shaper + initcwnd) into a named archive.
func (t *Tuner) SaveArchive(name string, role string, bwMbps, rttMs int) (*ArchiveSummary, error) {
	if err := t.ensureFactoryArchive(); err != nil {
		return nil, err
	}
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = "snapshot-" + time.Now().Format("0102-1504")
	}
	if r := []rune(cleanName); len(r) > 64 {
		cleanName = string(r[:64])
	}

	vals := make(map[string]string, len(AllTunedKeys))
	if t.readParam != nil {
		for _, k := range AllTunedKeys {
			if v := strings.TrimSpace(t.readParam(k)); v != "" {
				vals[k] = v
			}
		}
	}
	dropInBytes, _ := os.ReadFile(t.dropInPath)
	var shaperRate, ic int
	if !t.dryRunSystem {
		iface := detectDefaultIface()
		_, shaperRate, _ = detectActiveQdiscAndShaper(iface)
		ic, _ = detectRouteCWND()
	}

	id := t.nextArchiveID()
	entry := ArchiveEntry{
		ID:                id,
		Name:              cleanName,
		CreatedAt:         time.Now().UTC().Format(time.RFC3339),
		Role:              role,
		BWMbps:            bwMbps,
		RTTMs:             rttMs,
		ShaperRateMbit:    shaperRate,
		InitCWND:          ic,
		CongestionControl: vals["net.ipv4.tcp_congestion_control"],
		RmemMax:           vals["net.core.rmem_max"],
		IsFactory:         false,
		DropInContent:     string(dropInBytes),
		SysctlValues:      vals,
	}
	b, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(t.archivePath(id), b, 0o600); err != nil {
		return nil, err
	}
	return &ArchiveSummary{
		ID:                entry.ID,
		Name:              entry.Name,
		CreatedAt:         entry.CreatedAt,
		Role:              entry.Role,
		BWMbps:            entry.BWMbps,
		RTTMs:             entry.RTTMs,
		ShaperRateMbit:    entry.ShaperRateMbit,
		InitCWND:          entry.InitCWND,
		CongestionControl: entry.CongestionControl,
		RmemMax:           entry.RmemMax,
		IsFactory:         false,
		IsCurrent:         true,
	}, nil
}

// RestoreArchive restores a numbered archive (0000 delegates to Rollback).
func (t *Tuner) RestoreArchive(id string) (string, error) {
	id = sanitizeArchiveID(id)
	if id == "" {
		return "", errors.New("无效存档编号")
	}
	if id == factoryArchiveID {
		return t.RollbackWithOptions(false)
	}
	b, err := os.ReadFile(t.archivePath(id))
	if err != nil {
		return "", fmt.Errorf("未找到存档 %s", id)
	}
	var entry ArchiveEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		return "", fmt.Errorf("解析存档 %s 失败: %w", id, err)
	}

	// Restore sysctl drop-in or live params
	var out string
	if strings.TrimSpace(entry.DropInContent) != "" {
		if err := os.MkdirAll(filepath.Dir(t.dropInPath), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(t.dropInPath, []byte(entry.DropInContent), 0o644); err != nil {
			return "", err
		}
		if t.runApply != nil {
			out, err = t.runApply()
			if err != nil {
				return out, fmt.Errorf("重载 sysctl 失败: %w", err)
			}
		}
	} else if t.writeParam != nil {
		for k, v := range entry.SysctlValues {
			if v != "" {
				_ = t.writeParam(k, v)
			}
		}
	}

	if !t.dryRunSystem {
		// Restore shaper
		if entry.ShaperRateMbit > 0 {
			_, _ = t.Shape(entry.ShaperRateMbit)
		} else {
			_, _ = t.ShapeOff()
		}
		// Restore initcwnd
		if entry.InitCWND >= 16 {
			_ = applyInitCWND(entry.InitCWND, entry.InitCWND)
		} else {
			removeInitCWND()
		}
	}

	return fmt.Sprintf("已恢复存档 #%s (%s)\n%s", entry.ID, entry.Name, out), nil
}

// RenameArchive updates a user archive's display label (0000 is immutable).
func (t *Tuner) RenameArchive(id, newName string) error {
	id = sanitizeArchiveID(id)
	if id == "" || id == factoryArchiveID {
		return errors.New("0000 出厂存档受保护，不可重命名")
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return errors.New("存档名称不能为空")
	}
	if len(newName) > 64 {
		newName = newName[:64]
	}
	p := t.archivePath(id)
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("未找到存档 %s", id)
	}
	var entry ArchiveEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		return err
	}
	entry.Name = newName
	nb, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, nb, 0o600)
}

// DeleteArchive deletes a user archive (0000 is immutable).
func (t *Tuner) DeleteArchive(id string) error {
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
