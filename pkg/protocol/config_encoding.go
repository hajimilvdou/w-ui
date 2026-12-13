package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
)

// ProxyConfigHash 只计算影响代理内核的字段，编码失败时返回空串，禁用缓存命中。
func (cfg *ConfigSyncPayload) ProxyConfigHash() string {
	if cfg == nil {
		return ""
	}
	proxyOnly := ConfigSyncPayload{
		MonitorOnly:    cfg.MonitorOnly,
		Inbounds:       slices.Clone(cfg.Inbounds),
		ChainOutbounds: cfg.ChainOutbounds,
		Users:          cfg.Users,
		BlockedUsers:   cfg.BlockedUsers,
	}
	// --- 先编码代理字段，再按入站顺序追加定长摘要。磁盘展开后的名单也能命中同一摘要 ---
	for i := range proxyOnly.Inbounds {
		proxyOnly.Inbounds[i].UserIDs = nil
	}
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(proxyOnly.WithQuotaGroups()); err != nil {
		return ""
	}
	// --- 切片地址只用于本次查重。nil 全员使用零值，显式空名单按 [] 编码 ---
	cache := make(map[inboundListKey][sha256.Size]byte)
	listHash := sha256.New()
	encoder := json.NewEncoder(listHash)
	for _, spec := range cfg.Inbounds {
		var sum [sha256.Size]byte
		if ids := spec.UserIDs; ids != nil {
			key := listKey(ids)
			var ok bool
			if sum, ok = cache[key]; !ok {
				listHash.Reset()
				if err := encoder.Encode(ids); err != nil {
					return ""
				}
				listHash.Sum(sum[:0])
				cache[key] = sum
			}
		}
		h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// WriteSnapshot 将每个入站的完整授权名单写入离线快照，兼容不认识入站分组的节点。
func (cfg ConfigSyncPayload) WriteSnapshot(w io.Writer) error {
	return json.NewEncoder(w).Encode(cfg.WithQuotaGroups())
}
