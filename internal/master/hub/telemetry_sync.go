package hub

import (
	"cmp"
	"context"
	"errors"
	"log"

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
	// --- 在同一次写入中判断是否仍为默认值，保留管理员手工填写的资料 ---
	if next.ipv4 != prev.ipv4 {
		const unset = "public_ipv4 IN ('', '127.0.0.1')"
		patch["public_ipv4"] = gorm.Expr("CASE WHEN "+unset+" THEN ? ELSE public_ipv4 END", next.ipv4)
		patch["has_ipv4"] = gorm.Expr("CASE WHEN " + unset + " THEN 1 ELSE has_ipv4 END")
	}
	if next.ipv6 != prev.ipv6 {
		const unset = "public_ipv6 IN ('', '::1')"
		patch["public_ipv6"] = gorm.Expr("CASE WHEN "+unset+" THEN ? ELSE public_ipv6 END", next.ipv6)
		patch["has_ipv6"] = gorm.Expr("CASE WHEN " + unset + " THEN 1 ELSE has_ipv6 END")
	}
	if next.region != prev.region {
		patch["region_code"] = gorm.Expr("CASE WHEN upper(trim(region_code)) IN ('', 'AUTO') THEN ? ELSE region_code END", next.region)
	}
	err := h.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 等待写库期间可能有新的连接接管节点。
		if !h.isCurrentAgent(ac) {
			return errAgentRetired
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
	} else if !errors.Is(err, errAgentRetired) && ctx.Err() == nil {
		log.Printf("[hub] 节点 %d 资料写入失败，下一帧重试: %v", ac.nodeID, err)
	}
}
