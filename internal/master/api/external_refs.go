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

func externalNodeKey(source uint, ref string) string {
	return fmt.Sprintf("ext:%d:%s", source, ref)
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
	n.ID, n.CatalogRef, n.Name = "", "", ""
	n.Tags, n.Multiplier, n.IsExternal = nil, 0, false
	data, err := json.Marshal(n)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func retainExternalRefs(previous string, next []sub.ProxyNodeIR) error {
	old, err := externalCatalogNodes(previous)
	if err != nil {
		return err
	}
	type group struct {
		before, after []int
	}
	groups := make(map[[sha256.Size]byte]*group, len(old))
	for i, n := range old {
		key, err := externalIdentity(n)
		if err != nil {
			return err
		}
		if groups[key] == nil {
			groups[key] = &group{}
		}
		groups[key].before = append(groups[key].before, i)
	}
	for i, n := range next {
		next[i].CatalogRef = ""
		key, err := externalIdentity(n)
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
		if len(g.before) == 1 && len(g.after) == 1 {
			next[g.after[0]].CatalogRef = old[g.before[0]].CatalogRef
			continue
		}
		// --- 重复连接按同名逐个匹配，每个历史引用最多认领一次 ---
		refs := make(map[string][]string, len(g.before))
		for _, i := range g.before {
			n := old[i]
			refs[n.Name] = append(refs[n.Name], n.CatalogRef)
		}
		for _, i := range g.after {
			name := next[i].Name
			if list := refs[name]; len(list) > 0 {
				next[i].CatalogRef = list[0]
				refs[name] = list[1:]
			}
		}
	}
	for i := range next {
		if next[i].CatalogRef == "" {
			// --- 新节点不复用任何历史位置，避免继承已删除节点的套餐 ---
			next[i].CatalogRef = "n" + rand.Text()
		}
	}
	return nil
}
