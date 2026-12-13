package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/pkg/protocol"
	"w-ui/pkg/sysenv"
	"w-ui/pkg/version"
)

var validGitHubRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// AgentBinaryHost stores a temporary uploaded w-ui-agent binary for Master-proxied Agent hot updates.
type AgentBinaryHost struct {
	mu      sync.RWMutex
	token   string
	path    string
	sha256  string
	expires time.Time
}

var hostedAgentBin = &AgentBinaryHost{}

// ServeHostedAgentBinary serves GET /ws/agent/update-bin?token=... for remote Agents pulling updates from Master.
func ServeHostedAgentBinary(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.URL.Query().Get("token"))
	hostedAgentBin.mu.RLock()
	valid := tok != "" && tok == hostedAgentBin.token && time.Now().Before(hostedAgentBin.expires) && hostedAgentBin.path != ""
	p := hostedAgentBin.path
	hostedAgentBin.mu.RUnlock()
	if !valid {
		gateway.Silent404(w)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
}

func registerUpdaterAndCertRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub
	instanceID := uuid.NewString()
	var updateOpMu sync.Mutex
	restartPending := false // 由 updateOpMu 保护。

	beginUpdate := func(w http.ResponseWriter) (func(), bool) {
		if !updateOpMu.TryLock() {
			writeErr(w, http.StatusConflict, "已有升级或回滚任务正在进行中")
			return nil, false
		}
		if restartPending {
			updateOpMu.Unlock()
			writeErr(w, http.StatusConflict, "Master 正在重启，请稍后再试")
			return nil, false
		}
		var once sync.Once
		return func() { once.Do(updateOpMu.Unlock) }, true
	}

	finishMasterSwap := func(execPath string, unlock func()) bool {
		restarting := deps.RequestHotRestart != nil
		restartPending = restarting
		unlock()

		if restarting {
			time.AfterFunc(350*time.Millisecond, func() {
				deps.RequestHotRestart(execPath)
			})
		}
		return restarting
	}

	// ---- Plan Node & Chain Catalog (for 6-section Plan Editor) ----
	pr.Get("/api/plans/catalog", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var nodes []store.Node
		_ = st.DB().WithContext(ctx).Order("id asc").Find(&nodes).Error
		nodeMap := make(map[uint]store.Node, len(nodes))
		for _, n := range nodes {
			nodeMap[n.ID] = n
		}

		var inbs []store.Inbound
		_ = st.DB().WithContext(ctx).Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&inbs).Error

		type catalogItem struct {
			Key        string   `json:"key"`
			Source     string   `json:"source"` // self | ext
			Group      string   `json:"group"`
			Name       string   `json:"name"`
			Protocol   string   `json:"protocol"`
			ServerName string   `json:"server_name"`
			Multiplier float64  `json:"multiplier"`
			Tags       []string `json:"tags"`
		}
		items := make([]catalogItem, 0, len(inbs)+16)
		for _, inb := range inbs {
			srv := nodeMap[inb.NodeID]
			var tags []string
			_ = json.Unmarshal([]byte(inb.TagsJSON), &tags)
			mult := srv.TrafficMultiplier
			if mult <= 0 {
				mult = 1.0
			}
			items = append(items, catalogItem{
				Key:        fmt.Sprintf("inb:%d", inb.ID),
				Source:     "self",
				Group:      srv.Name,
				Name:       inb.Name,
				Protocol:   strings.ToUpper(inb.Protocol),
				ServerName: srv.Name,
				Multiplier: mult,
				Tags:       tags,
			})
		}

		var extSubs []store.ExternalSub
		if err := st.ReadDB().WithContext(ctx).Select("ID", "Name", "TagsJSON", "ParsedNodesJSON").
			Where("enabled = ?", true).Order("id asc").Find(&extSubs).Error; err != nil {
			writeErr(w, http.StatusServiceUnavailable, "读取外部节点目录失败")
			return
		}
		for _, es := range extSubs {
			parsed, err := externalCatalogNodes(es.ParsedNodesJSON)
			if err != nil {
				writeErr(w, http.StatusServiceUnavailable, "外部节点目录数据异常")
				return
			}
			var tags []string
			_ = json.Unmarshal([]byte(es.TagsJSON), &tags)
			for _, pn := range parsed {
				mult := pn.Multiplier
				if mult <= 0 {
					mult = 1.0
				}
				items = append(items, catalogItem{
					Key:        externalNodeKey(es.ID, pn.CatalogRef),
					Source:     "ext",
					Group:      "外链:" + es.Name,
					Name:       pn.Name,
					Protocol:   strings.ToUpper(pn.Protocol),
					ServerName: es.Name,
					Multiplier: mult,
					Tags:       tags,
				})
			}
		}

		var chains []store.ChainRoute
		_ = st.DB().WithContext(ctx).Order("id asc").Find(&chains).Error

		writeJSON(w, http.StatusOK, map[string]any{
			"nodes":  items,
			"chains": chains,
		})
	})

	// ---- System Online Hot Update (Master + Agent) ----
	pr.Get("/api/system/version", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		execPath, _ := os.Executable()
		if realPath, err := filepath.EvalSymlinks(execPath); err == nil {
			execPath = realPath
		}
		_, bakErr := os.Stat(execPath + ".bak")

		const defaultUpdateRepo = "hajimilvdou/w-ui"
		var nodes []struct {
			ID           uint
			Name         string
			Arch         string
			IsStandalone bool
		}
		if err := st.ReadDB().WithContext(ctx).Model(&store.Node{}).
			Select("id", "name", "arch", "is_standalone").Order("id asc").Find(&nodes).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取节点版本信息失败")
			return
		}

		live := h.LiveAgentVersions()
		agents := make([]map[string]any, 0, len(nodes))
		for _, node := range nodes {
			state := live[node.ID]
			arch := strings.TrimSpace(state.Arch)
			if arch == "" {
				arch = strings.TrimSpace(node.Arch)
			}
			agents = append(agents, map[string]any{
				"id":            node.ID,
				"name":          node.Name,
				"online":        state.Online,
				"is_standalone": node.IsStandalone,
				"agent_version": state.Version,
				"arch":          arch,
			})
		}

		updateRepo := strings.TrimSpace(st.GetSetting(ctx, store.SettingUpdateRepo, defaultUpdateRepo))
		if updateRepo == "" {
			updateRepo = defaultUpdateRepo
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"instance_id":         instanceID,
			"master":              version.Info(),
			"exec_path":           execPath,
			"has_rollback_backup": bakErr == nil,
			"can_hot_restart":     deps.RequestHotRestart != nil,
			"update_repo":         updateRepo,
			"update_manifest_url": st.GetSetting(ctx, store.SettingUpdateManifestURL, ""),
			"agents":              agents,
		})
	})

	pr.Post("/api/system/update/check", func(w http.ResponseWriter, r *http.Request) {
		const defaultUpdateRepo = "hajimilvdou/w-ui"
		ctx := r.Context()
		var req struct {
			Repo        string `json:"repo"`
			ManifestURL string `json:"manifest_url"`
		}
		_ = readJSON(r, &req)
		repo := strings.TrimSpace(req.Repo)
		if repo == "" {
			repo = strings.TrimSpace(st.GetSetting(ctx, store.SettingUpdateRepo, defaultUpdateRepo))
		}
		manifestURL := strings.TrimSpace(req.ManifestURL)
		if manifestURL == "" {
			manifestURL = strings.TrimSpace(st.GetSetting(ctx, store.SettingUpdateManifestURL, ""))
		}
		if repo == "" && manifestURL == "" {
			repo = defaultUpdateRepo
		}
		if manifestURL == "" && !validGitHubRepoRe.MatchString(strings.Trim(repo, "/")) {
			writeErr(w, http.StatusBadRequest, "GitHub 仓库格式无效，应为 owner/repo")
			return
		}

		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := checkRemoteRelease(checkCtx, repo, manifestURL)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	pr.Post("/api/system/update/apply", func(w http.ResponseWriter, r *http.Request) {
		finishUpdate, ok := beginUpdate(w)
		if !ok {
			return
		}
		defer finishUpdate()

		execPath, err := resolveExecutablePathFn()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "定位主程序路径失败: "+err.Error())
			return
		}
		newPath := execPath + ".new"
		_ = os.Remove(newPath)

		var expectedSHA string
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			f, ok := readUpdateUpload(w, r)
			if !ok {
				return
			}
			defer func() {
				_ = f.Close()
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
			expectedSHA = strings.TrimSpace(r.FormValue("sha256"))
			if _, err := writeAndVerifyBinary(f, newPath, expectedSHA); err != nil {
				_ = os.Remove(newPath)
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		} else {
			var req struct {
				DownloadURL string `json:"download_url"`
				SHA256      string `json:"sha256"`
			}
			if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.DownloadURL) == "" {
				writeErr(w, http.StatusBadRequest, "请提供下载地址 download_url 或直接上传二进制文件")
				return
			}
			dlCtx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
			defer cancel()
			if err := downloadAndVerifyBinary(dlCtx, strings.TrimSpace(req.DownloadURL), newPath, strings.TrimSpace(req.SHA256)); err != nil {
				_ = os.Remove(newPath)
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}

		// Self-test the staged binary with --version before swapping to prevent bricking!
		newVerStr, err := probeMasterBinaryVersion(newPath)
		if err != nil {
			_ = os.Remove(newPath)
			writeErr(w, http.StatusBadRequest, "新版本二进制自检失败，已自动放弃替换: "+err.Error())
			return
		}

		// Backup current binary to <execPath>.bak and atomically rename <newPath> -> <execPath>.
		bakPath := execPath + ".bak"
		if err := sysenv.CopyFileAtomic(execPath, bakPath, 0o755); err != nil {
			_ = os.Remove(newPath)
			writeErr(w, http.StatusInternalServerError, "备份当前二进制失败: "+err.Error())
			return
		}
		if err := os.Chmod(newPath, 0o755); err != nil {
			_ = os.Remove(newPath)
			writeErr(w, http.StatusInternalServerError, "设置可执行权限失败: "+err.Error())
			return
		}
		if err := os.Rename(newPath, execPath); err != nil {
			_ = os.Remove(newPath)
			writeErr(w, http.StatusInternalServerError, "原子替换二进制失败: "+err.Error())
			return
		}
		sysenv.RestoreSELinuxContext(execPath)
		restarting := finishMasterSwap(execPath, finishUpdate)

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"old_version":          version.Version,
			"new_version":          newVerStr,
			"restarting":           restarting,
			"previous_instance_id": instanceID,
		})
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	})

	pr.Post("/api/system/update/rollback", func(w http.ResponseWriter, r *http.Request) {
		finishUpdate, ok := beginUpdate(w)
		if !ok {
			return
		}
		defer finishUpdate()

		execPath, err := resolveExecutablePathFn()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "定位主程序路径失败: "+err.Error())
			return
		}
		bakPath := execPath + ".bak"
		if _, err := os.Stat(bakPath); err != nil {
			writeErr(w, http.StatusNotFound, "未找到上一版本的备份文件 (.bak)")
			return
		}
		bakVer, err := probeMasterBinaryVersion(bakPath)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "备份文件自检失败，无法回滚: "+err.Error())
			return
		}
		tmpRestore := execPath + ".restore"
		if err := sysenv.CopyFileAtomic(bakPath, tmpRestore, 0o755); err != nil {
			writeErr(w, http.StatusInternalServerError, "准备回滚文件失败: "+err.Error())
			return
		}
		if err := os.Rename(tmpRestore, execPath); err != nil {
			_ = os.Remove(tmpRestore)
			writeErr(w, http.StatusInternalServerError, "原子回滚失败: "+err.Error())
			return
		}
		sysenv.RestoreSELinuxContext(execPath)
		restarting := finishMasterSwap(execPath, finishUpdate)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"restored_version":     bakVer,
			"restarting":           restarting,
			"previous_instance_id": instanceID,
		})
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	})

	pr.Post("/api/system/update/agents", func(w http.ResponseWriter, r *http.Request) {
		finishUpdate, ok := beginUpdate(w)
		if !ok {
			return
		}
		defer finishUpdate()

		ctx := r.Context()
		var downloadURL, shaHex string
		var targetIDs []uint

		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			f, ok := readUpdateUpload(w, r)
			if !ok {
				return
			}
			defer func() {
				_ = f.Close()
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
			tok, err := protocol.GenerateSecureToken(16)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "生成临时下载令牌失败")
				return
			}
			cacheDir := filepath.Join(deps.DataDir, "update-cache")
			_ = os.MkdirAll(cacheDir, 0o750)
			dst := filepath.Join(cacheDir, "w-ui-agent-"+tok[:8]+".staged")
			sum, err := writeAndVerifyBinary(f, dst, strings.TrimSpace(r.FormValue("sha256")))
			if err != nil {
				_ = os.Remove(dst)
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			hostedAgentBin.mu.Lock()
			prevPath := hostedAgentBin.path
			hostedAgentBin.token = tok
			hostedAgentBin.path = dst
			hostedAgentBin.sha256 = sum
			hostedAgentBin.expires = time.Now().Add(15 * time.Minute)
			hostedAgentBin.mu.Unlock()
			if prevPath != "" && prevPath != dst {
				_ = os.Remove(prevPath)
			}

			scheme := "https"
			if !gateway.RequestIsHTTPS(r) {
				scheme = "http"
			}
			downloadURL = fmt.Sprintf("%s://%s/ws/agent/update-bin?token=%s", scheme, r.Host, tok)
			shaHex = sum
		} else {
			var req struct {
				DownloadURL string `json:"download_url"`
				SHA256      string `json:"sha256"`
				NodeIDs     []uint `json:"node_ids"`
				AgentAssets map[string]struct {
					URL    string `json:"url"`
					SHA256 string `json:"sha256"`
				} `json:"agent_assets"`
			}
			if err := readJSON(r, &req); err != nil || (strings.TrimSpace(req.DownloadURL) == "" && len(req.AgentAssets) == 0) {
				writeErr(w, http.StatusBadRequest, "请提供 Agent 下载地址或直接上传 w-ui-agent 二进制")
				return
			}
			downloadURL = strings.TrimSpace(req.DownloadURL)
			shaHex = strings.TrimSpace(req.SHA256)
			targetIDs = req.NodeIDs

			var nodes []store.Node
			if err := st.ReadDB().WithContext(ctx).
				Where("is_standalone = ?", false).Order("id asc").Find(&nodes).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取待更新节点失败")
				return
			}
			var liveArch map[uint]string
			if len(req.AgentAssets) != 0 {
				liveArch = h.LiveArchitectures()
			}
			idFilter := make(map[uint]bool, len(targetIDs))
			for _, id := range targetIDs {
				idFilter[id] = true
			}

			results := make([]map[string]any, 0)
			for _, n := range nodes {
				if len(idFilter) > 0 && !idFilter[n.ID] {
					continue
				}
				if !h.IsNodeOnline(n.ID) {
					results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": false, "error": "节点离线"})
					continue
				}
				nodeURL := downloadURL
				nodeSHA := shaHex
				if len(req.AgentAssets) > 0 {
					nodeArch := strings.ToLower(strings.TrimSpace(n.Arch))
					if arch := strings.TrimSpace(liveArch[n.ID]); arch != "" {
						nodeArch = strings.ToLower(arch)
					}
					if nodeArch == "x86_64" {
						nodeArch = "amd64"
					} else if nodeArch == "aarch64" {
						nodeArch = "arm64"
					}
					matched, ok := req.AgentAssets[nodeArch]
					if !ok || strings.TrimSpace(matched.URL) == "" {
						results = append(results, map[string]any{
							"node_id": n.ID, "name": n.Name, "ok": false,
							"error": "未匹配到该节点架构的更新包",
						})
						continue
					}
					nodeURL, nodeSHA = strings.TrimSpace(matched.URL), strings.TrimSpace(matched.SHA256)
				}
				if nodeURL == "" {
					results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": false, "error": "未匹配到该节点架构的更新包"})
					continue
				}
				nodeSHA, err := protocol.RequireSHA256(nodeSHA)
				if err != nil {
					results = append(results, map[string]any{
						"node_id": n.ID, "name": n.Name, "ok": false, "error": err.Error(),
					})
					continue
				}
				res, err := h.SendCommand(ctx, n.ID, "self_update", map[string]any{
					"download_url": nodeURL,
					"sha256":       nodeSHA,
				})
				if err != nil {
					results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": false, "error": err.Error()})
				} else {
					results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": res.OK, "error": res.Error, "output": json.RawMessage(res.Output)})
				}
			}
			finishUpdate()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"results": results,
			})
			return
		}

		var nodes []store.Node
		_ = st.DB().WithContext(ctx).Where("is_standalone = ?", false).Order("id asc").Find(&nodes).Error
		idFilter := make(map[uint]bool, len(targetIDs))
		for _, id := range targetIDs {
			idFilter[id] = true
		}

		results := make([]map[string]any, 0)
		for _, n := range nodes {
			if len(idFilter) > 0 && !idFilter[n.ID] {
				continue
			}
			if !h.IsNodeOnline(n.ID) {
				results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": false, "error": "节点离线"})
				continue
			}
			res, err := h.SendCommand(ctx, n.ID, "self_update", map[string]any{
				"download_url": downloadURL,
				"sha256":       shaHex,
			})
			if err != nil {
				results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": false, "error": err.Error()})
			} else {
				results = append(results, map[string]any{"node_id": n.ID, "name": n.Name, "ok": res.OK, "error": res.Error, "output": json.RawMessage(res.Output)})
			}
		}
		finishUpdate()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"results": results,
		})
	})

	// Unused hub reference guard
	_ = hub.NewHub
}

var resolveExecutablePathFn = resolveExecutablePath

func resolveExecutablePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		return rp, nil
	}
	return p, nil
}

func readUpdateUpload(w http.ResponseWriter, r *http.Request) (multipart.File, bool) {
	const maxFormOverhead = 64 << 10
	r.Body = http.MaxBytesReader(w, r.Body, protocol.MaxUpdateBinaryBytes+maxFormOverhead)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "更新文件超过 128 MiB")
		} else {
			writeErr(w, http.StatusBadRequest, "解析更新上传失败")
		}
		return nil, false
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "缺少更新二进制文件")
		return nil, false
	}
	if header.Size > protocol.MaxUpdateBinaryBytes {
		_ = file.Close()
		writeErr(w, http.StatusRequestEntityTooLarge, "更新文件超过 128 MiB")
		return nil, false
	}
	return file, true
}

func downloadAndVerifyBinary(ctx context.Context, rawURL, dstPath, expectedSHA string) error {
	expectedSHA, err := protocol.RequireSHA256(expectedSHA)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(rawURL, "https://") && !strings.HasPrefix(rawURL, "http://") {
		return fmt.Errorf("下载地址必须以 http:// 或 https:// 开头")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
	client := &http.Client{Timeout: 110 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载更新包失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("远端返回 HTTP %d", resp.StatusCode)
	}
	_, err = writeAndVerifyBinary(resp.Body, dstPath, expectedSHA)
	return err
}

func writeAndVerifyBinary(r io.Reader, dstPath, expectedSHA string) (string, error) {
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", fmt.Errorf("创建临时二进制失败: %w", err)
	}
	digest := sha256.New()
	if err := protocol.CopyUpdateBinary(io.MultiWriter(f, digest), r); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	actual := hex.EncodeToString(digest.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actual) {
		return "", fmt.Errorf("SHA-256 校验失败: 期望 %s，实际 %s", expectedSHA, actual)
	}
	return actual, nil
}

func probeMasterBinaryVersion(binPath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "--version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("执行 --version 失败: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	text := strings.TrimSpace(string(out))
	if !strings.Contains(strings.ToLower(text), "w-ui-master") {
		return "", fmt.Errorf("输出不匹配 w-ui-master (%q)", text)
	}
	return text, nil
}

func matchesReleaseBinaryAsset(name, prefix string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if !strings.Contains(low, prefix) {
		return false
	}
	for _, badExt := range []string{".sha256", ".sha512", ".md5", ".sig", ".asc", ".txt", ".tar.gz", ".tgz", ".zip", ".deb", ".rpm", ".exe"} {
		if strings.HasSuffix(low, badExt) {
			return false
		}
	}
	for _, otherOS := range []string{"darwin", "windows", "freebsd", "macos"} {
		if otherOS != runtime.GOOS && strings.Contains(low, otherOS) {
			return false
		}
	}
	if strings.Contains(low, runtime.GOARCH) {
		return true
	}
	if runtime.GOARCH == "amd64" && !strings.Contains(low, "arm64") && !strings.Contains(low, "arm") && !strings.Contains(low, "386") {
		return true
	}
	return false
}

func checkRemoteRelease(ctx context.Context, repo, manifestURL string) (map[string]any, error) {
	archKey := runtime.GOOS + "-" + runtime.GOARCH
	client := &http.Client{Timeout: 12 * time.Second}

	if manifestURL != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("请求更新清单失败: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("更新清单返回 HTTP %d", resp.StatusCode)
		}
		var doc struct {
			Version     string `json:"version"`
			Changelog   string `json:"changelog"`
			PublishedAt string `json:"published_at"`
			Assets      map[string]struct {
				URL    string `json:"url"`
				SHA256 string `json:"sha256"`
			} `json:"assets"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&doc); err != nil {
			return nil, fmt.Errorf("解析更新清单 JSON 失败: %w", err)
		}
		masterAsset := doc.Assets[archKey]
		if masterAsset.URL == "" {
			masterAsset = doc.Assets["master-"+archKey]
		}
		agentAsset := doc.Assets["agent-"+archKey]
		agentAssets := make(map[string]map[string]string, 2)
		for _, arch := range []string{"amd64", "arm64"} {
			asset := doc.Assets["agent-linux-"+arch]
			if strings.TrimSpace(asset.URL) != "" {
				agentAssets[arch] = map[string]string{"url": asset.URL, "sha256": asset.SHA256}
			}
		}
		return map[string]any{
			"current_version":    version.Version,
			"latest_version":     doc.Version,
			"has_update":         doc.Version != "" && doc.Version != version.Version,
			"changelog":          doc.Changelog,
			"published_at":       doc.PublishedAt,
			"arch":               archKey,
			"download_url":       masterAsset.URL,
			"sha256":             masterAsset.SHA256,
			"agent_download_url": agentAsset.URL,
			"agent_sha256":       agentAsset.SHA256,
			"agent_assets":       agentAssets,
			"source":             "manifest",
		}, nil
	}

	// GitHub Releases API mode
	cleanRepo := strings.Trim(repo, "/")
	if !validGitHubRepoRe.MatchString(cleanRepo) {
		return nil, fmt.Errorf("GitHub 仓库格式无效: %q", repo)
	}
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", cleanRepo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 GitHub Releases 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API 返回 HTTP %d（请确认仓库名正确或改用自定义镜像清单 URL）", resp.StatusCode)
	}
	var gh struct {
		TagName     string `json:"tag_name"`
		Body        string `json:"body"`
		PublishedAt string `json:"published_at"`
		HTMLURL     string `json:"html_url"`
		Assets      []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&gh); err != nil {
		return nil, fmt.Errorf("解析 GitHub Release 失败: %w", err)
	}
	var masterURL, masterName, agentURL, agentName, sumsURL string
	agentArchURL := make(map[string]string)
	agentArchName := make(map[string]string)
	for _, a := range gh.Assets {
		low := strings.ToLower(strings.TrimSpace(a.Name))
		if low == "sha256sums" || low == "sha256sums.txt" {
			sumsURL = a.BrowserDownloadURL
		}
		if matchesReleaseBinaryAsset(a.Name, "w-ui-master") {
			masterURL = a.BrowserDownloadURL
			masterName = a.Name
		}
		if matchesReleaseBinaryAsset(a.Name, "w-ui-agent") {
			agentURL = a.BrowserDownloadURL
			agentName = a.Name
		}
		if strings.HasPrefix(low, "w-ui-agent-linux-") && !strings.Contains(low, ".") {
			archPart := strings.TrimPrefix(low, "w-ui-agent-linux-")
			if archPart == "amd64" || archPart == "arm64" {
				agentArchURL[archPart] = a.BrowserDownloadURL
				agentArchName[archPart] = a.Name
			}
		}
	}

	sumsMap := map[string]string{}
	if sumsURL != "" {
		sumCtx, cancelSum := context.WithTimeout(ctx, 6*time.Second)
		if sReq, sErr := http.NewRequestWithContext(sumCtx, http.MethodGet, sumsURL, nil); sErr == nil {
			sReq.Header.Set("User-Agent", "w-ui-updater/"+version.Version)
			if sResp, dErr := client.Do(sReq); dErr == nil {
				if sResp.StatusCode == http.StatusOK {
					if body, rErr := io.ReadAll(io.LimitReader(sResp.Body, 64<<10)); rErr == nil {
						sumsMap = parseSHA256Sums(string(body))
					}
				}
				_ = sResp.Body.Close()
			}
		}
		cancelSum()
	}

	agentAssets := make(map[string]map[string]string, len(agentArchURL))
	for archPart, u := range agentArchURL {
		agentAssets[archPart] = map[string]string{
			"url":    u,
			"sha256": sumsMap[agentArchName[archPart]],
		}
	}

	return map[string]any{
		"current_version":    version.Version,
		"latest_version":     gh.TagName,
		"has_update":         gh.TagName != "" && gh.TagName != version.Version,
		"changelog":          gh.Body,
		"published_at":       gh.PublishedAt,
		"release_url":        gh.HTMLURL,
		"repo":               cleanRepo,
		"arch":               archKey,
		"download_url":       masterURL,
		"sha256":             sumsMap[masterName],
		"agent_download_url": agentURL,
		"agent_sha256":       sumsMap[agentName],
		"agent_assets":       agentAssets,
		"source":             "github",
	}, nil
}

func parseSHA256Sums(text string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hexSum := strings.ToLower(strings.TrimSpace(fields[0]))
		if len(hexSum) != 64 {
			continue
		}
		name := strings.TrimPrefix(strings.TrimSpace(fields[len(fields)-1]), "*")
		name = filepath.Base(name)
		if name != "" {
			out[name] = hexSum
		}
	}
	return out
}
