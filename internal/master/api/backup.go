package api

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"w-ui/internal/master/store"
)

// --- 本组路由仅挂在主管理员的设置分组下。密码只出现在 POST 请求体中 ---
func registerBackupRoutes(pr chi.Router, deps AdminDeps) {
	st := deps.Store
	pr.Get("/api/backup/schedule", func(w http.ResponseWriter, r *http.Request) {
		plan, err := st.BackupSchedule(r.Context())
		if err != nil {
			writeErr(w, 500, "读取备份计划失败")
			return
		}
		dates, err := st.ScheduledBackups()
		if err != nil {
			writeErr(w, 500, "读取备份目录失败")
			return
		}
		writeUserDetails(w, 200, map[string]any{"schedule": plan, "dates": dates})
	})
	pr.Put("/api/backup/schedule", func(w http.ResponseWriter, r *http.Request) {
		var plan store.BackupSchedule
		if err := readJSON(r, &plan); err != nil {
			writeErr(w, 400, "请检查备份时间和保留份数")
			return
		}
		if err := plan.Validate(); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := st.SetBackupSchedule(r.Context(), plan); err != nil {
			writeErr(w, 500, "保存备份计划失败")
			return
		}
		auditAdmin(r, st, "backup.schedule", "scheduled", fmt.Sprintf("启用 %t，UTC %02d 点，保留 %d 份", plan.Enabled, plan.Hour, plan.Keep))
		writeJSON(w, 200, plan)
	})
	export := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Password string `json:"password"`
			Date     string `json:"date"`
		}
		migrate := r.Method == http.MethodPost
		if migrate && (readJSON(r, &req) != nil || utf8.RuneCountInString(strings.TrimSpace(req.Password)) < 10) {
			writeErr(w, 400, "请设置至少 10 个字符的迁移密码")
			return
		}
		var file *os.File
		var err error
		if req.Date != "" {
			file, err = st.OpenScheduledBackup(req.Date)
			if err != nil {
				writeErr(w, 404, "未找到所选日期的定时备份")
				return
			}
		} else {
			path, backupErr := st.CreateTempBackup(r.Context(), filepath.Join(filepath.Dir(st.DBPath()), "tmp"))
			if backupErr != nil {
				log.Printf("[backup] 生成快照失败: %v", backupErr)
				writeErr(w, 500, "生成备份失败，请检查存储空间和服务日志")
				return
			}
			defer os.Remove(path)
			file, err = os.Open(path)
			if err != nil {
				writeErr(w, 500, "读取备份失败")
				return
			}
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			writeErr(w, 500, "读取备份大小失败")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !migrate {
			auditAdmin(r, st, "backup.download", "w-ui.db", "导出 SQLite 热备份")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="w-ui-backup-%s.db"`, time.Now().Format("20060102-1504")))
			http.ServeContent(w, r, "w-ui.db", info.ModTime(), file)
			return
		}
		if info.Size() > maxBackupUpload {
			writeErr(w, 413, "迁移包支持最大 200 MiB 的数据库")
			return
		}
		stream, err := newMigrationStream(file, req.Password, info.Size())
		if err != nil {
			writeErr(w, 500, "无法加密迁移包")
			return
		}
		auditAdmin(r, st, "backup.export", req.Date, "导出加密迁移包")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="w-ui-migration.wui"`)
		w.Header().Set("Content-Length", strconv.FormatInt(stream.encodedSize(), 10))
		if err := stream.encrypt(w); err != nil {
			log.Printf("[backup] 输出加密包失败: %v", err)
		}
	}
	pr.Get("/api/backup/download", export)
	pr.Post("/api/backup/migration", export)
}
