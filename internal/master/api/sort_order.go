package api

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"

	"gorm.io/gorm"
)

var (
	errStaleOrder = errors.New("排序列表已变更")
	errSameOrder  = errors.New("排序无需更新")
)

type orderRequest struct {
	IDs      []uint `json:"ids"`
	Previous []uint `json:"previous_ids"`
}

// --- 两种列表共用校验和回包，提交及刷新沿用各自的事务入口 ---
func saveListOrder(w http.ResponseWriter, r *http.Request, model any, commit func(func(*gorm.DB) error) error) bool {
	var req orderRequest
	if err := readJSON(r, &req); err != nil || len(req.IDs) == 0 || (req.Previous != nil && len(req.IDs) != len(req.Previous)) {
		writeErr(w, http.StatusBadRequest, "排序列表为空或长度不一致")
		return false
	}
	ranks := make(map[uint]int, len(req.IDs))
	for i, id := range req.IDs {
		if id == 0 || ranks[id] != 0 {
			writeErr(w, http.StatusBadRequest, "排序编号无效或重复")
			return false
		}
		ranks[id] = i + 1
	}
	err := commit(func(tx *gorm.DB) error {
		return req.apply(tx, model, ranks)
	})
	switch {
	case err == nil, errors.Is(err, errSameOrder):
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case errors.Is(err, errStaleOrder):
		writeErr(w, http.StatusConflict, "列表已变更，请刷新后重新排序")
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, http.StatusNotFound, "排序对象已不存在")
	default:
		log.Printf("[api] 保存排序失败: %v", err)
		writeErr(w, http.StatusInternalServerError, "排序保存失败，请重试")
	}
	return err == nil
}

func (req orderRequest) apply(tx *gorm.DB, model any, ranks map[uint]int) error {
	var rows []struct {
		ID        uint
		SortOrder int
	}
	if err := tx.Model(model).Select("id, sort_order").Order("sort_order asc, id asc").Find(&rows).Error; err != nil {
		return err
	}
	// --- 新页面携带移动前的完整顺序，旧客户端仍可只传 ids ---
	if req.Previous != nil && len(rows) != len(req.Previous) {
		return errStaleOrder
	}
	matched := 0
	for i, row := range rows {
		if req.Previous != nil && row.ID != req.Previous[i] {
			return errStaleOrder
		}
		if rank, ok := ranks[row.ID]; ok {
			matched++
			if rank == row.SortOrder {
				delete(ranks, row.ID)
			}
		}
	}
	if matched != len(req.IDs) {
		return gorm.ErrRecordNotFound
	}
	if len(ranks) == 0 {
		// 让测点事务跳过配置同步，接口仍返回成功。
		return errSameOrder
	}

	// --- 按请求顺序分批写入，每行三个参数，任意一批未完整更新则整体回滚 ---
	changed := make([]uint, 0, len(ranks))
	for _, id := range req.IDs {
		if ranks[id] != 0 {
			changed = append(changed, id)
		}
	}
	for batch := range slices.Chunk(changed, 100) {
		args := make([]any, 0, 2*len(batch))
		for _, id := range batch {
			args = append(args, id, ranks[id])
		}
		order := gorm.Expr("CASE id"+strings.Repeat(" WHEN ? THEN ?", len(batch))+" ELSE sort_order END", args...)
		result := tx.Model(model).Where("id IN ?", batch).Update("sort_order", order)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(batch)) {
			return gorm.ErrRecordNotFound
		}
	}
	return nil
}
