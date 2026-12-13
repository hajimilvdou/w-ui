package firewall

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// --- 所有命令均为内存模拟。重建管理器只共享临时目录和模拟后端 ---
type fakeFirewall struct {
	bins    []string
	calls   []string
	listing string
	fail    string
	failure error
}

func (f *fakeFirewall) manager() *Manager {
	return NewManagerWithExec(func(bin string) (string, error) {
		if !slices.Contains(f.bins, bin) {
			return "", os.ErrNotExist
		}
		return bin, nil
	}, func(stdin, bin string, args ...string) (string, error) {
		call := bin + " " + strings.Join(args, " ")
		if bin == "nft" && stdin == BuildNftablesScript(nil) {
			call += " clear"
		}
		f.calls = append(f.calls, call)
		if f.fail != "" && strings.Contains(call, f.fail) {
			return "", f.failure
		}
		if strings.HasSuffix(call, " -S") {
			return f.listing, nil
		}
		return "", nil
	})
}

func TestManagedHopRestart(t *testing.T) {
	dir := t.TempDir()
	f := &fakeFirewall{bins: []string{"iptables", "ip6tables"}}
	if _, err := f.manager().SyncManaged(dir, nil); err != nil || len(f.calls) != 0 {
		t.Fatalf("空目录不应触发任何命令: %v %v", f.calls, err)
	}
	rules := []HopRule{{StartPort: 20000, EndPort: 20010, ListenPort: 8443, EnableIPv6: true}}
	f.fail, f.failure = "ip6tables -w -t nat -A "+chain, errors.New("模拟部分写入失败")
	if _, err := f.manager().SyncManaged(dir, rules); !errors.Is(err, f.failure) {
		t.Fatal("遗漏部分写入错误")
	}
	// --- 删除重复跳转，只允许处理项目专用链。两个地址族各自确认清理结果 ---
	f.listing = "-N OTHER\n-N " + chain + "\n-A PREROUTING -j OTHER\n" + strings.Repeat("-A PREROUTING -j "+chain+"\n", 2)
	f.calls = nil
	f.fail, f.failure = "ip6tables -w -t nat -F", errors.New("模拟清理失败")
	if _, err := f.manager().SyncManaged(dir, nil); !errors.Is(err, f.failure) {
		t.Fatal("遗漏清理错误")
	}
	for _, bin := range f.bins {
		pending, err := hasMark(dir, bin)
		if err != nil || pending != (bin == "ip6tables") {
			t.Fatalf("%s 清理标记不符: %v %v", bin, pending, err)
		}
	}
	const ip4 = "iptables -w -t nat "
	const ip6 = "ip6tables -w -t nat "
	const detach = "-D PREROUTING -j " + chain
	want := []string{ip4 + "-S", ip4 + detach, ip4 + detach, ip4 + "-F " + chain, ip4 + "-X " + chain,
		ip6 + "-S", ip6 + detach, ip6 + detach, ip6 + "-F " + chain}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("清理范围异常: %v", f.calls)
	}
	f.bins, f.calls = nil, nil
	if _, err := f.manager().SyncManaged(dir, nil); err == nil {
		t.Fatal("缺少后端时误报成功")
	}
	f.bins, f.listing = []string{"ip6tables"}, "-N OTHER\n"
	for range 2 {
		if _, err := f.manager().SyncManaged(dir, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(f.calls, []string{ip6 + "-S"}) {
		t.Fatalf("重试不应重建链或重复清理: %v", f.calls)
	}
}

func TestManagedHopBackendChange(t *testing.T) {
	dir := t.TempDir()
	f := &fakeFirewall{bins: []string{"nft", "iptables"}, fail: "nft", failure: errors.New("模拟原子提交失败")}
	rules := []HopRule{{StartPort: 20000, EndPort: 20010, ListenPort: 8443}}
	if backend, err := f.manager().SyncManaged(dir, rules); err != nil || backend != "iptables" {
		t.Fatalf("首次回退失败: %s %v", backend, err)
	}
	f.fail, f.calls = "", nil
	if backend, err := f.manager().SyncManaged(dir, rules); err != nil || backend != "nftables" ||
		!slices.Equal(f.calls, []string{"nft -f -", "iptables -w -t nat -S"}) {
		t.Fatalf("切换时遗漏旧后端: %s %v %v", backend, f.calls, err)
	}
	f.fail, f.calls = "nft", nil
	if _, err := f.manager().SyncManaged(dir, rules); !errors.Is(err, f.failure) || len(f.calls) != 1 {
		t.Fatal("已有规则更新失败时不应叠加其他后端")
	}
	f.fail, f.calls = "", nil
	if _, err := f.manager().SyncManaged(dir, nil); err != nil || !slices.Equal(f.calls, []string{"nft -f - clear"}) {
		t.Fatalf("未清理原有规则: %v %v", f.calls, err)
	}

	f.fail, f.failure, f.calls = "nft", context.DeadlineExceeded, nil
	if _, err := f.manager().SyncManaged(dir, rules); !errors.Is(err, f.failure) || len(f.calls) != 1 {
		t.Fatal("提交超时时不应假定旧表为空")
	}
	if pending, err := hasMark(dir, "nft"); err != nil || !pending {
		t.Fatal("超时丢失清理标记")
	}
}

type missingJump struct{}

func (missingJump) Error() string { return "模拟未匹配" }
func (missingJump) ExitCode() int { return 1 }

func TestManagedHopCheckTimeout(t *testing.T) {
	dir := t.TempDir()
	f := &fakeFirewall{bins: []string{"iptables"}, fail: "-C PREROUTING", failure: context.DeadlineExceeded}
	rules := []HopRule{{StartPort: 20000, EndPort: 20010, ListenPort: 8443}}
	if _, err := f.manager().SyncManaged(dir, rules); !errors.Is(err, f.failure) || len(f.calls) != 3 {
		t.Fatalf("检查超时后不应追加: %v %v", f.calls, err)
	}
	f.calls, f.failure = nil, missingJump{}
	if _, err := f.manager().SyncManaged(dir, rules); err != nil || !slices.Contains(f.calls, "iptables -w -t nat -A PREROUTING -j "+chain) {
		t.Fatalf("明确未匹配时应恢复跳转: %v %v", f.calls, err)
	}
}

func TestManagedHopInvalidMarker(t *testing.T) {
	dir := t.TempDir()
	path := markPath(dir, "nft")
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeFirewall{bins: []string{"nft"}}
	for _, rules := range [][]HopRule{nil, {{StartPort: 20000, EndPort: 20010, ListenPort: 8443}}} {
		if _, err := f.manager().SyncManaged(dir, rules); err == nil || len(f.calls) != 0 {
			t.Fatal("异常标记不应触发系统操作")
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "existing" {
		t.Fatal("改写了非标记文件")
	}
}
