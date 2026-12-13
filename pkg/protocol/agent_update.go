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

// BinaryUpdate 将单个下载地址、摘要和可选目标版本一起交给更新程序。
type BinaryUpdate struct {
	DownloadURL   string `json:"download_url"`
	SHA256        string `json:"sha256"`
	TargetVersion string `json:"target_version,omitempty"`
}

func (req *BinaryUpdate) parse(raw []byte, fields map[string]any) error {
	var target *string
	fields["download_url"] = &req.DownloadURL
	fields["sha256"] = &req.SHA256
	fields["target_version"] = &target
	if err := readCommandFields(raw, fields); err != nil {
		return err
	}
	req.DownloadURL = strings.TrimSpace(req.DownloadURL)
	if target != nil {
		req.TargetVersion = strings.TrimSpace(*target)
		if req.TargetVersion == "" {
			return errors.New("指定的更新版本不能为空")
		}
	}
	return nil
}

// ParseBinaryUpdate 校验主控直链请求和节点自更新命令，拒绝重复或无效的版本字段。
func ParseBinaryUpdate(raw []byte) (BinaryUpdate, error) {
	var req BinaryUpdate
	if err := req.parse(raw, make(map[string]any)); err != nil {
		return BinaryUpdate{}, err
	}
	if req.DownloadURL == "" {
		return BinaryUpdate{}, errors.New("请提供更新包下载地址")
	}
	return req, nil
}

// AgentUpdateRequest 只在省略 NodeIDs 时允许更新全部远端节点。
type AgentUpdateRequest struct {
	BinaryUpdate
	NodeIDs     []uint                 `json:"node_ids,omitzero"`
	AgentAssets map[string]UpdateAsset `json:"agent_assets,omitempty"`
}

// ParseAgentUpdateRequest 拒绝拼错、重复或为 null 的字段，防止误触发全量更新。
func ParseAgentUpdateRequest(raw []byte) (AgentUpdateRequest, error) {
	var req AgentUpdateRequest
	if err := req.parse(raw, map[string]any{
		"node_ids": &req.NodeIDs, "agent_assets": &req.AgentAssets,
	}); err != nil {
		return AgentUpdateRequest{}, err
	}
	if len(req.AgentAssets) == 0 && req.DownloadURL == "" {
		return AgentUpdateRequest{}, errors.New("请提供 Agent 下载地址或直接上传 w-ui-agent 二进制")
	}
	return req, nil
}

// AssetFor 优先匹配实时架构。清单缺少目标架构时禁止回退到其他架构的直链。
func (req AgentUpdateRequest) AssetFor(liveArch, storedArch string) (BinaryUpdate, error) {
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
		return BinaryUpdate{}, errors.New("未匹配到该节点架构的更新包")
	}
	digest, err := RequireSHA256(asset.SHA256)
	if err != nil {
		return BinaryUpdate{}, err
	}
	return BinaryUpdate{DownloadURL: asset.URL, SHA256: digest, TargetVersion: req.TargetVersion}, nil
}
