package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAgentUpdateSelectionRoundTrip(t *testing.T) {
	for _, ids := range [][]uint{nil, {}, {1}} {
		raw, err := json.Marshal(AgentUpdateRequest{BinaryUpdate: BinaryUpdate{DownloadURL: "agent.invalid"}, NodeIDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		req, err := ParseAgentUpdateRequest(raw)
		if err != nil || (req.NodeIDs == nil) != (ids == nil) || len(req.NodeIDs) != len(ids) {
			t.Fatalf("重新编码改变了目标范围 %s, %v", raw, err)
		}
	}
}

func TestAgentUpdateAsset(t *testing.T) {
	digest := strings.Repeat("A", 64)
	raw := fmt.Sprintf(`{"download_url":"fallback","sha256":%q,"node_ids":[1],
 "agent_assets":{"arm64":{"url":" arm ","sha256":%q},"amd64":{"url":"amd","sha256":%q}}}`, digest, digest, digest)
	req, err := ParseAgentUpdateRequest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ live, stored, want string }{
		{"aarch64", "amd64", "arm"},
		{"x86_64", "arm64", "amd"},
		{" ", " ARM64 ", "arm"},
		{"amd64", "", "amd"},
	} {
		asset, err := req.AssetFor(tc.live, tc.stored)
		if err != nil || asset.DownloadURL != tc.want || asset.SHA256 != strings.ToLower(digest) {
			t.Fatalf("匹配架构 %v 失败 %v", tc, err)
		}
	}
	delete(req.AgentAssets, "amd64")
	if _, err := req.AssetFor("amd64", "arm64"); err == nil {
		t.Fatal("缺少架构时不应回退到直链")
	}
	req.AgentAssets = nil
	if asset, err := req.AssetFor("", ""); err != nil || asset.DownloadURL != "fallback" {
		t.Fatal("直链更新失败")
	}
	req.SHA256 = ""
	if _, err := req.AssetFor("", ""); err == nil {
		t.Fatal("缺少摘要应拒绝分发")
	}
}

func TestAgentTargetVersion(t *testing.T) {
	raw := fmt.Sprintf(`{"target_version":"v3.0.0","agent_assets":{"arm64":{"url":"agent.invalid","sha256":%q}}}`, strings.Repeat("a", 64))
	req, err := ParseAgentUpdateRequest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	command, err := req.AssetFor("aarch64", "")
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseBinaryUpdate(wire)
	if err != nil || parsed != command || parsed.TargetVersion != "v3.0.0" {
		t.Fatalf("分发时丢失目标版本 %v, %v", parsed, err)
	}
	for _, field := range []string{`null`, `""`, `" "`, `"v3.0.0","target_version":"v4.0.0"`} {
		raw := []byte(`{"download_url":"agent.invalid","target_version":` + field + "}")
		if _, err := ParseBinaryUpdate(raw); err == nil {
			t.Fatal("不应把无效版本降为手动更新")
		}
		if _, err := ParseAgentUpdateRequest(raw); err == nil {
			t.Fatal("不应分发无效版本")
		}
	}
}
