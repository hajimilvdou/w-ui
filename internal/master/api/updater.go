package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"w-ui/internal/master/gateway"
	"w-ui/internal/master/store"
	"w-ui/internal/update"
	"w-ui/pkg/protocol"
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

// --- 更新查询只读取版本页面和分发所需字段，不加载节点凭据和完整配置 ---
type updateNode struct {
	ID           uint
	Name         string
	Arch         string
	IsStandalone bool
}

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

	pr.Get("/api/plans/catalog", planCatalogHandler(st))

	// ---- System Online Hot Update (Master + Agent) ----
	pr.Get("/api/system/version", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		execPath, _ := os.Executable()
		if realPath, err := filepath.EvalSymlinks(execPath); err == nil {
			execPath = realPath
		}
		bak, bakErr := os.Lstat(execPath + ".bak")

		const defaultUpdateRepo = "hajimilvdou/w-ui"
		var nodes []updateNode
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
			"has_rollback_backup": bakErr == nil && bak.Mode().IsRegular(),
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
			Repo        string  `json:"repo"`
			ManifestURL *string `json:"manifest_url"`
		}
		if r.ContentLength != 0 && readReleaseJSON(r.Body, &req) != nil {
			writeErr(w, http.StatusBadRequest, "检查更新请求格式错误")
			return
		}
		repo := strings.TrimSpace(req.Repo)
		if repo == "" {
			repo = strings.TrimSpace(st.GetSetting(ctx, store.SettingUpdateRepo, defaultUpdateRepo))
			if repo == "" {
				repo = defaultUpdateRepo
			}
		}
		// --- 省略时使用保存的清单，显式清空时按当前表单切回 GitHub ---
		var manifestURL string
		if req.ManifestURL == nil {
			manifestURL = strings.TrimSpace(st.GetSetting(ctx, store.SettingUpdateManifestURL, ""))
		} else {
			manifestURL = strings.TrimSpace(*req.ManifestURL)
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
		if len(out.AgentAssets) > 0 {
			var nodes []updateNode
			if err := st.ReadDB().WithContext(ctx).Model(&store.Node{}).Select("id", "arch").
				Where("is_standalone = ?", false).Order("id asc").Find(&nodes).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取节点版本信息失败")
				return
			}
			out.selectAgents(nodes, h.LiveAgentVersions())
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
		var candidate update.Binary
		dir := filepath.Dir(execPath)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			f, ok := readUpdateUpload(w, r)
			if !ok {
				return
			}
			defer r.MultipartForm.RemoveAll()
			defer f.Close()
			candidate, err = update.Stage(r.Context(), dir, f, strings.TrimSpace(r.FormValue("sha256")))
		} else {
			raw, ok := readUpdateBody(w, r)
			if !ok {
				return
			}
			source, parseErr := protocol.ParseBinaryUpdate(raw)
			if parseErr != nil {
				writeErr(w, http.StatusBadRequest, parseErr.Error())
				return
			}
			candidate, err = update.Download(r.Context(), dir, source, 110*time.Second)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		newVerStr, ok := installMasterCandidate(w, r.Context(), execPath, candidate)
		if !ok {
			return
		}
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
		candidate, err := update.StageRollback(r.Context(), execPath)
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, "未找到上一版本的备份文件 (.bak)")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "准备回滚文件失败: "+err.Error())
			return
		}
		bakVer, ok := installMasterCandidate(w, r.Context(), execPath, candidate)
		if !ok {
			return
		}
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
		if r.URL.RawQuery != "" {
			writeErr(w, http.StatusBadRequest, "请在请求正文中指定更新参数")
			return
		}
		var req protocol.AgentUpdateRequest
		var upload multipart.File
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			f, ok := readUpdateUpload(w, r)
			if !ok {
				return
			}
			defer r.MultipartForm.RemoveAll()
			defer f.Close()
			upload = f
			if err := readAgentUpdateForm(r.MultipartForm, &req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		} else {
			raw, ok := readUpdateBody(w, r)
			if !ok {
				return
			}
			var err error
			req, err = protocol.ParseAgentUpdateRequest(raw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
		}

		// --- 上传和直链共用目标检查，确认全部目标后才允许发布文件和下发命令 ---
		var nodes []updateNode
		if err := st.ReadDB().WithContext(ctx).Model(&store.Node{}).Select("id", "name", "arch").
			Where("is_standalone = ?", false).Order("id asc").Find(&nodes).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取待更新节点失败")
			return
		}
		if req.NodeIDs != nil {
			selected := make(map[uint]bool, len(req.NodeIDs))
			for _, id := range req.NodeIDs {
				selected[id] = true
			}
			targets := nodes[:0]
			for _, node := range nodes {
				if selected[node.ID] {
					targets = append(targets, node)
				}
			}
			if len(targets) == 0 || selected[0] || len(targets) != len(selected) {
				writeErr(w, http.StatusBadRequest, "请指定有效的远端节点，不能包含内嵌或已删除的节点")
				return
			}
			nodes = targets
		}

		if upload != nil {
			tok, err := protocol.GenerateSecureToken(16)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "生成临时下载令牌失败")
				return
			}
			cacheDir := filepath.Join(deps.DataDir, "update-cache")
			if err := os.MkdirAll(cacheDir, 0o750); err != nil {
				writeErr(w, http.StatusInternalServerError, "无法创建更新缓存目录")
				return
			}
			staged, err := update.Stage(ctx, cacheDir, upload, req.SHA256)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			dst, sum := staged.Path, staged.SHA256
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
			req.DownloadURL = fmt.Sprintf("%s://%s/ws/agent/update-bin?token=%s", scheme, r.Host, tok)
			req.SHA256 = sum
		}

		live := h.LiveAgentVersions()
		results := make([]map[string]any, 0, len(nodes))
		for _, n := range nodes {
			if ctx.Err() != nil {
				return
			}
			result := map[string]any{"node_id": n.ID, "name": n.Name, "ok": false}
			results = append(results, result)
			if !h.IsNodeOnline(n.ID) {
				result["error"] = "节点离线"
				continue
			}
			state := live[n.ID]
			if req.TargetVersion != "" && version.ReleaseStatus(state.Version, req.TargetVersion) != "newer" {
				result["error"] = "当前节点版本已变化或无法比较，请重新检查更新"
				continue
			}
			asset, err := req.AssetFor(state.Arch, n.Arch)
			if err != nil {
				result["error"] = err.Error()
				continue
			}
			res, err := h.SendCommand(ctx, n.ID, "self_update", asset)
			if err != nil {
				result["error"] = err.Error()
				continue
			}
			if res.OK && asset.TargetVersion != "" && !agentVersionConfirmed(res.Output, asset.TargetVersion) {
				result["error"] = "节点已接受更新，但回执未确认目标版本，请在节点重连后核对"
				continue
			}
			result["ok"], result["error"], result["output"] = res.OK, res.Error, json.RawMessage(res.Output)
		}
		finishUpdate()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
	})
}

// --- 老节点可能忽略目标版本，收到成功回执后仍要核对实际版本 ---
func agentVersionConfirmed(output json.RawMessage, target string) bool {
	var reply struct {
		NewVersion string `json:"new_version"`
	}
	if json.Unmarshal(output, &reply) != nil {
		return false
	}
	_, err := update.CheckVersion(reply.NewVersion, "w-ui-agent", target)
	return err == nil
}

func readUpdateBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无法读取更新请求")
		return nil, false
	}
	return raw, true
}

// --- node_ids 与 JSON 接口含义相同，上传时也必须是单个数组字段 ---
func readAgentUpdateForm(form *multipart.Form, req *protocol.AgentUpdateRequest) error {
	if len(form.File) != 1 || len(form.File["file"]) != 1 {
		return errors.New("请只上传一个更新文件")
	}
	for key, values := range form.Value {
		if len(values) != 1 {
			return errors.New("更新参数重复")
		}
		switch key {
		case "node_ids":
			if json.Unmarshal([]byte(values[0]), &req.NodeIDs) != nil || req.NodeIDs == nil {
				return errors.New("node_ids 必须是节点编号数组")
			}
		case "sha256":
			req.SHA256 = strings.TrimSpace(values[0])
		default:
			return errors.New("未知的更新参数")
		}
	}
	return nil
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

// --- 更新和回滚都先检查待发布副本，只有替换成功后才允许调度重启 ---
func installMasterCandidate(w http.ResponseWriter, ctx context.Context, execPath string, candidate update.Binary) (string, bool) {
	defer func() { _ = os.Remove(candidate.Path) }()
	version, err := candidate.Probe(ctx, "w-ui-master")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "主控版本自检失败: "+err.Error())
		return "", false
	}
	if err := candidate.Install(ctx, execPath); err != nil {
		writeErr(w, http.StatusInternalServerError, "替换主控程序失败: "+err.Error())
		return "", false
	}
	return version, true
}
