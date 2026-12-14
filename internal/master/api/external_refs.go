package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"w-ui/internal/master/sub"
)

// externalRefVersionUDP 标记该节点缓存已显式记录 DisableUDP 能力；仅低于该版本的历史缓存允许一次性 UDP 升级兼容匹配。
const externalRefVersionUDP = 2

func stampExternalRefVersion(nodes []sub.ProxyNodeIR) {
	for i := range nodes {
		nodes[i].RefVersion = externalRefVersionUDP
	}
}

func externalNodeKey(source uint, ref string) string {
	return fmt.Sprintf("ext:%d:%s", source, ref)
}

// --- 目录和订阅共用来源内的原名绑定。先恢复历史位置，再排除断链，最后才允许使用套餐别名 ---
func resolvedExternalNodes(source uint, raw string) ([]sub.ProxyNodeIR, error) {
	nodes, err := externalCatalogNodes(raw)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		nodes[i].NodeKey = externalNodeKey(source, nodes[i].CatalogRef)
	}
	return sub.ResolveDialers(nodes), nil
}

// --- 旧数据按原数组下标认领引用，首次刷新时随节点一起持久化 ---
func externalCatalogNodes(raw string) ([]sub.ProxyNodeIR, error) {
	var nodes []sub.ProxyNodeIR
	if err := json.Unmarshal([]byte(raw), &nodes); err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nodes, nil
	}
	legacy := nodes[0].CatalogRef == ""
	var seen map[string]bool
	if !legacy {
		seen = make(map[string]bool, len(nodes))
	}
	for i := range nodes {
		ref := nodes[i].CatalogRef
		if (ref == "") != legacy || seen[ref] {
			return nil, errors.New("外部节点引用缺失或重复")
		}
		if legacy {
			nodes[i].CatalogRef = strconv.Itoa(i)
		} else {
			seen[ref] = true
		}
	}
	return nodes, nil
}

// --- 只在内存中比较连接配置，忽略行号、显示名称和套餐属性 ---
// 连接配置包含凭据，摘要不写入目录、数据库或日志。
func externalIdentity(n sub.ProxyNodeIR) ([sha256.Size]byte, error) {
	// --- 前置关系按父节点的持久引用单独匹配，不能依赖可变的显示名称 ---
	n.ID, n.CatalogRef, n.Name, n.DialerProxy = "", "", "", ""
	n.Tags, n.Multiplier, n.IsExternal, n.RefVersion = nil, 0, false, 0
	data, err := json.Marshal(n)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func retainExternalRefs(previous string, next []sub.ProxyNodeIR) error {
	_, err := retainExternalRefsWithStats(previous, next)
	return err
}

// retainExternalRefsWithStats 延续未变节点的持久引用，并返回本次未能沿用的旧引用数量，便于同步接口向管理端暴露手选失效提示。
func retainExternalRefsWithStats(previous string, next []sub.ProxyNodeIR) (int, error) {
	old, err := externalCatalogNodes(previous)
	if err != nil {
		return 0, err
	}
	for i := range next {
		next[i].CatalogRef = ""
	}
	before, oldChildren := sub.DialerDependencies(old)
	queue, children := sub.DialerDependencies(next)
	if err := matchExternalSiblings(old, next, before, queue); err != nil {
		return 0, err
	}
	// --- 先匹配入口，再匹配同一入口的直接下游。入口更换后整条分支不继承旧引用 ---
	if len(children) > 0 {
		previousChildren := make(map[string][]int, len(oldChildren))
		for i, group := range oldChildren {
			previousChildren[old[i].CatalogRef] = group
		}
		for head := 0; head < len(queue); head++ {
			i := queue[head]
			group := children[i]
			if len(group) == 0 {
				continue
			}
			if err := matchExternalSiblings(old, next, previousChildren[next[i].CatalogRef], group); err != nil {
				return 0, err
			}
			queue = append(queue, group...)
		}
	}
	if len(queue) != len(next) {
		return 0, errors.New("外部节点前置关系无效")
	}
	kept := make(map[string]bool, len(next))
	for i := range next {
		if next[i].CatalogRef != "" {
			kept[next[i].CatalogRef] = true
		} else {
			// --- 新节点不复用任何历史位置，避免继承已删除节点的套餐 ---
			next[i].CatalogRef = "n" + rand.Text()
		}
		next[i].RefVersion = externalRefVersionUDP
	}
	invalidated := 0
	for i := range old {
		if old[i].CatalogRef != "" && !kept[old[i].CatalogRef] {
			invalidated++
		}
	}
	return invalidated, nil
}

func matchExternalSiblings(old, next []sub.ProxyNodeIR, before, after []int) error {
	if len(before) == 0 || len(after) == 0 {
		return nil
	}
	// --- 同时统计前后两侧忽略 DisableUDP 后的基础连接与“(基础连接, 名称)”出现次数 ---
	type baseNameKey struct {
		base [sha256.Size]byte
		name string
	}
	baseIdentity := func(n sub.ProxyNodeIR) ([sha256.Size]byte, error) {
		n.DisableUDP = false
		return externalIdentity(n)
	}
	beforeBaseCount := make(map[[sha256.Size]byte]int, len(before))
	beforeBaseNameCount := make(map[baseNameKey]int, len(before))
	for _, i := range before {
		baseKey, err := baseIdentity(old[i])
		if err != nil {
			return err
		}
		beforeBaseCount[baseKey]++
		beforeBaseNameCount[baseNameKey{base: baseKey, name: old[i].Name}]++
	}
	afterBaseCount := make(map[[sha256.Size]byte]int, len(after))
	afterBaseNameCount := make(map[baseNameKey]int, len(after))
	for _, i := range after {
		baseKey, err := baseIdentity(next[i])
		if err != nil {
			return err
		}
		afterBaseCount[baseKey]++
		afterBaseNameCount[baseNameKey{base: baseKey, name: next[i].Name}]++
	}
	claimedOld := make(map[int]bool, len(before))
	matchPass := func(ignoreUDPUpgrade bool) error {
		type group struct {
			baseKey       [sha256.Size]byte
			before, after []int
		}
		groups := make(map[[sha256.Size]byte]*group, len(before))
		for _, i := range before {
			if claimedOld[i] || (ignoreUDPUpgrade && (old[i].DisableUDP || old[i].RefVersion >= externalRefVersionUDP)) {
				continue
			}
			key, err := externalIdentity(old[i])
			if err != nil {
				return err
			}
			if groups[key] == nil {
				baseKey, err := baseIdentity(old[i])
				if err != nil {
					return err
				}
				groups[key] = &group{baseKey: baseKey}
			}
			groups[key].before = append(groups[key].before, i)
		}
		for _, i := range after {
			if next[i].CatalogRef != "" || (ignoreUDPUpgrade && !next[i].DisableUDP) {
				continue
			}
			cand := next[i]
			if ignoreUDPUpgrade {
				cand.DisableUDP = false
			}
			key, err := externalIdentity(cand)
			if err != nil {
				return err
			}
			if g := groups[key]; g != nil {
				g.after = append(g.after, i)
			}
		}
		for _, g := range groups {
			if len(g.after) == 0 {
				continue
			}
			if len(g.before) == 1 && len(g.after) == 1 && beforeBaseCount[g.baseKey] == 1 && afterBaseCount[g.baseKey] == 1 {
				next[g.after[0]].CatalogRef = old[g.before[0]].CatalogRef
				claimedOld[g.before[0]] = true
				continue
			}
			// --- 重复连接或同连接 UDP 分化/缩减时按名称核对：仅当同组同名条数与基础连接同名总数均未变化时稳定延续既有映射，数量变动或 UDP 歧义时拒绝猜测 ---
			beforeByName := make(map[string][]int, len(g.before))
			for _, i := range g.before {
				beforeByName[old[i].Name] = append(beforeByName[old[i].Name], i)
			}
			afterByName := make(map[string][]int, len(g.after))
			for _, i := range g.after {
				afterByName[next[i].Name] = append(afterByName[next[i].Name], i)
			}
			for name, afterList := range afterByName {
				beforeList := beforeByName[name]
				bn := baseNameKey{base: g.baseKey, name: name}
				if len(beforeList) > 0 && len(beforeList) == len(afterList) && beforeBaseNameCount[bn] == afterBaseNameCount[bn] {
					for k, afterIdx := range afterList {
						oldIdx := beforeList[k]
						next[afterIdx].CatalogRef = old[oldIdx].CatalogRef
						claimedOld[oldIdx] = true
					}
				}
			}
		}
		return nil
	}
	if err := matchPass(false); err != nil {
		return err
	}
	// --- 一次性升级兼容：仅对 RefVersion < 2（旧缓存未记录过 udp: false）且其余连接参数完全一致的节点延续原引用 ---
	return matchPass(true)
}
