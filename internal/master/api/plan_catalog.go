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
	Key           string   `json:"key"`
	DialerKey     string   `json:"dialer_key,omitempty"`
	HiddenLanding bool     `json:"hidden_landing,omitempty"`
	Source        string   `json:"source"`
	Group         string   `json:"group"`
	Name          string   `json:"name"`
	Protocol      string   `json:"protocol"`
	ServerName    string   `json:"server_name"`
	Multiplier    float64  `json:"multiplier"`
	Tags          []string `json:"tags"`
}

// --- 套餐选择器仅展示链路摘要，不读取或返回出口凭据 ---
type planCatalogChain struct {
	ID               uint
	Name             string
	ChainType        string
	DeliveryMode     string
	TransitInboundID uint
	Enabled          bool
	HideLandingNode  bool `json:"-"`
	LandingInboundID uint `json:"-"`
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
			return tx.Model(&store.ChainRoute{}).Select("ID", "Name", "ChainType", "DeliveryMode",
				"Enabled", "TransitInboundID", "HideLandingNode", "LandingInboundID").Order("id asc").Find(&chains).Error
		})
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "读取套餐节点目录失败，请重试")
			return
		}
		items, err := planCatalogItems(nodes, inbounds, sources, chains)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "套餐节点目录数据异常，请检查节点和订阅配置")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nodes": items, "chains": chains})
	}
}

// --- 在读事务结束后解析订阅，避免大列表长时间占用数据库连接 ---
func planCatalogItems(nodes []store.Node, inbounds []store.Inbound, sources []store.ExternalSub, chains []planCatalogChain) ([]planCatalogItem, error) {
	// --- 同一个落地可被多条链引用，停用其中一条不能取消其他链的隐藏标记 ---
	hidden := make(map[uint]bool)
	for _, chain := range chains {
		if chain.Enabled && chain.HideLandingNode && chain.LandingInboundID != 0 {
			hidden[chain.LandingInboundID] = true
		}
	}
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
			HiddenLanding: hidden[inb.ID],
			Name:          inb.Name, Protocol: inb.Protocol, ServerName: srv.Name, Multiplier: srv.TrafficMultiplier, Tags: tags,
		})
	}
	for _, es := range sources {
		parsed, err := resolvedExternalNodes(es.ID, es.ParsedNodesJSON)
		if err != nil {
			return nil, err
		}
		var tags []string
		if err := json.Unmarshal([]byte(es.TagsJSON), &tags); err != nil {
			return nil, err
		}
		for _, pn := range parsed {
			if !sub.IsProxyProtocol(pn.Protocol) {
				continue
			}
			add(planCatalogItem{
				Key: pn.NodeKey, DialerKey: pn.DialerKey, Source: "ext", Group: "外链:" + es.Name,
				Name: pn.Name, Protocol: pn.Protocol, ServerName: es.Name, Multiplier: pn.Multiplier, Tags: tags,
			})
		}
	}
	return items, nil
}
