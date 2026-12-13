package sysctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// --- 只使用临时文件和内存参数，禁止访问主机网络和内核 ---
func offlineArchiveTuner(t *testing.T) (*Tuner, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	values := map[string]string{"net.core.rmem_max": "4096", "net.core.wmem_max": "8192"}
	return &Tuner{
		backupDir: filepath.Join(dir, "backups"), sysctlConf: filepath.Join(dir, "system.conf"),
		dropInPath: filepath.Join(dir, "managed.conf"), dryRunSystem: true,
		readParam:  func(k string) string { return values[k] },
		writeParam: func(k, v string) error { values[k] = v; return nil },
		runApply:   func() (string, error) { return "ok", nil },
	}, values
}

func archiveFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertArchiveFile(t *testing.T, path, body string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != body {
		t.Fatalf("%s 内容不符 %q %v", filepath.Base(path), b, err)
	}
}

func TestOfflineArchiveConcurrentSave(t *testing.T) {
	tuner, _ := offlineArchiveTuner(t)
	var wg sync.WaitGroup
	const count = 12
	for i := range count {
		wg.Go(func() {
			if _, err := tuner.SaveArchive(fmt.Sprint(i), "proxy", 500, 150); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list := tuner.ListArchives()
	if len(list) != count+1 {
		t.Fatalf("预期 %d 个存档，实际 %d", count+1, len(list))
	}
	name := strings.Repeat("节", 65)
	if err := tuner.RenameArchive("1", name); err != nil {
		t.Fatal(err)
	}
	if tuner.ListArchives()[1].Name != strings.Repeat("节", 64) {
		t.Error("中文名称截断错误")
	}
}

func TestOfflineArchiveFailedRestore(t *testing.T) {
	tuner, values := offlineArchiveTuner(t)
	archiveFile(t, tuner.dropInPath, "net.core.rmem_max = 4096\n")
	if _, err := tuner.SaveArchive("test", "proxy", 500, 150); err != nil {
		t.Fatal(err)
	}
	prior := "net.core.rmem_max = 512\n"
	archiveFile(t, tuner.dropInPath, prior)
	values["net.core.rmem_max"] = "512"
	tuner.runApply = func() (string, error) {
		values["net.core.rmem_max"] = "4096"
		return "", errors.New("模拟重载失败")
	}
	if _, err := tuner.RestoreArchive("1"); err == nil {
		t.Fatal("恢复失败没有返回错误")
	}
	assertArchiveFile(t, tuner.dropInPath, prior)
	if values["net.core.rmem_max"] != "512" {
		t.Error("运行中的参数未恢复")
	}
}

func TestOfflineArchiveLiveOnly(t *testing.T) {
	tuner, values := offlineArchiveTuner(t)
	if _, err := tuner.SaveArchive("live", "proxy", 0, 0); err != nil {
		t.Fatal(err)
	}
	values["net.core.rmem_max"] = "128"
	values["net.core.wmem_max"] = "256"
	prior := "net.core.rmem_max = 128\n"
	archiveFile(t, tuner.dropInPath, prior)
	write := tuner.writeParam
	tuner.writeParam = func(k, v string) error {
		if k == "net.core.wmem_max" && v == "8192" {
			return errors.New("模拟写入失败")
		}
		return write(k, v)
	}
	if _, err := tuner.RestoreArchive("1"); err == nil {
		t.Fatal("部分写入失败仍报告成功")
	}
	if values["net.core.rmem_max"] != "128" {
		t.Fatal("未撤销部分改动")
	}
	assertArchiveFile(t, tuner.dropInPath, prior)
	tuner.writeParam = write
	if _, err := tuner.RestoreArchive("1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tuner.dropInPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("重启时会重新应用旧配置")
	}
}

func TestOfflineArchiveFactoryPreservesSystemFile(t *testing.T) {
	tuner, _ := offlineArchiveTuner(t)
	archiveFile(t, tuner.sysctlConf, "original")
	if _, err := tuner.Apply(); err != nil {
		t.Fatal(err)
	}
	archiveFile(t, tuner.sysctlConf, "admin changes")
	if _, err := tuner.RestoreArchive("0000"); err != nil {
		t.Fatal(err)
	}
	assertArchiveFile(t, tuner.sysctlConf, "admin changes")
}

func TestOfflineArchiveLegacyAndCorruption(t *testing.T) {
	tuner, values := offlineArchiveTuner(t)
	if err := os.MkdirAll(tuner.backupDir, 0750); err != nil {
		t.Fatal(err)
	}
	archiveFile(t, filepath.Join(tuner.backupDir, "sysctl_prev.json"), `{"net.core.rmem_max":"128"}`)
	if _, err := tuner.SaveArchive("legacy", "proxy", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := tuner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if values["net.core.rmem_max"] != "128" {
		t.Fatal("旧版出厂基线被当前值替换")
	}
	archiveFile(t, tuner.dropInPath, "preserve")
	for _, raw := range []string{
		`{"id":"0001","is_factory":true,"sysctl_values":{"net.core.rmem_max":"1024"}}`,
		`{"id":"0000","is_factory":true,"sysctl_values":{"unknown":"1"}}`,
		`{"id":"0000","is_factory":true}`,
		`{`,
	} {
		archiveFile(t, tuner.archivePath("0000"), raw)
		if _, err := tuner.Rollback(); err == nil {
			t.Fatal("损坏的基线被用于回滚")
		}
		if _, err := tuner.Apply(); err == nil {
			t.Fatal("损坏的基线未阻止继续调优")
		}
		assertArchiveFile(t, tuner.dropInPath, "preserve")
		assertArchiveFile(t, tuner.archivePath("0000"), raw)
	}
}

func TestOfflineArchiveMetaAndCurrent(t *testing.T) {
	tuner, values := offlineArchiveTuner(t)
	if _, _, err := tuner.Tune(TuneOptions{Role: "mixed", BWMbps: 600, RTTMs: 80, SaveName: "first"}); err != nil {
		t.Fatal(err)
	}
	values["net.core.wmem_max"] = "999"
	if tuner.ListArchives()[1].IsCurrent {
		t.Fatal("部分参数相同误判为已应用")
	}
	if _, _, err := tuner.Tune(TuneOptions{Role: "bulk", BWMbps: 300, RTTMs: 200}); err != nil {
		t.Fatal(err)
	}
	if _, err := tuner.RestoreArchive("1"); err != nil {
		t.Fatal(err)
	}
	st := tuner.Detect()
	if st.Derived.Role != "mixed" || st.Derived.BWMbps != 600 || st.Derived.RTTMs != 80 || !st.Archives[1].IsCurrent {
		t.Fatal("恢复后状态和存档不一致")
	}
}

func TestOfflineArchiveFailedRetune(t *testing.T) {
	tuner, _ := offlineArchiveTuner(t)
	archiveFile(t, tuner.dropInPath, "net.core.rmem_max = 512\n")
	tuner.runApply = func() (string, error) { return "", errors.New("模拟应用失败") }
	tuner.writeParam = func(string, string) error { return errors.New("模拟写入失败") }
	if _, err := tuner.Apply(); err == nil {
		t.Fatal("调优失败仍报告成功")
	}
	assertArchiveFile(t, tuner.dropInPath, "net.core.rmem_max = 512\n")
}
