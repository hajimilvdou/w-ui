package protocol

import (
	"errors"
	"strings"
)

// UpdateAsset 是发布清单中的单个更新包。
type UpdateAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// AgentUpdateRequest 只在省略 NodeIDs 时允许更新全部远端节点。
type AgentUpdateRequest struct {
	DownloadURL   string                 `json:"download_url"`
	SHA256        string                 `json:"sha256"`
	NodeIDs       []uint                 `json:"node_ids,omitzero"`
	TargetVersion string                 `json:"target_version,omitempty"`
	AgentAssets   map[string]UpdateAsset `json:"agent_assets,omitempty"`
}

// ParseAgentUpdateRequest 拒绝拼错、重复或为 null 的字段，防止误触发全量更新。
func ParseAgentUpdateRequest(raw []byte) (AgentUpdateRequest, error) {
	var req AgentUpdateRequest
	if err := readCommandFields(raw, map[string]any{
		"download_url": &req.DownloadURL, "sha256": &req.SHA256,
		"node_ids": &req.NodeIDs, "agent_assets": &req.AgentAssets, "target_version": &req.TargetVersion,
	}); err != nil {
		return AgentUpdateRequest{}, err
	}
	if len(req.AgentAssets) == 0 && strings.TrimSpace(req.DownloadURL) == "" {
		return AgentUpdateRequest{}, errors.New("请提供 Agent 下载地址或直接上传 w-ui-agent 二进制")
	}
	return req, nil
}

// AssetFor 优先匹配实时架构。清单缺少目标架构时禁止回退到其他架构的直链。
func (req AgentUpdateRequest) AssetFor(liveArch, storedArch string) (UpdateAsset, error) {
	asset := UpdateAsset{URL: req.DownloadURL, SHA256: req.SHA256}
	if len(req.AgentAssets) != 0 {
		arch := strings.TrimSpace(liveArch)
		if arch == "" {
			arch = strings.TrimSpace(storedArch)
		}
		arch = strings.ToLower(arch)
		switch arch {
		case "x86_64":
			arch = "amd64"
		case "aarch64":
			arch = "arm64"
		}
		asset = req.AgentAssets[arch]
	}
	asset.URL = strings.TrimSpace(asset.URL)
	if asset.URL == "" {
		return UpdateAsset{}, errors.New("未匹配到该节点架构的更新包")
	}
	digest, err := RequireSHA256(asset.SHA256)
	if err != nil {
		return UpdateAsset{}, err
	}
	asset.SHA256 = digest
	return asset, nil
}
