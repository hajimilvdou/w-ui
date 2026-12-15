package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/alert"
	"w-ui/internal/master/gateway"
	"w-ui/internal/master/skin"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

// PurgeProbeSkins removes all recorded custom probe skins from disk and SQLite,
// keeping DB records intact when file removal fails so operators can safely retry.
func PurgeProbeSkins(ctx context.Context, st *store.Store, manager *skin.Manager) (int, error) {
	if manager != nil {
		manager.Activate(nil)
	}
	var skins []store.ProbeSkin
	if err := st.ReadDB().WithContext(ctx).Find(&skins).Error; err != nil {
		return 0, err
	}
	removed := 0
	var failures []error
	for _, sk := range skins {
		if manager != nil {
			if err := manager.Remove(sk.ID, sk.Kind); err != nil {
				failures = append(failures, fmt.Errorf("删除皮肤 %s 文件: %w", sk.ID, err))
				continue
			}
		}
		if err := st.DB().WithContext(ctx).Delete(&store.ProbeSkin{}, "id = ?", sk.ID).Error; err != nil {
			failures = append(failures, fmt.Errorf("删除皮肤 %s 记录: %w", sk.ID, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(failures...)
}

func publishGatewaySettings(deps AdminDeps) *gateway.DomainConfig {
	build := func() *gateway.DomainConfig {
		all := deps.Store.AllSettings()
		adminPath := all[store.SettingAdminPath]
		if strings.TrimSpace(adminPath) == "" {
			adminPath = "/w-admin"
		}
		userPath := all[store.SettingUserPath]
		if strings.TrimSpace(userPath) == "" {
			userPath = "/u-box"
		}
		return &gateway.DomainConfig{
			ProbeDomain:   all[store.SettingProbeDomain],
			PanelDomain:   all[store.SettingPanelDomain],
			AdminPath:     adminPath,
			UserPath:      userPath,
			ProbeDisabled: !strings.EqualFold(strings.TrimSpace(all[store.SettingProbeEnabled]), "true"),
		}
	}
	if deps.Gateway == nil {
		return build()
	}
	return deps.Gateway.RefreshConfig(build)
}

// --- 内置主题和自定义皮肤的启用状态必须在同一事务内切换 ---
func saveActiveProbeSkin(ctx context.Context, st *store.Store, id, theme string) error {
	values := map[string]string{store.SettingActiveProbeSkin: id}
	if theme != "" {
		values[store.SettingProbeTheme] = theme
	}
	return st.UpdateWithSettings(ctx, values, func(tx *gorm.DB) error {
		if err := tx.Model(&store.ProbeSkin{}).Where("active = ?", true).
			Update("active", false).Error; err != nil {
			return err
		}
		if id == "" {
			return nil
		}
		res := tx.Model(&store.ProbeSkin{}).Where("id = ?", id).Update("active", true)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

func registerAdminSettingsRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	h := deps.Hub
	auth := deps.Auth
	var probeSkinMu sync.Mutex

	// ---- Multi-Channel Alert Engine Config, Test & Event Logs ----
	pr.Get("/api/alerts/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, alert.LoadConfig(r.Context(), st))
	})
	pr.Put("/api/alerts/config", func(w http.ResponseWriter, r *http.Request) {
		var cfg alert.AlertConfig
		if err := readJSON(r, &cfg); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid alert config json")
			return
		}
		if err := alert.SaveConfig(r.Context(), st, cfg); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": alert.LoadConfig(r.Context(), st)})
	})
	pr.Post("/api/alerts/test", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Channel string             `json:"channel"`
			Config  *alert.AlertConfig `json:"config"`
		}
		if err := readOptionalJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "通知测试参数格式错误")
			return
		}
		cfg := alert.LoadConfig(r.Context(), st)
		if req.Config != nil {
			cfg = *req.Config
		}
		eng := deps.AlertEngine
		if eng == nil {
			eng = alert.NewEngine(st, h)
		}
		results := eng.SendTest(r.Context(), req.Channel, cfg)
		if len(results) == 0 {
			writeErr(w, http.StatusBadRequest, "未启用任何通知渠道，请先填写并开启至少一个渠道")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	})
	pr.Get("/api/alerts/events", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
			limit = v
		}
		events := make([]store.AlertEvent, 0)
		if err := st.ReadDB().WithContext(r.Context()).Order("created_at desc, id desc").Limit(limit).Find(&events).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取告警记录失败")
			return
		}
		writeJSON(w, http.StatusOK, events)
	})
	pr.Delete("/api/alerts/events", func(w http.ResponseWriter, r *http.Request) {
		err := st.DB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("1=1").Delete(&store.AlertEvent{}).Error; err != nil {
				return err
			}
			var left int64
			if err := tx.Model(&store.AlertEvent{}).Count(&left).Error; err != nil {
				return err
			}
			if left > 0 {
				return errors.New("alert events not fully cleared")
			}
			return nil
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "清空告警记录失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	pr.Get("/api/probe-skins", func(w http.ResponseWriter, r *http.Request) {
		var list []store.ProbeSkin
		probeSkinMu.Lock()
		err := st.ReadDB().WithContext(r.Context()).Order("created_at desc").Find(&list).Error
		activeID := st.GetSetting(r.Context(), store.SettingActiveProbeSkin, "")
		probeSkinMu.Unlock()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取皮肤列表失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"active_skin_id": activeID, "skins": list})
	})
	pr.Post("/api/probe-skins/upload", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, skin.MaxSkinUploadBytes+1024*64)
		if err := r.ParseMultipartForm(skin.MaxSkinUploadBytes); err != nil {
			writeErr(w, http.StatusBadRequest, "上传文件超过 10MB 限制或格式错误")
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "缺少上传文件字段 file")
			return
		}
		defer func() { _ = file.Close() }()
		data, err := io.ReadAll(file)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = header.Filename
		}

		ext := strings.ToLower(filepath.Ext(header.Filename))
		if ext != ".zip" && ext != ".css" {
			writeErr(w, http.StatusBadRequest, "仅支持上传 .zip 静态皮肤包或 .css 样式覆盖文件")
			return
		}
		if deps.Skins == nil {
			writeErr(w, http.StatusServiceUnavailable, "皮肤管理器不可用")
			return
		}

		probeSkinMu.Lock()
		var installed *skin.ActiveSkin
		switch ext {
		case ".zip":
			installed, err = deps.Skins.InstallZip(name, data)
		case ".css":
			installed, err = deps.Skins.InstallCSS(data)
		}
		if err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		rec := store.ProbeSkin{
			ID:        installed.ID,
			Name:      name,
			Kind:      installed.Kind,
			DirPath:   installed.DirPath,
			SizeBytes: int64(len(data)),
			Active:    false,
		}
		if err := st.DB().WithContext(r.Context()).Create(&rec).Error; err != nil {
			_ = deps.Skins.Remove(installed.ID, installed.Kind)
			probeSkinMu.Unlock()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		probeSkinMu.Unlock()
		writeJSON(w, http.StatusCreated, rec)
	})
	pr.Post("/api/probe-skins/{id}/activate", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if deps.Skins == nil {
			writeErr(w, http.StatusServiceUnavailable, "皮肤管理器不可用")
			return
		}
		probeSkinMu.Lock()
		var rec store.ProbeSkin
		if err := st.ReadDB().WithContext(r.Context()).First(&rec, "id = ?", id).Error; err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusNotFound, "skin not found")
			return
		}
		act, err := deps.Skins.Load(rec.ID, rec.Kind)
		if err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusBadRequest, "当前数据目录中找不到可用的皮肤文件")
			return
		}
		if err := saveActiveProbeSkin(r.Context(), st, id, ""); err != nil {
			probeSkinMu.Unlock()
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusNotFound, "skin not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, "激活皮肤保存失败")
			return
		}
		deps.Skins.Activate(act)
		probeSkinMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_skin_id": id})
	})
	useBuiltin := func(w http.ResponseWriter, r *http.Request, theme string, expected *string) {
		probeSkinMu.Lock()
		if expected != nil && *expected != st.GetSetting(r.Context(), store.SettingActiveProbeSkin, "") {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusConflict, "当前皮肤已变化，请刷新后重新确认")
			return
		}
		if err := saveActiveProbeSkin(r.Context(), st, "", theme); err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusInternalServerError, "保存内置皮肤失败")
			return
		}
		if deps.Skins != nil {
			deps.Skins.Activate(nil)
		}
		if theme == "" {
			theme = st.GetSetting(r.Context(), store.SettingProbeTheme, "classic")
		}
		probeSkinMu.Unlock()
		if h != nil && st.IsProbeEnabled(r.Context()) {
			go h.BroadcastProbeRefresh(context.Background())
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_skin_id": "", "probe_builtin_theme": theme})
	}
	pr.Post("/api/probe-skins/reset-default", func(w http.ResponseWriter, r *http.Request) {
		useBuiltin(w, r, "", nil)
	})
	pr.Post("/api/probe-skins/builtin", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Theme    string  `json:"theme"`
			Expected *string `json:"expected_active_skin_id"`
		}
		if readJSON(r, &req) != nil || req.Expected == nil {
			writeErr(w, http.StatusBadRequest, "请提供内置主题和当前皮肤编号")
			return
		}
		switch req.Theme {
		case "classic", "mochi-clay", "matcha-washi", "tactile-keycap", "polar-glass", "cozy-pixel", "rose-bento", "liquid-latte":
			useBuiltin(w, r, req.Theme, req.Expected)
		default:
			writeErr(w, http.StatusBadRequest, "不支持的内置主题")
		}
	})
	pr.Delete("/api/probe-skins/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		ctx := r.Context()
		probeSkinMu.Lock()
		activeID := strings.TrimSpace(st.GetSetting(ctx, store.SettingActiveProbeSkin, ""))
		var rec store.ProbeSkin
		err := st.ReadDB().WithContext(ctx).First(&rec, "id = ?", id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			probeSkinMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_skin_id": activeID})
			return
		}
		if err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusInternalServerError, "读取皮肤记录失败")
			return
		}
		if activeID == id {
			if err := saveActiveProbeSkin(ctx, st, "", ""); err != nil {
				probeSkinMu.Unlock()
				writeErr(w, http.StatusInternalServerError, "重置当前皮肤状态失败")
				return
			}
			activeID = ""
			if deps.Skins != nil {
				deps.Skins.Activate(nil)
			}
		}
		if deps.Skins != nil {
			if err := deps.Skins.Remove(rec.ID, rec.Kind); err != nil {
				probeSkinMu.Unlock()
				writeErr(w, http.StatusInternalServerError, "清理皮肤文件失败，请检查数据目录权限后重试")
				return
			}
		}
		if err := st.DB().WithContext(ctx).Delete(&store.ProbeSkin{}, "id = ?", id).Error; err != nil {
			probeSkinMu.Unlock()
			writeErr(w, http.StatusInternalServerError, "删除皮肤记录失败")
			return
		}
		probeSkinMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active_skin_id": activeID})
	})

	// ---- System Settings & SQLite Hot Backup ----
	pr.Get("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		m := st.AllSettings()
		delete(m, jwtSettingKey)
		delete(m, store.SettingSubIPKeyPEM)
		delete(m, store.SettingSubIPCertPEM)
		writeJSON(w, http.StatusOK, m)
	})

	pr.Put("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		oldAdminPath := st.GetSetting(ctx, store.SettingAdminPath, "")
		oldUserPath := st.GetSetting(ctx, store.SettingUserPath, "")
		oldProbeDom := st.GetSetting(ctx, store.SettingProbeDomain, "")
		oldPanelDom := st.GetSetting(ctx, store.SettingPanelDomain, "")
		oldCFToken := st.GetSetting(ctx, store.SettingCFToken, "")
		oldProbePwd := st.GetSetting(ctx, store.SettingProbeAccessPassword, "")
		oldProbeEnabled := st.IsProbeEnabled(ctx)

		var req map[string]string
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		delete(req, jwtSettingKey)
		delete(req, store.SettingAdminSessionEpoch)
		delete(req, store.SettingSubIPKeyPEM)
		delete(req, store.SettingSubIPCertPEM)
		delete(req, store.SettingActiveProbeSkin)
		delete(req, store.SettingStandaloneEnabled)

		if _, err := sub.ExternalNodeFilter(req[store.SettingExternalNodeFilter]); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		// --- 写入前统一校验，避免部分设置生效或定时任务读到无效天数 ---
		normalized := make(map[string]string)
		for _, key := range []string{store.SettingLatencyRetentionDays, store.SettingMetricsRetentionDays, store.SettingTrafficRetentionDays} {
			if raw, ok := req[key]; ok {
				days, err := store.ParseRetentionDays(raw)
				if err != nil {
					writeErr(w, http.StatusBadRequest, key+" "+err.Error())
					return
				}
				req[key] = strconv.Itoa(days)
				normalized[key] = req[key]
			}
		}

		nextAdminPath := oldAdminPath
		nextUserPath := oldUserPath
		if rawAP, ok := req[store.SettingAdminPath]; ok {
			norm, err := validatePortalPath(rawAP)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "管理面板"+err.Error())
				return
			}
			req[store.SettingAdminPath] = norm
			nextAdminPath = norm
		}
		if rawUP, ok := req[store.SettingUserPath]; ok {
			norm, err := validatePortalPath(rawUP)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "用户中心"+err.Error())
				return
			}
			req[store.SettingUserPath] = norm
			nextUserPath = norm
		}
		if nextAdminPath != "" && nextUserPath != "" && strings.EqualFold(nextAdminPath, nextUserPath) {
			writeErr(w, http.StatusBadRequest, "管理面板入口路径与用户中心入口路径不能相同")
			return
		}

		mode, hasMode := req[store.SettingAutoFirewall]
		if hasMode && mode != "true" && mode != "false" {
			writeErr(w, http.StatusBadRequest, "端口托管设置无效")
			return
		}
		var syncIDs []uint
		if err := st.UpdateWithSettings(ctx, req, func(tx *gorm.DB) error {
			if !hasMode {
				return nil
			}
			var prior store.SystemSetting
			if err := tx.Where("key = ?", store.SettingAutoFirewall).First(&prior).Error; err != nil || prior.Value == mode {
				return err
			}
			q := tx.Model(&store.Node{}).Where("firewall_mode = ? AND monitor_only = ?", "", false)
			if err := q.Pluck("id", &syncIDs).Error; err != nil || len(syncIDs) == 0 {
				return err
			}
			return tx.Model(&store.Node{}).Where("firewall_mode = ? AND monitor_only = ?", "", false).
				Update("config_version", gorm.Expr("config_version + 1")).Error
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		// Hot-reload Gateway domains/paths, probe module state, and CertMagic TLS without restarting Master!
		gwCfg := publishGatewaySettings(deps)
		probeEnabled := !gwCfg.ProbeDisabled
		probeDom := gwCfg.ProbeDomain
		panelDom := gwCfg.PanelDomain
		adminPath := gwCfg.AdminPath
		userPath := gwCfg.UserPath
		cfToken := st.GetSetting(ctx, store.SettingCFToken, "")
		probePwd := st.GetSetting(ctx, store.SettingProbeAccessPassword, "")
		tlsChanged := probeDom != oldProbeDom || panelDom != oldPanelDom || cfToken != oldCFToken
		extHTTPS := st.GetSetting(ctx, store.SettingExternalHTTPS, "false") == "true" ||
			st.GetSetting(ctx, store.SettingIngressMode, "mode_a") == "mode_b_external_nginx"
		if deps.TLS != nil && tlsChanged && !extHTTPS && (probeDom != "" || panelDom != "") {
			go func(pd, pnd, cf string) {
				_ = deps.TLS.ApplyDomains(context.Background(), pd, pnd, cf)
			}(probeDom, panelDom, cfToken)
		}
		if deps.SubIPCert != nil {
			_, subIPToggle := req[store.SettingSubIPCertEnabled]
			_, extToggle := req[store.SettingExternalHTTPS]
			_, modeToggle := req[store.SettingIngressMode]
			if tlsChanged || subIPToggle || extToggle || modeToggle {
				deps.SubIPCert.Reevaluate(ctx)
			}
		}
		// -------------------- 迁移管理端 Cookie --------------------
		if _, ok := req[store.SettingAdminPath]; ok && adminPath != "" && adminPath != oldAdminPath {
			claims := currentAdminClaims(r)
			cookie, err := r.Cookie(AdminCookieName)
			if claims != nil && claims.ExpiresAt != nil && err == nil {
				remaining := int(time.Until(claims.ExpiresAt.Time) / time.Second)
				if remaining > 0 {
					auth.ClearSessionCookie(w, r, AdminCookieName, oldAdminPath)
					auth.SetSessionCookie(w, r, AdminCookieName, cookie.Value, adminPath, remaining)
				}
			}
		}
		if h != nil {
			probeToggled := probeEnabled != oldProbeEnabled
			if probePwd != oldProbePwd || (probeToggled && !probeEnabled) {
				h.DisconnectProbeViewers()
			}
			if _, ok := req[store.SettingProbeWSIntervalSec]; ok || probeToggled {
				go h.BroadcastConfigSync(context.Background())
			} else {
				h.PushNodeConfigsAsync(syncIDs)
			}
			if probeEnabled {
				go h.BroadcastProbeRefresh(context.Background())
			}
		}
		keysChanged := make([]string, 0, len(req))
		for k := range req {
			keysChanged = append(keysChanged, k)
		}
		auditAdmin(r, st, "settings.update", fmt.Sprintf("%d keys", len(keysChanged)), strings.Join(keysChanged, ", "))
		// --- 只回传已规范化的留存字段，避免把密码等提交内容带回响应 ---
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"normalized":    normalized,
			"admin_path":    adminPath,
			"user_path":     userPath,
			"probe_enabled": probeEnabled,
		})
	})

	// One-click uninstall/purge of optional probe module data (disables probe + wipes latency/metrics history & custom skins).
	pr.Post("/api/probe/purge", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		probeSkinMu.Lock()
		var counts store.ProbePurgeCounts
		var err error
		if h != nil {
			counts, err = h.PurgeProbeHistory(ctx)
		} else {
			counts, err = st.PurgeProbeHistory(ctx)
		}
		if err != nil {
			probeSkinMu.Unlock()
			log.Printf("[probe.purge] 清理历史失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "探针关闭和历史清理失败")
			return
		}
		// Refresh Gateway immediately after DB commit (before skin file I/O) so concurrent
		// PUT /api/settings toggles serialize against the latest committed settings cache.
		publishGatewaySettings(deps)
		removedSkins, skinErr := PurgeProbeSkins(ctx, st, deps.Skins)
		probeSkinMu.Unlock()
		if skinErr != nil {
			log.Printf("[probe.purge] 皮肤清理未完成: %v", skinErr)
		}

		if h != nil {
			h.DisconnectProbeViewers()
			go h.BroadcastConfigSync(context.Background())
		}

		auditDetail := fmt.Sprintf("已关闭探针并清理延迟记录 %d 条、趋势记录 %d 条、自定义皮肤 %d 套", counts.Latency, counts.Metrics, removedSkins)
		if skinErr != nil {
			auditDetail += "（部分皮肤未清理完成）"
		}
		auditAdmin(r, st, "probe.purge", "probe_module", auditDetail)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                      true,
			"probe_enabled":           false,
			"deleted_latency":         counts.Latency,
			"deleted_metrics":         counts.Metrics,
			"deleted_skins":           removedSkins,
			"skin_cleanup_incomplete": skinErr != nil,
		})
	})

	pr.Get("/api/backup/download", func(w http.ResponseWriter, r *http.Request) {
		tmpDir := os.TempDir()
		if strings.TrimSpace(deps.DataDir) != "" {
			tmpDir = filepath.Join(deps.DataDir, "tmp")
		}
		auditAdmin(r, st, "backup.download", "w-ui.db", "导出 SQLite 热备份")
		tmpPath, err := st.CreateTempBackup(r.Context(), tmpDir)
		if err != nil {
			log.Printf("[backup] 导出数据库失败: %v", err)
			writeErr(w, http.StatusInternalServerError, "导出数据库失败，请检查存储空间和服务日志")
			return
		}
		defer func() { _ = os.Remove(tmpPath) }()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="w-ui-backup-%s.db"`, time.Now().Format("20060102-1504")))
		http.ServeFile(w, r, tmpPath)
	})

	// U2: One-click SQLite Backup Upload & Live Restore (with integrity validation + automatic pre-restore snapshot).
	pr.Post("/api/backup/restore", func(w http.ResponseWriter, r *http.Request) {
		const maxBackupUpload = 200 << 20 // 200 MiB ceiling
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUpload+1024*64)
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			var limitErr *http.MaxBytesError
			if errors.As(err, &limitErr) {
				writeErr(w, http.StatusRequestEntityTooLarge, "备份文件超过 200 MiB")
			} else {
				writeErr(w, http.StatusBadRequest, "上传备份文件格式错误")
			}
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "请选择要恢复的 .db 备份文件")
			return
		}
		defer func() { _ = file.Close() }()

		// --- 表单额外空间只留给边界和字段名，文件本身仍受独立限制 ---
		if header.Size > maxBackupUpload {
			writeErr(w, http.StatusRequestEntityTooLarge, "备份文件超过 200 MiB")
			return
		}
		backupDir := ""
		if strings.TrimSpace(deps.DataDir) != "" {
			backupDir = filepath.Join(deps.DataDir, "backups")
		}

		actor := currentAdminName(r)
		clientIP := ClientIP(r)
		var pause func() func()
		if h != nil {
			pause = h.PauseAgentsForRestore
		}
		probeSkinMu.Lock()
		preBackupPath, err := st.RestoreFromReaderWithCutover(r.Context(), file, backupDir, pause)
		if err != nil {
			probeSkinMu.Unlock()
			if st.DB() == nil {
				log.Printf("[restore] active database unavailable; backup=%q: %v", preBackupPath, err)
				writeErr(w, http.StatusInternalServerError, "活动数据库暂不可用，请检查恢复前快照和服务日志")
				return
			}
			st.RecordAudit(r.Context(), actor, "admin", "backup.restore", header.Filename, err.Error(), clientIP, "fail")
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		// Reload active probe skin before releasing probeSkinMu so concurrent probe purge never
		// inspects or deletes skins belonging to the newly restored database.
		ctx := r.Context()
		if deps.Skins != nil {
			activeSkinID := strings.TrimSpace(st.GetSetting(ctx, store.SettingActiveProbeSkin, ""))
			var act *skin.ActiveSkin
			if activeSkinID != "" {
				var rec store.ProbeSkin
				if err := st.ReadDB().WithContext(ctx).First(&rec, "id = ?", activeSkinID).Error; err == nil {
					if loaded, loadErr := deps.Skins.Load(rec.ID, rec.Kind); loadErr == nil {
						act = loaded
					} else {
						log.Printf("[restore] skip unavailable active probe skin %s: %v", rec.ID, loadErr)
					}
				}
			}
			deps.Skins.Activate(act)
		}
		probeSkinMu.Unlock()

		// --- 切库时已清理旧缓存，节点重新连接后不能再次清空新上报 ---
		// JWT secret was rotated atomically in the restored candidate DB, invalidating pre-restore Web sessions.
		gwCfg := publishGatewaySettings(deps)
		if deps.TLS != nil {
			SyncCustomCertsToTLS(ctx, st, deps.TLS)
		}
		if deps.SubIPCert != nil {
			deps.SubIPCert.Reevaluate(ctx)
		}
		if h != nil {
			h.DisconnectProbeViewers()
		}

		st.RecordAudit(ctx, actor, "admin", "backup.restore", header.Filename, "已热恢复数据库并生成恢复前快照 "+filepath.Base(preBackupPath), clientIP, "ok")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                 true,
			"pre_restore_backup": filepath.Base(preBackupPath),
			"admin_path":         gwCfg.AdminPath,
		})
	})
}
