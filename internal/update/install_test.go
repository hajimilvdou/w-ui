package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"w-ui/internal/testutil"
)

const (
	oldBinary     = "\x7fELFold"
	runningBinary = "\x7fELFcurrent"
	nextBinary    = "\x7fELFnext"
)

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("文件 %s 应为 %q，实际 %q, %v", filepath.Base(path), want, got, err)
	}
}

func checkCount(t *testing.T, dir string, want int) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != want {
		t.Fatalf("目录应有 %d 项，实际 %v, %v", want, files, err)
	}
}

// --- 仅操作临时文件，不启动候选程序或系统工具 ---
func TestInstallAndRestore(t *testing.T) {
	dir := testutil.TempDir(t)
	t.Setenv("PATH", dir)
	execPath := filepath.Join(dir, "panel")
	backup := execPath + ".bak"
	writeFixture(t, execPath, runningBinary)
	writeFixture(t, backup, oldBinary)
	for _, suffix := range []string{".new", ".restore"} {
		writeFixture(t, execPath+suffix, "keep")
	}
	b, err := Stage(t.Context(), dir, strings.NewReader(nextBinary), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(t.Context(), execPath); err != nil {
		t.Fatal(err)
	}
	checkFile(t, execPath, nextBinary)
	checkFile(t, backup, runningBinary)
	checkCount(t, dir, 4)
	restore, err := StageRollback(t.Context(), execPath)
	if err != nil {
		t.Fatal(err)
	}
	// --- 即使备份路径的内容变化，也只发布之前取出的同一份副本 ---
	writeFixture(t, backup, oldBinary)
	if err := restore.Install(t.Context(), execPath); err != nil {
		t.Fatal(err)
	}
	checkFile(t, execPath, runningBinary)
	checkFile(t, backup, oldBinary)
	checkFile(t, execPath+".new", "keep")
	checkFile(t, execPath+".restore", "keep")
	checkCount(t, dir, 4)
}

func TestBackupFailureRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous bool
		mode     string
	}{
		{"first failure", false, "rename"},
		{"previous failure", true, "rename"},
		{"first cancelled", false, "cancel"},
		{"previous cancelled", true, "cancel"},
		{"copy failed", true, "copy"},
		{"restore failed", true, "restore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testutil.TempDir(t)
			execPath := filepath.Join(dir, "agent")
			backup := execPath + ".bak"
			if tc.mode != "copy" {
				writeFixture(t, execPath, runningBinary)
			}
			if tc.previous {
				writeFixture(t, backup, oldBinary)
			}
			called := false
			err := withBackup(execPath, func() error {
				called = true
				checkFile(t, backup, runningBinary)
				switch tc.mode {
				case "cancel":
					return context.Canceled
				case "restore":
					if err := os.Remove(backup); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(backup, 0700); err != nil {
						t.Fatal(err)
					}
				}
				return os.Rename(filepath.Join(dir, "missing"), execPath)
			})
			if err == nil || called != (tc.mode != "copy") {
				t.Fatalf("替换调用状态不符 %v, %v", called, err)
			}
			if tc.mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("取消错误丢失")
			}
			if tc.mode == "copy" {
				checkFile(t, backup, oldBinary)
				checkCount(t, dir, 1)
				return
			}
			checkFile(t, execPath, runningBinary)
			if tc.mode == "restore" {
				files, globErr := filepath.Glob(filepath.Join(dir, ".wui-backup-*", "previous"))
				if globErr != nil || len(files) != 1 || !strings.Contains(err.Error(), files[0]) {
					t.Fatalf("未保留旧备份恢复路径 %v, %v", files, err)
				}
				checkFile(t, files[0], oldBinary)
			} else if tc.previous {
				checkFile(t, backup, oldBinary)
				checkCount(t, dir, 2)
			} else {
				checkCount(t, dir, 1)
			}
		})
	}
}

func TestInvalidBackupAndCancellation(t *testing.T) {
	dir := testutil.TempDir(t)
	program := filepath.Join(dir, "panel")
	writeFixture(t, program, runningBinary)
	if err := os.Mkdir(program+".bak", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := StageRollback(t.Context(), program); err == nil {
		t.Fatal("不能回滚目录")
	}
	if err := withBackup(program, func() error { t.Fatal("备份异常不应替换"); return nil }); err == nil {
		t.Fatal("备份目录未被拒绝")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (Binary{}).Install(ctx, program); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	checkFile(t, program, runningBinary)
	checkCount(t, dir, 2)
}

func TestVersionOutput(t *testing.T) {
	const role = "w-ui-agent"
	for _, out := range []string{"w-ui-master v1", "not-w-ui-agent v1", "w-ui-agent", "w-ui-agent v1\nerror"} {
		if _, err := CheckVersion(out, role, ""); err == nil {
			t.Fatal("错误角色或输出不应通过自检")
		}
	}
	if got, err := CheckVersion(role+" v1 (test)\n", role, ""); got != role+" v1 (test)" || err != nil {
		t.Fatal("未识别正确版本")
	}
	var out versionOutput
	if _, err := out.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte("x")); err == nil {
		t.Fatal("未限制版本输出")
	}
}
