package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

type planCatalogItem struct {
	Key        string   `json:"key"`
	Source     string   `json:"source"`
	Group      string   `json:"group"`
	Name       string   `json:"name"`
	Protocol   string   `json:"protocol"`
	ServerName string   `json:"server_name"`
	Multiplier float64  `json:"multiplier"`
	Tags       []string `json:"tags"`
}

// --- 套餐选择器仅展示链路摘要，不读取或返回出口凭据 ---
type planCatalogChain struct {
	ID           uint
	Name         string
	ChainType    string
	DeliveryMode string
}

func planCatalogHandler(st *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var nodes []store.Node
		var inbounds []store.Inbound
		var sources []store.ExternalSub
		var chains []planCatalogChain
		// --- 四张表取同一快照，任一查询失败都不能交付部分目录 ---
		err := st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Select("ID", "Name", "TrafficMultiplier").Find(&nodes).Error; err != nil {
				return err
			}
			if err := tx.Select("ID", "NodeID", "Name", "Protocol", "TagsJSON").Where("enabled = ?", true).
				Order("sort_order asc, id asc").Find(&inbounds).Error; err != nil {
				return err
			}
			if err := tx.Select("ID", "Name", "TagsJSON", "ParsedNodesJSON").Where("enabled = ?", true).
				Order("id asc").Find(&sources).Error; err != nil {
				return err
			}
			return tx.Model(&store.ChainRoute{}).Select("ID", "Name", "ChainType", "DeliveryMode").Order("id asc").Find(&chains).Error
		})
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "读取套餐节点目录失败，请重试")
			return
		}
		items, err := planCatalogItems(nodes, inbounds, sources)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "套餐节点目录数据异常，请检查节点和订阅配置")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodes": items, "chains": chains})
	}
}

// --- 在读事务结束后解析订阅，避免大列表长时间占用数据库连接 ---
func planCatalogItems(nodes []store.Node, inbounds []store.Inbound, sources []store.ExternalSub) ([]planCatalogItem, error) {
	nodeMap := make(map[uint]*store.Node, len(nodes))
	for i := range nodes {
		nodeMap[nodes[i].ID] = &nodes[i]
	}
	items := make([]planCatalogItem, 0, len(inbounds)+16)
	add := func(item planCatalogItem) {
		item.Protocol = strings.ToUpper(item.Protocol)
		// --- 自建服务器的 0 表示免费，外部节点缺省倍率仍按 1 展示 ---
		if item.Multiplier < 0 || (item.Source == "ext" && item.Multiplier == 0) {
			item.Multiplier = 1
		}
		items = append(items, item)
	}
	for _, inb := range inbounds {
		srv := nodeMap[inb.NodeID]
		if srv == nil {
			// --- 与订阅输出保持一致，孤立入站不能分配给套餐 ---
			continue
		}
		var tags []string
		if err := json.Unmarshal([]byte(inb.TagsJSON), &tags); err != nil {
			return nil, err
		}
		add(planCatalogItem{
			Key: fmt.Sprintf("inb:%d", inb.ID), Source: "self", Group: srv.Name,
			Name: inb.Name, Protocol: inb.Protocol, ServerName: srv.Name, Multiplier: srv.TrafficMultiplier, Tags: tags,
		})
	}
	for _, es := range sources {
		parsed, err := externalCatalogNodes(es.ParsedNodesJSON)
		if err != nil {
			return nil, err
		}
		var tags []string
		if err := json.Unmarshal([]byte(es.TagsJSON), &tags); err != nil {
			return nil, err
		}
		// --- 先按原位置恢复历史引用，再与订阅下发一样剔除失效的前置依赖 ---
		for _, pn := range sub.ResolveDialers(parsed) {
			add(planCatalogItem{
				Key: externalNodeKey(es.ID, pn.CatalogRef), Source: "ext", Group: "外链:" + es.Name,
				Name: pn.Name, Protocol: pn.Protocol, ServerName: es.Name, Multiplier: pn.Multiplier, Tags: tags,
			})
		}
	}
	return items, nil
}
