package hub

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net/netip"
	"strings"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
)

type nodeMetadata struct {
	os, arch, kernel, cpu, virtualization string
	ipv4, ipv6, region                    string
}

type nodeMetadataSync struct {
	observed nodeMetadata
	saved    nodeMetadata
}

// --- 注册和遥测只补齐空地址或默认回环占位值，不覆盖管理员配置 ---
func fillReportedAddresses(node *store.Node, patch map[string]any, ipv4, ipv6 string) {
	if node.PublicIPv4 == "" || node.PublicIPv4 == netip.AddrFrom4([4]byte{127, 0, 0, 1}).String() {
		if ip, err := netip.ParseAddr(strings.TrimSpace(ipv4)); err == nil && ip.Is4() && ip.IsGlobalUnicast() {
			patch["public_ipv4"], patch["has_ipv4"] = ip.String(), true
		}
	}
	if node.PublicIPv6 == "" || node.PublicIPv6 == "::1" {
		if ip, err := netip.ParseAddr(strings.TrimSpace(ipv6)); err == nil && ip.Is6() && !ip.Is4In6() && ip.Zone() == "" && ip.IsGlobalUnicast() {
			patch["public_ipv6"], patch["has_ipv6"] = ip.String(), true
		}
	}
}

// syncNodeMetadata 由连接的读循环调用。只在提交成功后推进快照，失败留到下一帧重试。
func (h *Hub) syncNodeMetadata(ctx context.Context, ac *agentConn, tp protocol.TelemetryPushPayload) {
	state := &ac.metadata
	// --- 地址和地区通常每次连接只上报一次 ---
	next := nodeMetadata{
		os: tp.OS, arch: tp.Arch, kernel: tp.Kernel,
		cpu: tp.CPUModel, virtualization: tp.Virtualization,
		ipv4:   cmp.Or(tp.PublicIPv4, state.observed.ipv4),
		ipv6:   cmp.Or(tp.PublicIPv6, state.observed.ipv6),
		region: cmp.Or(normalizeCountryCode(tp.CountryCode), state.observed.region),
	}
	state.observed = next
	prev := state.saved
	if next == prev {
		return
	}

	patch := make(map[string]any)
	if next.os != prev.os {
		patch["os_info"] = next.os
	}
	if next.arch != prev.arch {
		patch["arch"] = next.arch
	}
	if next.kernel != prev.kernel {
		patch["kernel_version"] = next.kernel
	}
	if next.cpu != prev.cpu {
		patch["cpu_model"] = next.cpu
	}
	if next.virtualization != prev.virtualization {
		patch["virtualization"] = next.virtualization
	}
	var syncIDs []uint
	if next.region != prev.region {
		patch["region_code"] = gorm.Expr("CASE WHEN upper(trim(region_code)) IN ('', 'AUTO') THEN ? ELSE region_code END", next.region)
	}
	err := h.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 等待写库期间可能有新的连接接管节点。
		if !h.isCurrentAgent(ac) {
			return errAgentRetired
		}
		if next.ipv4 != prev.ipv4 || next.ipv6 != prev.ipv6 {
			var node store.Node
			if err := tx.Select("id, public_host, public_ipv4, public_ipv6").First(&node, ac.nodeID).Error; err != nil {
				return err
			}
			// --- 另一地址族发生变化时，不用旧观测值填回管理员刚清空的地址 ---
			var ipv4, ipv6 string
			if next.ipv4 != prev.ipv4 {
				ipv4 = next.ipv4
			}
			if next.ipv6 != prev.ipv6 {
				ipv6 = next.ipv6
			}
			fillReportedAddresses(&node, patch, ipv4, ipv6)
			var err error
			syncIDs, err = node.BumpAddressTransits(tx, patch, false)
			if err != nil {
				return err
			}
		}
		if len(patch) == 0 {
			return nil
		}
		result := tx.Model(&store.Node{}).Where("id = ?", ac.nodeID).Updates(patch)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	if err == nil {
		state.saved = next
		h.PushNodeConfigsAsync(syncIDs)
	} else if !errors.Is(err, errAgentRetired) && ctx.Err() == nil {
		log.Printf("[hub] 节点 %d 资料写入失败，下一帧重试: %v", ac.nodeID, err)
	}
}
