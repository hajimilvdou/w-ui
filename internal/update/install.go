package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"w-ui/pkg/sysenv"
)

// --- 只保留一行版本信息，异常输出不应无限占用内存或回显到面板 ---
type versionOutput struct{ strings.Builder }

func (out *versionOutput) Write(p []byte) (int, error) {
	if len(p) > 4096-out.Len() {
		return 0, errors.New("版本输出过长")
	}
	return out.Builder.Write(p)
}

// CheckVersion 同时用于本机自检和主控核对节点回执，不回显未经校验的输出。
func CheckVersion(text, role, target string) (string, error) {
	text = strings.TrimSpace(text)
	fields := strings.Fields(text)
	if len(fields) < 2 || fields[0] != role || strings.ContainsAny(text, "\r\n") {
		return "", fmt.Errorf("版本信息与 %s 不匹配", role)
	}
	// --- 排序忽略构建信息，但安装必须匹配选定的构建，只兼容可选的 v 前缀 ---
	if target != "" && strings.TrimPrefix(fields[1], "v") != strings.TrimPrefix(target, "v") {
		return "", errors.New("更新包实际版本与清单不一致，已取消替换")
	}
	return text, nil
}

// Probe 只对已校验的候选文件授予执行权限，并检查程序角色和版本输出。
func (b Binary) Probe(ctx context.Context, role string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Chmod(b.Path, 0755); err != nil {
		return "", err
	}
	sysenv.RestoreSELinuxContext(b.Path)
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, b.Path, "--version")
	cmd.WaitDelay = time.Second
	var out versionOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s 版本自检失败: %w", role, err)
	}
	return CheckVersion(out.String(), role, b.targetVersion)
}

func regularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("程序或备份路径不是普通文件")
	}
	return nil
}

// Install 在最后一次取消检查后原子替换程序。回滚保留原备份，允许重复恢复。
func (b Binary) Install(ctx context.Context, execPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := regularFile(execPath); err != nil {
		return err
	}
	promote := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Rename(b.Path, execPath)
	}
	if b.rollback {
		if err := promote(); err != nil {
			return err
		}
	} else if err := withBackup(execPath, promote); err != nil {
		return err
	}
	sysenv.RestoreSELinuxContext(execPath)
	return nil
}

// --- 先保留旧备份，再发布当前程序副本。取消和替换失败都恢复操作前的备份状态 ---
func withBackup(execPath string, promote func() error) error {
	backup := execPath + ".bak"
	err := regularFile(backup)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	previous := ""
	if err == nil {
		dir, err := os.MkdirTemp(filepath.Dir(execPath), ".wui-backup-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(dir) }()
		previous = filepath.Join(dir, "previous")
		// --- 硬链接可避免多复制一整份旧程序，不支持时仍可使用同目录原子复制 ---
		if err := os.Link(backup, previous); err != nil {
			if err := sysenv.CopyFileAtomic(backup, previous, 0755); err != nil {
				return fmt.Errorf("保留旧备份失败: %w", err)
			}
		}
		defer func() {
			if previous != "" {
				_ = os.Remove(previous)
			}
		}()
	}
	if err := sysenv.CopyFileAtomic(execPath, backup, 0755); err != nil {
		return fmt.Errorf("备份当前程序失败: %w", err)
	}
	if err := promote(); err != nil {
		var restoreErr error
		if previous == "" {
			restoreErr = os.Remove(backup)
		} else {
			restoreErr = os.Rename(previous, backup)
			if restoreErr != nil {
				// --- 恢复本身失败时留下唯一的旧副本，禁止清理逻辑删除它 ---
				restoreErr = fmt.Errorf("旧备份保留在 %s: %w", previous, restoreErr)
				previous = ""
			}
		}
		if restoreErr != nil {
			return errors.Join(err, fmt.Errorf("恢复备份失败: %w", restoreErr))
		}
		return err
	}
	return nil
}
