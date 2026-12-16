package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

type subscriptionFetcher func(context.Context, string, string) (string, error)

const externalParsedCount = `CASE WHEN json_valid(parsed_nodes_json) THEN
	CASE WHEN json_type(parsed_nodes_json) = 'array' THEN json_array_length(parsed_nodes_json) END
	END AS parsed_count`

func registerExternalSubRoutes(pr chi.Router, st *store.Store, fetch subscriptionFetcher) {
	// --- 预览与写入共用过滤规则，预览允许返回空列表 ---
	parse := func(ctx context.Context, raw string, tags []string) ([]sub.ProxyNodeIR, error) {
		filter := st.GetSetting(ctx, store.SettingExternalNodeFilter, "剩余|流量|到期|订阅|时间|重置")
		return sub.ParseExternalSubscription(raw, tags, filter)
	}
	prepare := func(w http.ResponseWriter, ctx context.Context, es *store.ExternalSub, tags []string) (int, int) {
		raw := es.URLOrURI
		status := http.StatusBadRequest
		if es.SourceType == "sub_url" {
			status = http.StatusBadGateway
			var err error
			raw, err = fetch(ctx, raw, es.UserAgent)
			if err != nil {
				// --- 上游错误可能包含完整订阅地址和凭据 ---
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					writeErr(w, status, "外部订阅超过 4 MiB，未保存")
				} else {
					writeErr(w, status, "拉取外部订阅失败，请检查订阅地址或稍后重试")
				}
				return 0, 0
			}
		}
		nodes, err := parse(ctx, raw, tags)
		if err != nil {
			writeErr(w, status, err.Error())
			return 0, 0
		}
		if len(nodes) == 0 {
			writeErr(w, status, "未解析到可用节点，请检查订阅内容和过滤规则，原数据未变更")
			return 0, 0
		}
		invalidated := 0
		if es.ID != 0 {
			// --- 拉取成功后才读取旧列表，避免等待上游时占用内存 ---
			var previous store.ExternalSub
			err := st.DB().WithContext(ctx).Select("ParsedNodesJSON").
				Where("id = ? AND updated_at = ?", es.ID, es.UpdatedAt).Take(&previous).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusConflict, "外部订阅已变更或删除，请刷新后重试")
				return 0, 0
			}
			if err == nil {
				invalidated, err = retainExternalRefsWithStats(previous.ParsedNodesJSON, nodes)
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "无法核对原有节点引用，未同步")
				return 0, 0
			}
		} else {
			stampExternalRefVersion(nodes)
		}
		now := time.Now().UTC()
		es.ParsedNodesJSON = sub.MarshalParsedNodes(nodes)
		es.LastSyncAt = &now
		return len(nodes), invalidated
	}

	pr.Get("/api/external-subs", func(w http.ResponseWriter, r *http.Request) {
		db := st.ReadDB().WithContext(r.Context()).Order("id asc")
		if viewOnly(r, "nodes") || r.URL.Query().Get("summary") == "1" {
			// --- 在 SQLite 内计数，列表不加载订阅原文。损坏的旧记录以空值区别于零节点 ---
			var list []struct {
				ID          uint
				Name        string
				SourceType  string
				ParsedCount *int
			}
			const fields = `id, name, source_type, ` + externalParsedCount
			if err := db.Model(&store.ExternalSub{}).Select(fields).Find(&list).Error; err != nil {
				writeErr(w, http.StatusInternalServerError, "读取外部订阅列表失败")
				return
			}
			writeJSON(w, http.StatusOK, list)
			return
		}
		var list []store.ExternalSub
		if err := db.Find(&list).Error; err != nil {
			writeErr(w, http.StatusInternalServerError, "读取外部订阅列表失败")
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	pr.Post("/api/external-subs/parse-preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Raw  string   `json:"raw"`
			Tags []string `json:"tags"`
		}
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		parsed, err := parse(r.Context(), req.Raw, req.Tags)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		reply := map[string]any{"count": len(parsed)}
		if r.URL.Query().Get("summary") != "1" {
			reply["nodes"] = parsed
		}
		writeJSON(w, http.StatusOK, reply)
	})
	pr.Post("/api/external-subs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name       string   `json:"name"`
			SourceType string   `json:"source_type"`
			URLOrURI   string   `json:"url_or_uri"`
			UserAgent  string   `json:"user_agent"`
			Tags       []string `json:"tags"`
		}
		if err := readJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.URLOrURI) == "" {
			writeErr(w, http.StatusBadRequest, "invalid external sub payload")
			return
		}
		switch req.SourceType {
		case "":
			req.SourceType = "manual_uri"
		case "sub_url":
			req.URLOrURI = strings.TrimSpace(req.URLOrURI)
		case "manual_uri", "socks5":
			// --- 保留手工输入的首行空白，确保错误行号与预览一致 ---
		default:
			writeErr(w, http.StatusBadRequest, "外部订阅来源类型无效")
			return
		}
		if req.UserAgent == "" {
			req.UserAgent = "v2rayN"
		}
		tagsB, _ := json.Marshal(req.Tags)
		es := store.ExternalSub{
			Name:       strings.TrimSpace(req.Name),
			SourceType: req.SourceType,
			URLOrURI:   req.URLOrURI,
			UserAgent:  req.UserAgent,
			TagsJSON:   string(tagsB),
			Enabled:    true,
		}
		db := st.DB().WithContext(r.Context())
		summary := r.URL.Query().Get("summary") == "1"
		if r.URL.Query().Get("wizard") == "1" {
			if !summary || len(req.Tags) == 0 || !wizardTag.MatchString(req.Tags[0]) {
				writeErr(w, http.StatusBadRequest, "请使用向导任务标签和摘要回执")
				return
			}
			id, count, err := savedWizardSource(db, es)
			if errors.Is(err, errWizardRecordChanged) {
				writeErr(w, http.StatusConflict, err.Error())
				return
			}
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "无法核对已保存的外部订阅")
				return
			}
			if id != 0 {
				writeJSON(w, http.StatusOK, externalCreateReply(store.ExternalSub{ID: id}, count, true))
				return
			}
		}
		count, _ := prepare(w, r.Context(), &es, req.Tags)
		if count == 0 {
			return
		}
		if err := requireSingleWrite(db.Create(&es)); err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) || strings.Contains(err.Error(), "UNIQUE constraint") {
				writeErr(w, http.StatusBadRequest, "外部订阅名称已存在")
			} else {
				writeErr(w, http.StatusInternalServerError, "保存外部订阅失败")
			}
			return
		}
		writeJSON(w, http.StatusCreated, externalCreateReply(es, count, summary))
	})
	pr.Post("/api/external-subs/{id}/sync", func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		var es store.ExternalSub
		db := st.DB().WithContext(r.Context())
		if err := db.Omit("ParsedNodesJSON").First(&es, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				writeErr(w, http.StatusNotFound, "外部订阅不存在")
			} else {
				writeErr(w, http.StatusInternalServerError, "读取外部订阅失败")
			}
			return
		}
		var tags []string
		if err := json.Unmarshal([]byte(es.TagsJSON), &tags); err != nil {
			writeErr(w, http.StatusInternalServerError, "外部订阅标签异常，未同步")
			return
		}
		count, invalidated := prepare(w, r.Context(), &es, tags)
		if count == 0 {
			return
		}
		// --- 拉取期间不持有写锁，仅当记录仍为原版本时更新 ---
		result := db.Model(&es).Where("updated_at = ?", es.UpdatedAt).Updates(map[string]any{
			"parsed_nodes_json": es.ParsedNodesJSON,
			"last_sync_at":      es.LastSyncAt,
		})
		if result.Error != nil {
			writeErr(w, http.StatusInternalServerError, "保存同步结果失败")
			return
		}
		if result.RowsAffected != 1 {
			writeErr(w, http.StatusConflict, "外部订阅已变更或删除，请刷新后重试")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "parsed_count": count, "invalidated_refs": invalidated})
	})
	pr.Delete("/api/external-subs/{id}", func(w http.ResponseWriter, r *http.Request) {
		result := st.DB().WithContext(r.Context()).Delete(&store.ExternalSub{}, parseID(chi.URLParam(r, "id")))
		if result.Error != nil {
			writeErr(w, http.StatusInternalServerError, "删除外部订阅失败")
			return
		}
		if result.RowsAffected != 1 {
			writeErr(w, http.StatusNotFound, "外部订阅不存在")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

func externalCreateReply(es store.ExternalSub, count int, summary bool) map[string]any {
	reply := map[string]any{"parsed_count": count, "external_sub": es}
	if summary {
		reply["external_sub"] = map[string]uint{"ID": es.ID}
	}
	return reply
}
