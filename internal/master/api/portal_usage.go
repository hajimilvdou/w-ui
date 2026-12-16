package api

import (
	"errors"
	"net/http"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errPortalDenied = errors.New("管理员未开放此功能")

type usageRow struct {
	Label  string `json:"label"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
	Billed int64  `json:"billed"`
}

type usageReport struct {
	Days    []usageRow   `json:"days,omitempty"`
	Lines   []usageRow   `json:"lines,omitempty"`
	History []usageVisit `json:"history,omitempty"`
}

// --- 管理端最近 100 条日账单，免费线路也保留实际传输量。无访问内容或客户端地址 ---
type usageVisit struct {
	Date   string `json:"date"`
	Server string `json:"server"`
	Line   string `json:"line"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
	Billed int64  `json:"billed"`
}

// --- 账号来自当前会话或管理员路由。权限与用量来自同一快照，不返回其他人的明细 ---
func serveUsage(w http.ResponseWriter, r *http.Request, st *store.Store, id uint, session *AuthClaims) {
	days := 7
	switch r.URL.Query().Get("days") {
	case "", "7":
	case "30":
		days = 30
	default:
		writeErr(w, 400, "请选择近 7 天或近 30 天")
		return
	}
	// --- 只本地化系统占位名，实际的服务器名和线路名按原样显示。 ---
	deletedServer, noLine, deletedLine := historicalServer, "未区分线路", historicalInbound
	if r.URL.Query().Get("lang") == "en" {
		deletedServer, noLine, deletedLine = "Deleted server", "Unassigned route", "Deleted node"
	}
	today := time.Now().UTC()
	start := today.AddDate(0, 0, 1-days)
	from, to := start.Format(time.DateOnly), today.Format(time.DateOnly)
	var report usageReport
	err := st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		var user store.User
		q := tx.Model(&store.User{}).Where("id = ?", id)
		if session != nil {
			q = store.UserSessionScope(tx, session.SubjectID, session.Epoch)
		}
		if err := q.Select("portal_access").First(&user).Error; err != nil {
			return err
		}
		if session == nil {
			user.PortalAccess = store.PortalTrend
			if canView(r, "nodes") {
				user.PortalAccess |= store.PortalLines
			}
		}
		if user.PortalAccess&(store.PortalTrend|store.PortalLines) == 0 {
			return errPortalDenied
		}
		usage := func() *gorm.DB { return tx.Where("user_id = ?", id) }
		if session == nil && user.PortalAccess&store.PortalLines != 0 && canView(r, "servers") {
			if err := tx.Table("traffic_dailies AS d").
				Select("d.stat_date AS date, COALESCE(n.name, ?) AS server, CASE WHEN d.inbound_id = 0 THEN ? ELSE COALESCE(i.name, ?) END AS line, d.raw_up_bytes AS up, d.raw_down_bytes AS down, d.billed_bytes AS billed", deletedServer, noLine, deletedLine).
				Joins("LEFT JOIN nodes n ON n.id = d.node_id LEFT JOIN inbounds i ON i.id = d.inbound_id").
				Where("d.user_id = ? AND d.stat_date BETWEEN ? AND ?", id, from, to).
				Order("d.stat_date DESC,d.id DESC").Limit(100).Scan(&report.History).Error; err != nil {
				return err
			}
		}
		var row usageRow
		if user.PortalAccess&store.PortalTrend != 0 {
			byDate := make(map[string]usageRow, days)
			if err := scanUsage(usage(), from, to, "stat_date", userTrafficSums, func() { byDate[row.Label] = row }, &row.Label, &row.Up, &row.Down, &row.Billed); err != nil {
				return err
			}
			for i := 0; i < days; i++ {
				day := start.AddDate(0, 0, i).Format(time.DateOnly)
				item := byDate[day]
				item.Label = day
				report.Days = append(report.Days, item)
			}
		}
		if user.PortalAccess&store.PortalLines != 0 {
			var ids []uint
			var inbound uint
			err := scanUsage(usage().Order("billed_bytes DESC, inbound_id"), from, to, "inbound_id", userTrafficSums, func() {
				ids = append(ids, inbound)
				report.Lines = append(report.Lines, row)
			}, &inbound, &row.Up, &row.Down, &row.Billed)
			if err != nil || len(ids) == 0 {
				return err
			}
			var inbounds []store.Inbound
			if err := tx.Select("id,name").Where("id IN ?", ids).Find(&inbounds).Error; err != nil {
				return err
			}
			names := make(map[uint]string, len(inbounds))
			for _, inb := range inbounds {
				names[inb.ID] = inb.Name
			}
			for i, key := range ids {
				label := names[key]
				if key == 0 {
					label = noLine
				} else if label == "" {
					label = deletedLine
				}
				report.Lines[i].Label = label
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errPortalDenied):
		writeErr(w, 403, err.Error())
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(w, 404, "未找到用户")
	case err != nil:
		writeErr(w, 500, "查询流量明细失败")
	default:
		writeUserDetails(w, 200, report)
	}
}
