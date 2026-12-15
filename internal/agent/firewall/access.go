package firewall

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"w-ui/internal/agent/checker"
	"w-ui/pkg/protocol"
	"w-ui/pkg/sysenv"
)

// Port 区分同号的 TCP、UDP 和地址族。跳跃端口在 PREROUTING 重定向，INPUT 只放行实际监听端口。
type Port struct {
	Number   int    `json:"port"`
	Protocol string `json:"protocol"`
	Family   int    `json:"family"`
}

func (p Port) String() string { return fmt.Sprintf("%d/%s IPv%d", p.Number, p.Protocol, p.Family) }

type rule struct {
	Port
	Backend string
	Zone    string
}

// Report 和配置回执分开，防火墙不可写不能伪装成代理配置未应用。
type Report struct {
	Backend string `json:"backend"`
	Managed []Port `json:"managed,omitempty"`
	Warning string `json:"warning,omitempty"`
}

// Access 只保存成功应用的监听集合，供重载和人工复查使用。
type Access struct {
	mu      sync.Mutex
	dir     string
	driver  *Manager
	inspect func() checker.EnvCheckResult
	want    []Port
	last    time.Time
	report  Report
}

// NewAccess 与跳跃端口共用命令执行器，规则记录独立。
func NewAccess(dir string, driver *Manager) *Access {
	return &Access{dir: dir, driver: driver, inspect: checker.InspectHostEnv}
}

// Desired 只接管已生效的对外监听，跳过绑定指定地址的私有入口。
func Desired(cfg *protocol.ConfigSyncPayload, custom map[string]protocol.CustomBrutalPort) []Port {
	if cfg == nil || !cfg.AutoFirewall || cfg.MonitorOnly {
		return nil
	}
	seen := map[Port]bool{}
	var ports []Port
	add := func(port int, proto string, family int) {
		p := Port{port, proto, family}
		if !seen[p] {
			ports = append(ports, p)
			seen[p] = true
		}
	}
	for _, in := range cfg.Inbounds {
		tcp, udp, addr := in.ListenerNetworks()
		v4, v6 := in.EntryIPMode.WildcardFamilies(addr)
		if v4 && tcp {
			add(in.ListenPort, "tcp", 4)
		}
		if v6 && tcp {
			add(in.ListenPort, "tcp", 6)
		}
		if v4 && udp {
			add(in.ListenPort, "udp", 4)
		}
		if v6 && udp {
			add(in.ListenPort, "udp", 6)
		}
	}
	extra := make([]int, 0, len(custom))
	for _, cp := range custom {
		extra = append(extra, cp.ListenPort)
	}
	slices.Sort(extra)
	for _, port := range extra {
		add(port, "tcp", 4)
		add(port, "tcp", 6)
	}
	return ports
}

// Sync 相同的用户策略更新不触发系统命令。
func (a *Access) Sync(want []Port) Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	if slices.Equal(a.want, want) && time.Since(a.last) < time.Minute && a.report.Warning == "" {
		return a.report
	}
	a.want = want
	return a.refresh()
}

// Check 在手动诊断或防火墙重载后核对实际规则。
func (a *Access) Check() Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refresh()
}

func (a *Access) refresh() Report {
	var r Report
	err := a.reconcile(&r)
	if err != nil {
		r.Warning = err.Error()
	}
	a.last = time.Now()
	a.report = r
	return r
}

// Cleanup 停机、异常退出后的启动以及卸载共用回收入口。
func Cleanup(dir string) error {
	m := NewManager()
	_, hopErr := m.SyncManaged(dir, nil)
	report := NewAccess(dir, m).Sync(nil)
	if report.Warning != "" {
		return errors.Join(hopErr, errors.New(report.Warning))
	}
	return hopErr
}

func (a *Access) persist(rules []rule) error {
	path := filepath.Join(a.dir, "firewall-ports.json")
	if len(rules) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return sysenv.WriteFileAtomic(path, data, 0600)
}

// --- 预写归属清单，回收时再次匹配完整规则。写入中断后也能重试 ---
func (a *Access) reconcile(report *Report) error {
	var old []rule
	raw, err := os.ReadFile(filepath.Join(a.dir, "firewall-ports.json"))
	if err == nil {
		if json.Unmarshal(raw, &old) != nil {
			return errors.New("端口记录损坏，未修改防火墙")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(a.want) == 0 && len(old) == 0 {
		return nil
	}
	// --- 服务可使用相对路径，卸载器传入规范路径，两者必须识别为同一实例 ---
	dir, err := filepath.Abs(a.dir)
	if err != nil {
		return err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	tag := fmt.Sprintf("wui-port-%x", sha256.Sum256([]byte(dir)))[:19]
	d := session{manager: a.driver, tag: tag, cache: map[string]string{}}
	var next, keep, add, remove []rule
	var issues []error
	owned := make(map[rule]bool, len(old))
	for _, r := range old {
		owned[r] = true
	}
	desired := make(map[rule]bool, len(a.want))
	if len(a.want) > 0 {
		env := a.inspect()
		report.Backend = env.FirewallBackend
		next, err = d.targets(env, a.want)
		if len(next) > 0 {
			report.Backend = next[0].Backend
		}
		if err != nil {
			issues = append(issues, err)
			// --- 识别失败时保留仍在使用的记录，停用的端口仍尝试回收 ---
			for _, r := range old {
				if slices.Contains(a.want, r.Port) {
					keep = append(keep, r)
					desired[r] = true
				}
			}
		}
	}
	for _, r := range next {
		desired[r] = true
		state, e := d.lookup(r, true)
		if e != nil {
			issues = append(issues, e)
			if owned[r] {
				keep = append(keep, r)
			}
			continue
		}
		switch state {
		case "":
			add = append(add, r)
		case "existing": // 既有放行规则不接管
		default:
			if owned[r] {
				keep = append(keep, r)
				report.Managed = append(report.Managed, r.Port)
			} else {
				issues = append(issues, fmt.Errorf("%s 已有同标记规则，未接管", r.Port))
			}
		}
	}
	for _, r := range old {
		if !desired[r] {
			remove = append(remove, r)
		}
	}
	if len(add) > 0 && len(issues) == 0 {
		pending := slices.Clone(old)
		for _, r := range add {
			if !owned[r] {
				pending = append(pending, r)
			}
		}
		if len(pending) > len(old) {
			if err := a.persist(pending); err != nil {
				return err
			}
		}
		done := 0
		for i, r := range add {
			done = i + 1
			if e := d.change(r, ""); e != nil {
				issues = append(issues, e)
				break
			}
		}
		clear(d.cache)
		clear(d.index)
		// --- 成功回执之外还要复读规则。并发重载或命令超时，回滚本批新增项 ---
		for _, r := range add[:done] {
			state, e := d.lookup(r, false)
			if e != nil || state == "" {
				issues = append(issues, fmt.Errorf("%s 放行结果未确认", r.Port))
				break
			}
		}
		if len(issues) > 0 {
			remove = append(remove, add[:done]...)
		} else {
			for _, r := range add {
				report.Managed = append(report.Managed, r.Port)
			}
			keep = append(keep, add...)
		}
	}
	for _, r := range remove {
		state, e := d.lookup(r, false)
		if e == nil && state != "" {
			e = d.change(r, state)
		}
		if e != nil {
			keep = append(keep, r)
			issues = append(issues, e)
		}
	}
	if !slices.Equal(keep, old) || len(remove) > 0 {
		issues = append(issues, a.persist(keep))
	}
	return errors.Join(issues...)
}
