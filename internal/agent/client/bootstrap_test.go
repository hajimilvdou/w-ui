package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// --- 全程模拟主控响应，检查失败重试、成功清理和离线重启 ---
func TestOfflineBootstrapRegistration(t *testing.T) {
	dir := queueTestDir(t)
	path := filepath.Join(dir, bootstrapFileName)
	value := t.Name()
	save := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	calls := 0
	creds := nodeIdentityFixture(t)
	unavailable := errors.New("模拟注册失败")
	register := func(_ context.Context, endpoint, received string) (*AuthCredentials, error) {
		calls++
		if endpoint != creds.MasterWS || received != value {
			t.Fatal("注册请求不符")
		}
		if calls == 1 {
			return nil, unavailable
		}
		if calls > 2 {
			t.Fatal("重启后重复提交了一次性令牌")
		}
		return &creds, nil
	}
	load := func() (*AuthCredentials, error) {
		return loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, "", true, register)
	}
	if _, err := load(); !errors.Is(err, unavailable) {
		t.Fatalf("未上报注册失败: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("注册失败丢失重试文件")
	}
	for i := range 3 {
		if i == 2 {
			save()
		} // 模拟写入长期凭据后、删除令牌前退出
		got, err := load()
		if err != nil || got == nil || got.NodeID != creds.NodeID || !got.ScopedState {
			t.Fatalf("恢复节点凭据失败: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("凭据保存后未清理令牌")
		}
	}
}

func TestOfflineBootstrapGuards(t *testing.T) {
	dir := queueTestDir(t)
	path := filepath.Join(dir, bootstrapFileName)
	creds := nodeIdentityFixture(t)
	reject := func(plain string) {
		t.Helper()
		_, err := loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, plain, true, func(context.Context, string, string) (*AuthCredentials, error) {
			t.Fatal("异常输入不应发起注册")
			return nil, nil
		})
		if err == nil || strings.Contains(err.Error(), t.Name()) {
			t.Fatal("安装错误未上报或泄露了输入")
		}
	}
	reject("")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	reject("")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", t.Name() + "\nsecond", strings.Repeat("x", 4097)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		reject("")
	}
	if err := os.WriteFile(path, []byte(t.Name()), 0600); err != nil {
		t.Fatal(err)
	}
	reject(t.Name())
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		reject("")
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// --- 已登记的长期凭据写盘失败时，不宣称安装成功 ---
	if err := os.Mkdir(filepath.Join(dir, authFileName+".tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrRegisterAgent(t.Context(), dir, creds.MasterWS, "", true, func(context.Context, string, string) (*AuthCredentials, error) { return &creds, nil }); err == nil {
		t.Fatal("忽略了凭据写入失败")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("写盘失败提前删除了安装文件")
	}
}

func TestOfflineBootstrapManual(t *testing.T) {
	creds := nodeIdentityFixture(t)
	got, err := loadOrRegisterAgent(t.Context(), queueTestDir(t), creds.MasterWS, t.Name(), false, func(_ context.Context, _, value string) (*AuthCredentials, error) {
		if value != t.Name() {
			t.Fatal("原有手动注册参数丢失")
		}
		return &creds, nil
	})
	if err != nil || got == nil || !got.ScopedState {
		t.Fatalf("手动注册失败: %v", err)
	}
}
