package sysctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"w-ui/pkg/sysenv"
)

// --- 只接受面板管理的参数，先校验整个存档再触碰当前配置 ---
func (entry ArchiveEntry) validate() error {
	if len(entry.SysctlValues) == 0 && strings.TrimSpace(entry.DropInContent) == "" {
		return errors.New("存档中没有可恢复的参数")
	}
	if entry.IsFactory && (entry.DropInContent != "" || entry.Meta != nil) {
		return errors.New("出厂基线不能包含面板调优配置")
	}
	if entry.ShaperRateMbit < 0 || entry.ShaperRateMbit > 40000 || entry.InitCWND < 0 || (entry.InitRWND != nil && *entry.InitRWND < 0) {
		return errors.New("存档中的整形或路由参数无效")
	}
	for key, value := range entry.SysctlValues {
		if !slices.Contains(AllTunedKeys, key) || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n\x00") {
			return errors.New("存档中的内核参数无效")
		}
	}
	for _, raw := range strings.Split(entry.DropInContent, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || (!slices.Contains(AllTunedKeys, key) && key != "vm.swappiness") || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\x00") {
			return errors.New("存档中的持久化配置无效")
		}
	}
	return nil
}

func (t *Tuner) captureConfig() (ArchiveEntry, error) {
	entry := t.captureArchive()
	data, err := os.ReadFile(t.dropInPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return entry, err
	}
	entry.DropInContent = string(data)
	data, err = os.ReadFile(filepath.Join(t.backupDir, metaFileName))
	if err == nil {
		if err := json.Unmarshal(data, &entry.Meta); err != nil {
			return entry, fmt.Errorf("读取调优信息失败: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return entry, err
	}
	return entry, nil
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (t *Tuner) persistConfig(entry ArchiveEntry) error {
	if entry.DropInContent == "" {
		if err := removeIfPresent(t.dropInPath); err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(t.dropInPath), 0755); err != nil {
			return err
		}
		if err := sysenv.WriteFileAtomic(t.dropInPath, []byte(entry.DropInContent), 0644); err != nil {
			return err
		}
	}
	if entry.Meta == nil {
		return removeIfPresent(filepath.Join(t.backupDir, metaFileName))
	}
	return t.saveMeta(*entry.Meta)
}

func (t *Tuner) writeLive(values map[string]string) error {
	if t.writeParam == nil {
		return nil
	}
	var errs []error
	for _, key := range AllTunedKeys {
		if value := values[key]; value != "" {
			if t.readParam != nil && strings.TrimSpace(t.readParam(key)) == value {
				continue
			}
			if err := t.writeParam(key, value); err != nil {
				errs = append(errs, fmt.Errorf("恢复 %s 失败: %w", key, err))
			}
		}
	}
	return errors.Join(errs...)
}

// --- 路由和队列仅在真实节点应用，恢复失败时按变更前的记录补偿 ---
func (t *Tuner) restoreNetwork(entry ArchiveEntry) error {
	if entry.ShaperRateMbit > 0 {
		if _, err := t.shapeLocked(entry.ShaperRateMbit); err != nil {
			return err
		}
	} else if entry.IsFactory {
		removeQdiscSystemdUnit()
		clearRootQdisc(detectDefaultIface())
	} else if _, err := t.shapeOffLocked(); err != nil {
		return err
	}
	rwnd := entry.InitCWND
	if entry.InitRWND != nil {
		rwnd = *entry.InitRWND
	}
	if entry.InitCWND > 0 || rwnd > 0 {
		return applyInitCWND(entry.InitCWND, rwnd)
	}
	removeInitCWND()
	return nil
}

func (t *Tuner) undoConfig(before ArchiveEntry, cause error) error {
	return errors.Join(cause, t.persistConfig(before), t.writeLive(before.SysctlValues))
}

func (t *Tuner) restoreLocked(entry ArchiveEntry) (string, error) {
	before, err := t.captureConfig()
	if err != nil {
		return "", err
	}
	// --- 旧版存档没有保存独立的调优信息，从存档摘要恢复 ---
	if entry.Meta == nil && entry.DropInContent != "" {
		entry.Meta = &persistedMeta{Role: entry.Role, BWMbps: entry.BWMbps, RTTMs: entry.RTTMs, EnableInitCWND: entry.InitCWND > 0}
	}
	if err := t.persistConfig(entry); err != nil {
		return "", errors.Join(err, t.persistConfig(before))
	}
	var out string
	if entry.DropInContent != "" && t.runApply != nil {
		out, err = t.runApply()
		if err != nil {
			err = fmt.Errorf("重载存档配置失败: %w", err)
		}
	}
	if err == nil {
		err = t.writeLive(entry.SysctlValues)
		if err == nil && t.dryRunSystem && entry.IsFactory && t.runApply != nil {
			out, err = t.runApply()
		}
	}
	if err == nil && !t.dryRunSystem {
		if err = t.restoreNetwork(entry); err != nil {
			err = errors.Join(err, t.restoreNetwork(before))
		}
	}
	if err != nil {
		return out, t.undoConfig(before, err)
	}
	return out, nil
}

// RestoreArchive 在同一临界区完成存档读取、校验、应用和失败补偿。
func (t *Tuner) RestoreArchive(id string) (string, error) {
	id = sanitizeArchiveID(id)
	if id == "" {
		return "", errors.New("无效存档编号")
	}
	if id == factoryArchiveID {
		return t.RollbackWithOptions(false)
	}
	if err := t.lockManual(); err != nil {
		return "", err
	}
	defer t.opMu.Unlock()
	entry, err := t.readArchive(id)
	if err != nil {
		return "", fmt.Errorf("读取存档 %s 失败: %w", id, err)
	}
	out, err := t.restoreLocked(entry)
	if err != nil {
		return out, err
	}
	return fmt.Sprintf("已恢复存档 #%s (%s)\n%s", entry.ID, entry.Name, out), nil
}

// RollbackWithOptions 仅撤销面板管理的配置，保留管理员对系统主文件的后续修改。
func (t *Tuner) RollbackWithOptions(purgeSwap bool) (string, error) {
	if err := t.lockManual(); err != nil {
		return "", err
	}
	defer t.opMu.Unlock()
	entry, err := t.factoryBaseline()
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("缺少可用的出厂基线，已保留当前配置")
	}
	if err != nil {
		return "", err
	}
	out, err := t.restoreLocked(entry)
	if err == nil && purgeSwap && !t.dryRunSystem {
		t.purgeOwnedSwap()
	}
	return out, err
}
