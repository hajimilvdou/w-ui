package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

// --- 只返回显示名称和计数。按稳定标识比较，改别名不视为删线再加线 ---
type planImpact struct {
	Total        int                                   `json:"total"`
	Added        []string                              `json:"added,omitempty"`
	Removed      []string                              `json:"removed,omitempty"`
	Availability map[sub.ClientFormat]sub.Availability `json:"availability"`
	Members      int64                                 `json:"members,omitempty"`
	Limited      []limitedLine                         `json:"limited,omitempty"`
	ResetDay     int                                   `json:"reset_day,omitempty"`
	Unavailable  bool                                  `json:"unavailable,omitempty"`
}

type limitedLine struct {
	Name        string  `json:"name"`
	Speed       float64 `json:"speed"`
	Connections int     `json:"connections"`
	Quota       float64 `json:"quota"`
}

func compareLines(before, candidates []sub.ProxyNodeIR, plan *store.Plan) (planImpact, error) {
	result := planImpact{Availability: sub.ClientAvailability(candidates)}
	after := sub.ResolveDialers(candidates)
	result.Total = len(after)
	key := func(n sub.ProxyNodeIR) string {
		if n.NodeKey != "" {
			return n.NodeKey
		}
		return n.ID
	}
	diff := func(a, b []sub.ProxyNodeIR) []string {
		found := make(map[string]bool, len(b))
		for _, n := range b {
			found[key(n)] = true
		}
		var names []string
		for _, n := range a {
			if !found[key(n)] {
				names = append(names, n.Name)
			}
		}
		return names
	}
	if before != nil {
		result.Added = diff(after, before)
		result.Removed = diff(before, after)
	}
	if plan.EnforceRules {
		acl, err := plan.NodePolicy()
		if err != nil {
			return planImpact{}, err
		}
		for _, n := range after {
			if !strings.HasPrefix(n.NodeKey, "inb:") {
				continue
			}
			item := acl.Items[n.NodeKey]
			if item.SpeedMbps > 0 || item.MaxConns > 0 || item.QuotaGB > 0 {
				result.Limited = append(result.Limited, limitedLine{Name: n.Name, Speed: item.SpeedMbps, Connections: item.MaxConns, Quota: item.QuotaGB})
			}
		}
	}
	return result, nil
}

// --- 仅允许管理端对比其它套餐。真实用户和拟切换套餐从同一快照读取 ---
func userCompatibility(st *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := parseID(chi.URLParam(r, "id"))
		target := parseID(r.URL.Query().Get("plan_id"))
		var u store.User
		var before, nodes []sub.ProxyNodeIR
		err := st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.Preload("Plan").First(&u, id).Error; err != nil {
				return err
			}
			var err error
			if target != 0 && target != u.PlanID {
				before, err = buildUserNodesIR(tx, &u)
				if err != nil {
					return err
				}
				u.PlanID, u.Plan = target, store.Plan{}
				if err := tx.First(&u.Plan, target).Error; err != nil {
					return err
				}
			}
			nodes, err = selectUserNodes(tx, &u)
			return err
		})
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		result, err := compareLines(before, nodes, &u.Plan)
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		result.ResetDay, _ = u.TrafficResetDay()
		result.Unavailable = target == 0 && !canPullSubscription(&u, time.Now())
		writeUserDetails(w, 200, result)
	}
}

// --- 预览只读，不向服务器发配置。与保存共用字段解析和执行校验 ---
func previewPlanRules(st *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		patch, fields, err := readPlanFields(r)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		var before, after []sub.ProxyNodeIR
		var u store.User
		var members int64
		err = st.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			if err := tx.First(&u.Plan, parseID(chi.URLParam(r, "id"))).Error; err != nil {
				return err
			}
			u.PlanID = u.Plan.ID
			if err := tx.Model(&store.User{}).Where("plan_id = ?", u.PlanID).Count(&members).Error; err != nil {
				return err
			}
			var err error
			before, err = buildUserNodesIR(tx, &u)
			if err != nil {
				return err
			}
			mergePlanRules(&u.Plan, &patch, fields)
			u.Plan.EnforceRules = true
			if err := validateExecution(tx, &u.Plan); err != nil {
				return err
			}
			after, err = selectUserNodes(tx, &u)
			return err
		})
		if err != nil {
			writePlanError(w, err)
			return
		}
		result, err := compareLines(before, after, &u.Plan)
		if err != nil {
			writeSubscriptionReadError(w, err)
			return
		}
		result.Members = members
		writeUserDetails(w, 200, result)
	}
}
