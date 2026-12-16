package firewall

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"w-ui/internal/agent/checker"
)

// --- 每轮只读取一次各链的状态，不执行 shell，不改全局策略或持久化文件 ---
type session struct {
	manager  *Manager
	tag      string
	cache    map[string]string
	index    map[string]map[string]string
	insertAt map[string]int
}

func (s *session) read(bin string, args ...string) (string, error) {
	key := bin + " " + strings.Join(args, " ")
	if text, ok := s.cache[key]; ok {
		return text, nil
	}
	text, err := s.manager.runCmd("", bin, args...)
	if err != nil {
		return "", fmt.Errorf("无法读取 %s，请检查服务状态和宿主机网络管理权限", bin)
	}
	s.cache[key] = text
	return text, nil
}

// --- nft 输出中的计数器和拒绝原因不改变匹配范围，只识别无条件或单端口拒绝。 ---
var nftDeny = regexp.MustCompile(`^((?:meta nfproto ipv[46] )?(?:tcp|udp) dport [0-9]+ )?(?:counter(?: packets [0-9]+ bytes [0-9]+)? )?(?:drop|reject(?: with .*)?)$`)

// --- 每条链只构建一次索引。查找归属优先于普通放行和拒绝规则 ---
func (s *session) listing(key, text string) map[string]string {
	if s.index == nil {
		s.index = make(map[string]map[string]string)
		s.insertAt = make(map[string]int)
	}
	if entries, ok := s.index[key]; ok {
		return entries
	}
	entries := map[string]string{}
	var position, terminal int
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		state := "owned"
		switch {
		case key == "nft":
			if expr, id, found := strings.Cut(line, "# handle "); found {
				line, state = strings.TrimSpace(expr), strings.TrimSpace(id)
				position, _ = strconv.Atoi(state)
			}
			if match := nftDeny.FindStringSubmatch(line); match != nil {
				if match[1] != "" {
					entries[match[1]+"drop"] = state
				} else if terminal == 0 {
					terminal = position
					if state == "owned" || position <= 0 {
						terminal = -1
					}
				}
			}
		case strings.HasPrefix(key, "firewalld:"):
			parts := strings.Fields(line)
			if len(parts) > 2 && strings.HasPrefix(parts[1], "priority=") {
				parts[1], parts[2] = parts[2], parts[1]
			}
			line = strings.Join(parts, " ")
		default:
			// --- 只把 INPUT 末尾无条件的默认拒绝视为链尾，保留前面所有定向限制。 ---
			if strings.HasPrefix(line, "-A INPUT ") {
				position++
				if terminal == 0 && (line == "-A INPUT -j DROP" || line == "-A INPUT -j REJECT" || strings.HasPrefix(line, "-A INPUT -j REJECT --reject-with ")) {
					terminal = position
				}
			}
			if prefix, _, ok := strings.Cut(line, " --reject-with "); ok && strings.HasSuffix(prefix, " -j REJECT") {
				entries[prefix] = state
			}
			line = strings.ReplaceAll(line, "\"", "")
		}
		if start := strings.Index(line, s.tag+"-"); start >= 0 {
			token := strings.Fields(line[start:])[0]
			entries[strings.TrimSuffix(token, "\"")] = state
		}
		entries[line] = state
	}
	if terminal != 0 && terminal != position {
		terminal = -1
	}
	s.insertAt[key] = terminal
	s.index[key] = entries
	return entries
}

var zonePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func (s *session) targets(env checker.EnvCheckResult, ports []Port) ([]rule, error) {
	if env.UFWActive && env.FirewalldActive {
		return nil, errors.New("检测到 UFW 和 firewalld 同时开启，请先确认由谁管理入站规则")
	}
	backend := env.FirewallBackend
	zone := ""
	switch backend {
	case "none":
		if env.Container {
			return nil, errors.New("容器内无法核对宿主机防火墙，请在宿主机确认网络权限和放行规则")
		}
		return nil, nil
	case "firewalld":
		zones, err := s.read("firewall-cmd", "--get-active-zones")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(zones, "\n") {
			if line == "" || strings.TrimSpace(line) != line {
				continue
			}
			if zone != "" || !zonePattern.MatchString(line) {
				return nil, errors.New("firewalld 有多个活动区域，请手动核对入口网卡")
			}
			zone = line
		}
		if zone == "" {
			return nil, errors.New("未识别到 firewalld 活动区域")
		}
	case "ufw":
		if !env.HasIPTables {
			return nil, errors.New("UFW 缺少 iptables 运行时接口")
		}
	case "nftables":
		rules, err := s.read("nft", "-a", "-n", "list", "ruleset")
		if err != nil {
			return nil, err
		}
		// --- 只处理能唯一确定的 inet filter input 链，不能通过独立 accept 链保证其他链放行 ---
		hooks := strings.Count(rules, "hook input ")
		if hooks == 0 && !env.HasIPTables {
			return nil, nil
		}
		if hooks == 0 || strings.Contains(rules, "table ip filter {") || strings.Contains(rules, "table ip6 filter {") {
			if !env.HasIPTables || strings.Contains(rules, "table inet filter {") {
				return nil, errors.New("检测到混合过滤链，请检查 nftables 与 iptables")
			}
			backend = "iptables"
		} else if hooks != 1 || !strings.Contains(rules, "table inet filter {") {
			return nil, errors.New("无法唯一识别 nftables 入站链，请手动核对规则")
		}
	case "iptables":
	default:
		return nil, errors.New("无法确认防火墙类型")
	}
	var out []rule
	for _, p := range ports {
		out = append(out, rule{p, backend, zone})
	}
	return out, nil
}

func (r rule) ipt() (string, string) {
	bin, chain := "iptables", "INPUT"
	if r.Family == 6 {
		bin = "ip6tables"
	}
	if r.Backend == "ufw" {
		chain = "ufw-user-input"
		if r.Family == 6 {
			chain = "ufw6-user-input"
		}
	}
	return bin, chain
}

func (s *session) rich(r rule) string {
	n, _ := strconv.ParseUint(s.tag[len(s.tag)-4:], 16, 16)
	return fmt.Sprintf(`rule family="ipv%d" priority="%d" port port="%d" protocol="%s" accept`, r.Family, 1000+n%31000, r.Number, r.Protocol)
}

func (s *session) marker(r rule) string {
	return fmt.Sprintf("%s-%d-%s-%d", s.tag, r.Family, r.Protocol, r.Number)
}

func (s *session) nftRule(r rule) string {
	return fmt.Sprintf(`meta nfproto ipv%d %s dport %d accept comment "%s"`, r.Family, r.Protocol, r.Number, s.marker(r))
}

// --- 复核和清理只认本实例完整规则。仅新增时检查现有放行和拒绝策略 ---
func (s *session) lookup(r rule, forAdd bool) (string, error) {
	if r.Number < 1 || r.Number > 65535 || (r.Protocol != "tcp" && r.Protocol != "udp") || (r.Family != 4 && r.Family != 6) {
		return "", errors.New("端口记录无效")
	}
	port := strconv.Itoa(r.Number)
	switch r.Backend {
	case "firewalld":
		if !zonePattern.MatchString(r.Zone) {
			return "", errors.New("firewalld 区域无效")
		}
		zone := "--zone=" + r.Zone
		text, err := s.read("firewall-cmd", zone, "--list-rich-rules")
		if err != nil {
			return "", err
		}
		if s.listing("firewalld:"+r.Zone, text)[s.rich(r)] != "" {
			return "owned", nil
		}
		if !forAdd {
			return "", nil
		}
		allowed, err := s.read("firewall-cmd", zone, "--list-ports")
		if err != nil {
			return "", err
		}
		if slices.Contains(strings.Fields(allowed), port+"/"+r.Protocol) {
			return "existing", nil
		}
	case "iptables", "ufw":
		bin, chain := r.ipt()
		text, err := s.read(bin, "-w", "2", "-S", chain)
		if err != nil {
			return "", err
		}
		prefix := fmt.Sprintf("-A %s -p %s -m %s --dport %s ", chain, r.Protocol, r.Protocol, port)
		entries := s.listing(bin+chain, text)
		if forAdd && (s.insertAt[bin+chain] < 0 || entries[prefix+"-j DROP"] != "" || entries[prefix+"-j REJECT"] != "") {
			return "", fmt.Errorf("%s 存在拒绝规则，请核对规则顺序", r.Port)
		}
		if entries[prefix+"-m comment --comment "+s.marker(r)+" -j ACCEPT"] != "" {
			return "owned", nil
		}
		if entries[s.marker(r)] != "" {
			return "", fmt.Errorf("%s 托管规则已被修改，请核对", r.Port)
		}
		if !forAdd {
			return "", nil
		}
		if entries[prefix+"-j ACCEPT"] != "" || entries[prefix+"-m comment --comment w-ui-master -j ACCEPT"] != "" || len(entries) == 1 && entries["-P INPUT ACCEPT"] != "" {
			return "existing", nil
		}
		if r.Backend == "ufw" && (entries["-A "+chain+" -j DROP"] != "" || entries["-A "+chain+" -j REJECT"] != "") {
			return "", fmt.Errorf("%s 存在显式拒绝规则，请手动核对", bin)
		}
	case "nftables":
		text, err := s.read("nft", "-a", "-n", "list", "chain", "inet", "filter", "input")
		if err != nil {
			return "", err
		}
		if forAdd && !strings.Contains(text, "hook input ") {
			return "", errors.New("nftables input 链未绑定入站钩子")
		}
		entries := s.listing("nft", text)
		match := r.Protocol + " dport " + port + " "
		family := fmt.Sprintf("meta nfproto ipv%d ", r.Family)
		if forAdd && (s.insertAt["nft"] < 0 || entries[match+"drop"] != "" || entries[family+match+"drop"] != "") {
			return "", fmt.Errorf("%s 存在拒绝规则，请核对规则顺序", r.Port)
		}
		if id := entries[s.nftRule(r)]; id != "" {
			if _, e := strconv.ParseUint(id, 10, 64); e != nil {
				return "", errors.New("无法识别 nftables 规则编号")
			}
			return id, nil
		}
		if entries[s.marker(r)] != "" {
			return "", fmt.Errorf("%s 托管规则已被修改，请核对", r.Port)
		}
		if !forAdd {
			return "", nil
		}
		accept := match + "accept"
		if entries[accept] != "" || entries[family+accept] != "" || entries[accept+` comment "w-ui-master"`] != "" {
			return "existing", nil
		}
	default:
		return "", errors.New("未知的防火墙记录")
	}
	return "", nil
}

// --- 按地址族复读确认。写入超时的那一条也可能已生效，交给调用者按完整标记回收。 ---
func (s *session) addBatch(batch []rule) ([]rule, error) {
	clear(s.cache)
	clear(s.index)
	for i, r := range batch {
		if err := s.change(r, ""); err != nil {
			return batch[:i+1], err
		}
	}
	for _, r := range batch {
		state, err := s.lookup(r, true)
		if err != nil {
			return batch, err
		}
		if state == "" || state == "existing" {
			return batch, fmt.Errorf("%s 放行结果未确认", r.Port)
		}
	}
	return batch, nil
}

func (s *session) change(r rule, state string) error {
	remove := state != ""
	var err error
	switch r.Backend {
	case "firewalld":
		op := "--add-rich-rule="
		if remove {
			op = "--remove-rich-rule="
		}
		_, err = s.manager.runCmd("", "firewall-cmd", "--zone="+r.Zone, op+s.rich(r))
	case "iptables", "ufw":
		bin, chain := r.ipt()
		args := []string{"-w", "2"}
		if remove {
			args = append(args, "-D", chain)
		} else if pos := s.insertAt[bin+chain]; pos > 0 {
			args = append(args, "-I", chain, strconv.Itoa(pos))
		} else {
			args = append(args, "-A", chain)
		}
		args = append(args, "-p", r.Protocol, "--dport", strconv.Itoa(r.Number), "-m", "comment", "--comment", s.marker(r), "-j", "ACCEPT")
		_, err = s.manager.runCmd("", bin, args...)
	case "nftables":
		if remove {
			_, err = s.manager.runCmd("", "nft", "delete", "rule", "inet", "filter", "input", "handle", state)
		} else if pos := s.insertAt["nft"]; pos > 0 {
			_, err = s.manager.runCmd("", "nft", "insert", "rule", "inet", "filter", "input", "position", strconv.Itoa(pos), s.nftRule(r))
		} else {
			_, err = s.manager.runCmd("", "nft", "add", "rule", "inet", "filter", "input", s.nftRule(r))
		}
	}
	if err != nil {
		return fmt.Errorf("%s %s 更新失败，请检查网络管理权限和入站链", r.Backend, r.Port)
	}
	return nil
}
