package hub

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

// --- 一次下发只使用一个读快照。证书写入和授权计算留到事务结束后 ---
type nodeConfigSnapshot struct {
	node            store.Node
	probeEnabled    bool
	autoFirewall    bool
	probeInterval   string
	targets         []store.ProbeTarget
	inbounds        []store.Inbound
	users           []store.User
	entries         []store.ChainRoute
	lineUsed        map[uint]*protocol.LineUsage
	chains          []store.ChainRoute
	incoming        []store.ChainRoute
	local           map[uint]*store.Inbound
	landingNodes    map[uint]*store.Node
	landingInbounds map[uint]*store.Inbound
}

func (s *nodeConfigSnapshot) load(tx *gorm.DB, nodeID uint) error {
	if err := tx.First(&s.node, nodeID).Error; err != nil {
		return fmt.Errorf("load node %d: %w", nodeID, err)
	}
	// --- 设置缓存可能已推进到下一次提交，探针开关与测点必须从相同版本读取 ---
	var settings []store.SystemSetting
	if err := tx.Select("key", "value").Where("key IN ?", []string{store.SettingProbeEnabled, store.SettingProbeWSIntervalSec, store.SettingAutoFirewall}).Find(&settings).Error; err != nil {
		return fmt.Errorf("读取节点探针设置: %w", err)
	}
	s.autoFirewall = true
	for _, row := range settings {
		switch row.Key {
		case store.SettingAutoFirewall:
			s.autoFirewall = row.Value == "true"
		case store.SettingProbeEnabled:
			s.probeEnabled = strings.EqualFold(strings.TrimSpace(row.Value), "true")
		case store.SettingProbeWSIntervalSec:
			s.probeInterval = strings.TrimSpace(row.Value)
		}
	}
	if s.probeEnabled {
		if err := tx.Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&s.targets).Error; err != nil {
			return err
		}
	}
	if s.node.MonitorOnly {
		return nil
	}
	if err := tx.Where("node_id = ? AND enabled = ?", nodeID, true).Order("sort_order asc, id asc").Find(&s.inbounds).Error; err != nil {
		return err
	}
	if err := queryAuthorizedUsers(tx).Find(&s.users).Error; err != nil {
		return err
	}
	var err error
	s.entries, err = store.ChainEntries(tx)
	if err != nil {
		return err
	}
	s.lineUsed, err = store.NodeLineUsage(tx, nodeID, 0)
	if err != nil {
		return err
	}
	if err := tx.Where("transit_node_id = ? AND enabled = ?", nodeID, true).Find(&s.chains).Error; err != nil {
		return err
	}
	if err := tx.Select("chain_type", "delivery_mode", "landing_inbound_id").
		Where("landing_node_id = ? AND enabled = ?", nodeID, true).Find(&s.incoming).Error; err != nil {
		return fmt.Errorf("load incoming chains: %w", err)
	}
	if len(s.chains) == 0 {
		return nil
	}
	return s.loadLandings(tx)
}

// --- 仅批量读取有效中转入站引用的落地节点。同机链路共用本机入站，避免重复生成证书 ---
func (s *nodeConfigSnapshot) loadLandings(tx *gorm.DB) error {
	s.local = make(map[uint]*store.Inbound, len(s.inbounds))
	for i := range s.inbounds {
		s.local[s.inbounds[i].ID] = &s.inbounds[i]
	}
	nodeIDs := make(map[uint]struct{})
	inboundIDs := make(map[uint]struct{})
	s.landingNodes = make(map[uint]*store.Node)
	s.landingInbounds = make(map[uint]*store.Inbound)
	for _, ch := range s.chains {
		if strings.EqualFold(ch.DeliveryMode, "client_dialer") || s.local[ch.TransitInboundID] == nil {
			continue
		}
		if kind := strings.TrimSpace(ch.ChainType); kind != "" && !strings.EqualFold(kind, "node_to_node") {
			continue
		}
		if ch.LandingNodeID == s.node.ID {
			s.landingNodes[s.node.ID] = &s.node
			s.landingInbounds[ch.LandingInboundID] = s.local[ch.LandingInboundID]
			continue
		}
		if ch.LandingNodeID > 0 {
			nodeIDs[ch.LandingNodeID] = struct{}{}
		}
		if ch.LandingInboundID > 0 {
			inboundIDs[ch.LandingInboundID] = struct{}{}
		}
	}
	if len(nodeIDs) > 0 {
		var nodes []store.Node
		if err := tx.Select("id", "public_host", "public_ipv4", "public_ipv6", "secret").
			Where("id IN ?", slices.Collect(maps.Keys(nodeIDs))).Find(&nodes).Error; err != nil {
			return fmt.Errorf("load landing nodes: %w", err)
		}
		for i := range nodes {
			s.landingNodes[nodes[i].ID] = &nodes[i]
		}
	}
	if len(inboundIDs) > 0 {
		var rows []store.Inbound
		if err := tx.Select("id", "node_id", "enabled", "protocol", "listen_port", "tls_mode", "sni_or_domain", "settings_json").
			Where("id IN ?", slices.Collect(maps.Keys(inboundIDs))).Find(&rows).Error; err != nil {
			return fmt.Errorf("load landing inbounds: %w", err)
		}
		for i := range rows {
			s.landingInbounds[rows[i].ID] = &rows[i]
		}
	}
	return nil
}
