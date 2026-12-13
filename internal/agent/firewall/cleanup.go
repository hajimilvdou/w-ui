package firewall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// --- 标记只记录后端名，不保存转发目标。未使用跳跃端口的节点无需执行系统命令 ---
func markPath(dir, bin string) string {
	return filepath.Join(dir, "snapshot.json.porthop."+bin)
}

func hasMark(dir, bin string) (bool, error) {
	info, err := os.Lstat(markPath(dir, bin))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return false, fmt.Errorf("%s 跳跃端口清理标记异常", bin)
	}
	return true, nil
}

func markBackend(dir, bin string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	f, err := os.OpenFile(markPath(dir, bin), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		pending, checkErr := hasMark(dir, bin)
		if pending || checkErr != nil {
			return false, checkErr
		}
		return false, err
	}
	if err != nil {
		return false, err
	}
	return true, f.Close()
}

func removeMark(dir, bin string) error {
	return os.Remove(markPath(dir, bin))
}

func (m *Manager) clear(dir, bin string) error {
	if dir != "" {
		if pending, err := hasMark(dir, bin); err != nil || !pending {
			return err
		}
	}
	if _, err := m.lookPath(bin); err != nil {
		if dir == "" {
			return nil
		}
		return fmt.Errorf("%s 暂不可用，保留清理标记: %w", bin, err)
	}
	var err error
	if bin == "nft" {
		_, err = m.runCmd(BuildNftablesScript(nil), bin, "-f", "-")
	} else {
		err = m.clearIPTables(bin)
	}
	if err != nil {
		return fmt.Errorf("%s 清理跳跃端口失败: %w", bin, err)
	}
	if dir != "" {
		return removeMark(dir, bin)
	}
	return nil
}

// --- 仅撤销本项目创建的精确跳转与专用链。链已经消失时不重新创建 ---
func (m *Manager) clearIPTables(bin string) error {
	run := func(args ...string) (string, error) {
		return m.runCmd("", bin, append([]string{"-w", "-t", "nat"}, args...)...)
	}
	out, err := run("-S")
	if err != nil {
		return err
	}
	found := false
	for line := range strings.Lines(out) {
		switch strings.TrimSpace(line) {
		case "-N " + chain:
			found = true
		case "-A PREROUTING -j " + chain:
			if _, err := run("-D", "PREROUTING", "-j", chain); err != nil {
				return err
			}
		}
	}
	if !found {
		return nil
	}
	if _, err := run("-F", chain); err != nil {
		return err
	}
	_, err = run("-X", chain)
	return err
}
