package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"
)

const firewallDefaultMigrated = "auto_firewall_default_on_migrated"

// --- 旧库缺项由默认设置补齐。仅在原策略未开启时通知跟随者重载。 ---
func migrateFirewallDefault(tx *gorm.DB, hasPolicy bool) error {
	if hasPolicy {
		result := tx.Model(&SystemSetting{}).Where("key = ? AND value = ?", SettingAutoFirewall, "false").Update("value", "true")
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
	}
	_, err := BumpFirewallFollowers(tx)
	return err
}

// BumpFirewallFollowers 只更新跟随全局端口策略的业务服务器，在设置事务中调用。
func BumpFirewallFollowers(tx *gorm.DB) ([]uint, error) {
	var ids []uint
	followers := tx.Model(&Node{}).Where("firewall_mode = ? AND monitor_only = ?", "", false).Session(&gorm.Session{})
	if err := followers.Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return nil, err
	}
	return ids, followers.Update("config_version", gorm.Expr("config_version + 1")).Error
}

// ManagesPorts 合并全局和单机设置，监控节点不需要公网入口。
func (node Node) ManagesPorts(global bool) bool {
	return !node.MonitorOnly && (node.FirewallMode == "on" || (node.FirewallMode == "" && global))
}

// LandingHost 返回服务端链路实际使用的落地地址，优先级与下发配置一致。
func (node *Node) LandingHost() string {
	return cmp.Or(strings.TrimSpace(node.PublicHost), strings.TrimSpace(node.PublicIPv4), strings.TrimSpace(node.PublicIPv6))
}

// --- 服务端链路才会在中转配置中保存落地地址、证书指纹和桥接凭据 ---
func collectTransits(query *gorm.DB, affected map[uint]struct{}) error {
	var nodes []uint
	err := query.Table("chain_routes AS route").
		Joins("JOIN inbounds AS entry ON entry.id = route.transit_inbound_id AND entry.node_id = route.transit_node_id").
		Joins("JOIN inbounds AS landing ON landing.id = route.landing_inbound_id AND landing.node_id = route.landing_node_id").
		Where("route.enabled = ? AND entry.enabled = ? AND landing.enabled = ?", true, true, true).
		Where("LOWER(route.delivery_mode) <> ? AND LOWER(TRIM(route.chain_type)) IN ?", "client_dialer", []string{"", "node_to_node"}).
		Distinct().Pluck("route.transit_node_id", &nodes).Error
	if err != nil {
		return err
	}
	for _, id := range nodes {
		affected[id] = struct{}{}
	}
	return nil
}

// AddLandingTransits 把引用指定落地入站的中转服务器合并到本次更新集合。
func AddLandingTransits(tx *gorm.DB, affected map[uint]struct{}, landingIDs []uint) error {
	for batch := range slices.Chunk(landingIDs, 500) {
		if err := collectTransits(tx.Where("route.landing_inbound_id IN ?", batch), affected); err != nil {
			return err
		}
	}
	return nil
}

// LandingTransits 在当前写事务中查找依赖整台落地服务器的中转节点。
func LandingTransits(tx *gorm.DB, nodeID uint) (map[uint]struct{}, error) {
	affected := make(map[uint]struct{})
	err := collectTransits(tx.Where("route.landing_node_id = ?", nodeID), affected)
	return affected, err
}

// BumpAddressTransits 仅在生效地址改变时更新中转版本，同机链路与本机配置更新去重。
func (node Node) BumpAddressTransits(tx *gorm.DB, patch map[string]any, updatingSelf bool) ([]uint, error) {
	before := node.LandingHost()
	if value, ok := patch["public_host"].(string); ok {
		node.PublicHost = value
	}
	if value, ok := patch["public_ipv4"].(string); ok {
		node.PublicIPv4 = value
	}
	if value, ok := patch["public_ipv6"].(string); ok {
		node.PublicIPv6 = value
	}
	if before == node.LandingHost() {
		return nil, nil
	}
	affected, err := LandingTransits(tx, node.ID)
	if err != nil {
		return nil, err
	}
	if updatingSelf {
		delete(affected, node.ID)
	}
	return BumpNodeVersions(tx, affected)
}

// BumpNodeVersions 在业务写事务内递增去重后的配置版本，返回提交后需同步的节点。
func BumpNodeVersions(tx *gorm.DB, nodeIDs map[uint]struct{}) ([]uint, error) {
	ids := make([]uint, 0, len(nodeIDs))
	for id := range nodeIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.Sort(ids)
	result := tx.Model(&Node{}).Where("id IN ?", ids).
		Update("config_version", gorm.Expr("config_version + 1"))
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected != int64(len(ids)) {
		// --- 删除旧记录时允许原服务器已不存在，仍在库的服务器必须全部更新 ---
		var present []uint
		if err := tx.Model(&Node{}).Where("id IN ?", ids).Order("id").Pluck("id", &present).Error; err != nil {
			return nil, err
		}
		if result.RowsAffected != int64(len(present)) {
			return nil, fmt.Errorf("配置版本仅更新 %d/%d 台服务器", result.RowsAffected, len(present))
		}
		return present, nil
	}
	return ids, nil
}
