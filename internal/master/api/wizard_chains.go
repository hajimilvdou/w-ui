package api

import (
	"fmt"
	"net/http"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 向导的多个入站共用同一出口，整组保存后再通知两端同步 ---
func createWizardChains(deps AdminDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		routes, err := readWizardChains(r)
		if err != nil {
			writeChainError(w, err)
			return
		}
		var syncIDs []uint
		err = deps.Store.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var changed []store.ChainRoute
			for i := range routes {
				ch := &routes[i]
				// --- 重试时只认完全一致的已保存路由，绝不覆盖同名的其他配置 ---
				var saved store.ChainRoute
				if err := tx.Where("name = ?", ch.Name).Limit(1).Find(&saved).Error; err != nil {
					return err
				}
				if saved.ID != 0 {
					ch.ID, ch.CreatedAt, ch.UpdatedAt = saved.ID, saved.CreatedAt, saved.UpdatedAt
					if *ch != saved {
						return fmt.Errorf("%w：同名链路配置不一致，请先核对", errInvalidChain)
					}
				}
				if err := validateChainEndpoints(tx, *ch); err != nil {
					return err
				}
				if saved.ID == 0 {
					if err := createWithOverrides(tx, ch, nil); err != nil {
						return err
					}
					changed = append(changed, *ch)
				}
			}
			if len(changed) == 0 {
				return nil
			}
			var err error
			syncIDs, err = bumpChainVersions(tx, changed...)
			return err
		})
		if err != nil {
			writeChainError(w, err)
			return
		}
		if len(syncIDs) > 0 {
			deps.Hub.PushNodeConfigsAsync(syncIDs)
		}
		ids := make([]uint, len(routes))
		for i, route := range routes {
			ids[i] = route.ID
		}
		writeJSON(w, http.StatusOK, map[string][]uint{"ids": ids})
	}
}

// --- 入口编号和名称逐项提供，其他字段沿用单条链路的校验与规范化 ---
func readWizardChains(r *http.Request) ([]store.ChainRoute, error) {
	values, err := readEditFields(r)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", errInvalidChain, err)
	}
	var entries []struct {
		Name             string
		TransitInboundID uint
	}
	if _, err := decodeEditValues(values, map[string]any{"Entries": &entries}); err != nil ||
		len(entries) == 0 || len(entries) > 8 || values["name"] != nil || values["transitinboundid"] != nil {
		return nil, fmt.Errorf("%w：请提供 1 到 8 个向导入口及对应链路名称", errInvalidChain)
	}
	routes := make([]store.ChainRoute, len(entries))
	seen := make(map[uint]bool, len(entries))
	for i, entry := range entries {
		ch := store.ChainRoute{Name: entry.Name, TransitInboundID: entry.TransitInboundID, Enabled: true}
		if err := applyChainFields(&ch, values); err != nil {
			return nil, err
		}
		if seen[ch.TransitInboundID] || !ch.Enabled || ch.DeliveryMode != "server_xray" {
			return nil, fmt.Errorf("%w：每个入口只能绑定一条启用的服务端链路", errInvalidChain)
		}
		seen[ch.TransitInboundID] = true
		routes[i] = ch
	}
	return routes, nil
}
