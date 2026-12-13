package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/pkg/protocol"
	"w-ui/pkg/version"
)

type releaseDocument struct {
	Version     string                          `json:"version"`
	Changelog   string                          `json:"changelog"`
	PublishedAt string                          `json:"published_at"`
	Assets      map[string]protocol.UpdateAsset `json:"assets"`
}

type releaseCheck struct {
	Current     string                          `json:"current_version"`
	Latest      string                          `json:"latest_version"`
	Status      string                          `json:"version_status"`
	HasUpdate   bool                            `json:"has_update"`
	Changelog   string                          `json:"changelog"`
	PublishedAt string                          `json:"published_at"`
	ReleaseURL  string                          `json:"release_url,omitempty"`
	Repo        string                          `json:"repo,omitempty"`
	Source      string                          `json:"source"`
	Arch        string                          `json:"arch"`
	DownloadURL string                          `json:"download_url"`
	SHA256      string                          `json:"sha256"`
	AgentURL    string                          `json:"agent_download_url"`
	AgentSHA    string                          `json:"agent_sha256"`
	AgentAssets map[string]protocol.UpdateAsset `json:"agent_assets"`
	AgentIDs    []uint                          `json:"agent_update_ids"`
}

// --- 节点版本与主控独立比较，防止主控升级后遗漏旧节点或让新版节点降级 ---
func (c *releaseCheck) selectAgents(nodes []updateNode, live map[uint]hub.AgentVersionState) {
	req := protocol.AgentUpdateRequest{AgentAssets: c.AgentAssets}
	for _, n := range nodes {
		state := live[n.ID]
		if n.IsStandalone || !state.Online || version.ReleaseStatus(state.Version, c.Latest) != "newer" {
			continue
		}
		if _, err := req.AssetFor(state.Arch, n.Arch); err == nil {
			c.AgentIDs = append(c.AgentIDs, n.ID)
		}
	}
}

func validReleaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return raw
}

func (doc releaseDocument) asset(key string) protocol.UpdateAsset {
	asset := doc.Assets[key]
	asset.URL = validReleaseURL(asset.URL)
	if asset.URL == "" {
		return protocol.UpdateAsset{}
	}
	asset.SHA256, _ = protocol.RequireSHA256(asset.SHA256)
	return asset
}

func (doc releaseDocument) result(arch string) (*releaseCheck, error) {
	tag := strings.TrimSpace(doc.Version)
	if tag == "" {
		return nil, errors.New("更新清单缺少版本号")
	}
	status := version.ReleaseStatus(version.Version, tag)
	master := doc.asset(arch)
	if master.URL == "" {
		master = doc.asset("master-" + arch)
	}
	agent := doc.asset("agent-" + arch)
	assets := make(map[string]protocol.UpdateAsset, 2)
	for _, cpu := range []string{"amd64", "arm64"} {
		asset := doc.asset("agent-linux-" + cpu)
		if asset.URL != "" {
			assets[cpu] = asset
		}
	}
	return &releaseCheck{
		Current: version.Version, Latest: tag, Status: status, HasUpdate: status == "newer",
		Changelog: doc.Changelog, PublishedAt: doc.PublishedAt, Arch: arch, Source: "manifest",
		DownloadURL: master.URL, SHA256: master.SHA256, AgentURL: agent.URL, AgentSHA: agent.SHA256,
		AgentAssets: assets, AgentIDs: []uint{},
	}, nil
}

func readReleaseJSON(r io.Reader, dst any) error {
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, dst) != nil {
		return errors.New("更新清单格式错误或超过 2 MiB")
	}
	return nil
}

func fetchRelease(ctx context.Context, client *http.Client, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("更新地址格式错误")
	}
	req.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("更新源请求失败，请检查地址和网络")
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("更新源返回 HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func checkRemoteRelease(ctx context.Context, repo, manifestURL string) (*releaseCheck, error) {
	arch := runtime.GOOS + "-" + runtime.GOARCH
	client := &http.Client{Timeout: 12 * time.Second}
	src := manifestURL
	if manifestURL == "" {
		repo = strings.Trim(repo, "/")
		if !validGitHubRepoRe.MatchString(repo) {
			return nil, errors.New("GitHub 仓库格式无效")
		}
		src = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	}
	body, err := fetchRelease(ctx, client, src)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	var doc releaseDocument
	if manifestURL != "" {
		if err := readReleaseJSON(body, &doc); err != nil {
			return nil, err
		}
		return doc.result(arch)
	}
	var gh struct {
		TagName     string `json:"tag_name"`
		Body        string `json:"body"`
		PublishedAt string `json:"published_at"`
		HTMLURL     string `json:"html_url"`
		Assets      []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := readReleaseJSON(body, &gh); err != nil {
		return nil, err
	}
	// --- 仅使用发布脚本生成的完整文件名，附件顺序和相似文件名不能改变架构选择 ---
	names := make(map[string]string, len(gh.Assets))
	var sumsURL string
	for _, asset := range gh.Assets {
		if _, exists := names[asset.Name]; exists {
			return nil, errors.New("发布清单含重复文件名")
		}
		names[asset.Name] = asset.URL
		if strings.EqualFold(asset.Name, "SHA256SUMS") || (sumsURL == "" && strings.EqualFold(asset.Name, "SHA256SUMS.txt")) {
			sumsURL = asset.URL
		}
	}
	sums := fetchReleaseSums(ctx, client, sumsURL)
	doc = releaseDocument{Version: gh.TagName, Changelog: gh.Body, PublishedAt: gh.PublishedAt, Assets: make(map[string]protocol.UpdateAsset)}
	for _, key := range []string{"master-" + arch, "agent-linux-amd64", "agent-linux-arm64"} {
		name := "w-ui-" + key
		doc.Assets[key] = protocol.UpdateAsset{URL: names[name], SHA256: sums[name]}
	}
	out, err := doc.result(arch)
	if err != nil {
		return nil, err
	}
	out.Source, out.Repo, out.ReleaseURL = "github", repo, validReleaseURL(gh.HTMLURL)
	return out, nil
}

// --- 无法完整读取摘要时仍可查看发布信息，禁止用截断的清单启用一键更新 ---
func fetchReleaseSums(ctx context.Context, client *http.Client, src string) map[string]string {
	if src == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	body, err := fetchRelease(ctx, client, src)
	if err != nil {
		return nil
	}
	defer func() { _ = body.Close() }()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(data) > limit {
		return nil
	}
	return parseSHA256Sums(string(data))
}

func parseSHA256Sums(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		digest, _ := protocol.RequireSHA256(fields[0])
		if _, ok := out[name]; ok {
			digest = ""
		}
		out[name] = digest
	}
	return out
}
