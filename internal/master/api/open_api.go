package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// --- 对外查询只选交付所需字段，不装载凭据和内部备注。 ---
type userSummary struct {
	ID       uint       `json:"id"`
	Username string     `json:"username"`
	PlanID   uint       `json:"plan_id"`
	PlanName string     `json:"plan_name"`
	Enabled  bool       `json:"enabled"`
	ExpireAt *time.Time `json:"expire_at"`
	Used     int64      `json:"traffic_used_bytes"`
	Limit    int64      `json:"traffic_limit_bytes"`
	Speed    int        `json:"speed_limit_kbps"`
}

func serveUserSummaries(w http.ResponseWriter, db *gorm.DB, single bool) {
	var users []store.User
	err := db.Select("id,username,enabled,plan_id,expire_at,traffic_used_bytes,traffic_limit_override,speed_limit_override").
		Preload("Plan", func(q *gorm.DB) *gorm.DB { return q.Select("id,name,traffic_limit_bytes,speed_limit_kbps") }).
		Order("id").Find(&users).Error
	if err != nil {
		writeErr(w, 500, "user lookup failed")
		return
	}
	rows := make([]userSummary, len(users))
	for i, u := range users {
		rows[i] = userSummary{ID: u.ID, Username: u.Username, PlanID: u.PlanID, PlanName: u.Plan.Name, Enabled: u.Enabled, ExpireAt: u.ExpireAt,
			Used: u.TrafficUsedBytes, Limit: u.EffectiveTrafficLimit(), Speed: u.EffectiveSpeedLimitKbps()}
	}
	if single {
		if len(rows) == 0 {
			writeErr(w, 404, "user not found")
			return
		}
		writeUserDetails(w, 200, rows[0])
		return
	}
	writeUserDetails(w, 200, rows)
}

func openUsers(q openRequest) {
	args := q.r.URL.Query()
	var after uint64
	var err error
	if args.Has("after") {
		after, err = strconv.ParseUint(args.Get("after"), 10, 63)
	}
	limit := 100
	if err == nil && args.Has("limit") {
		limit, err = strconv.Atoi(args.Get("limit"))
	}
	if err != nil || limit < 1 || limit > 200 {
		writeErr(q.w, 400, "invalid after or limit")
		return
	}
	db := q.deps.Store.ReadDB().WithContext(q.r.Context()).Where("id > ?", after).Limit(limit)
	if args.Has("username") {
		db = db.Where("username = ?", args.Get("username"))
	}
	serveUserSummaries(q.w, db, false)
}

func openUser(q openRequest) {
	serveUserSummaries(q.w, q.deps.Store.ReadDB().WithContext(q.r.Context()).Where("id = ?", q.id), true)
}

func openPlans(q openRequest) {
	var plans []struct {
		ID                uint   `json:"id"`
		Name              string `json:"name"`
		DefaultExpireDays int    `json:"default_expire_days"`
		TrafficLimitBytes int64  `json:"traffic_limit_bytes"`
		SpeedLimitKbps    int    `json:"speed_limit_kbps"`
		MaxConnections    int    `json:"max_connections"`
		MaxOnlineIPs      int    `json:"max_online_ips"`
	}
	if err := q.deps.Store.ReadDB().WithContext(q.r.Context()).Model(&store.Plan{}).Order("id").Find(&plans).Error; err != nil {
		writeErr(q.w, 500, "plan lookup failed")
		return
	}
	writeJSON(q.w, 200, plans)
}

func openServers(q openRequest) {
	var servers []struct {
		ID         uint       `json:"id"`
		Name       string     `json:"name"`
		RegionCode string     `json:"region_code"`
		LastSeenAt *time.Time `json:"last_seen_at"`
		Online     bool       `gorm:"-" json:"online"`
	}
	if err := q.deps.Store.ReadDB().WithContext(q.r.Context()).Model(&store.Node{}).Order("id").Find(&servers).Error; err != nil {
		writeErr(q.w, 500, "server lookup failed")
		return
	}
	live := q.deps.Hub.LiveNodeSnapshot(false)
	for i, n := range servers {
		if state := live[n.ID]; state != nil {
			servers[i].Online = state.Online
		}
	}
	writeJSON(q.w, 200, servers)
}

func openTraffic(q openRequest) {
	var nodes []store.Node
	var cycles map[uint]hub.NodeCycleTraffic
	err := q.deps.Store.ReadDB().WithContext(q.r.Context()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Select("id,monthly_quota_bytes,quota_reset_day,traffic_calc_mode,traffic_offset_rx,traffic_offset_tx").Order("id").Find(&nodes).Error; err != nil {
			return err
		}
		var err error
		cycles, err = hub.QueryNodesCycleTraffic(tx, nodes, q.deps.currentTime())
		return err
	})
	if err != nil {
		writeErr(q.w, 500, "traffic lookup failed")
		return
	}
	rows := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		cycle := cycles[n.ID]
		rows = append(rows, map[string]any{"server_id": n.ID, "cycle_start": cycle.CycleStartDate, "used_bytes": cycle.Used, "quota_bytes": n.MonthlyQuotaBytes,
			"rx_bytes": cycle.Rx, "tx_bytes": cycle.Tx, "mode": n.EffectiveTrafficMode()})
	}
	writeJSON(q.w, 200, rows)
}

// --- 写入成功后才同步和审计。写权限不隐含读取密码、订阅或完整资料的权限。 ---
func (q openRequest) committed(u store.User, ids []uint, action string) {
	q.deps.pushCommittedUser(u, ids)
	q.deps.Store.RecordAudit(q.r.Context(), fmt.Sprintf("key#%d", q.keyID), "api", action, fmt.Sprintf("user#%d", u.ID), "", ClientIP(q.r), "ok")
}

func openCreate(q openRequest) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		PlanID   uint   `json:"plan_id"`
		Days     int    `json:"expire_days"`
	}
	if readJSON(q.r, &body) != nil || body.PlanID == 0 || body.Days < 0 || len(body.Password) < 6 || len(body.Password) > 72 {
		writeErr(q.w, 400, "invalid plan_id, expire_days or password")
		return
	}
	name := strings.TrimSpace(body.Username)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		writeErr(q.w, 400, "invalid username")
		return
	}
	u := store.User{Username: name, PlanID: body.PlanID}
	ids, err := provisionUser(q.deps.Store.DB().WithContext(q.r.Context()), &u, body.Password, body.Days, false, nil)
	switch {
	case errors.Is(err, errPlanMissing), errors.Is(err, store.ErrInvalidExpiry):
		writeErr(q.w, 400, "invalid plan or expiry")
	case err != nil && (errors.Is(err, gorm.ErrDuplicatedKey) || strings.Contains(err.Error(), "UNIQUE constraint")):
		writeErr(q.w, 409, "username already exists")
	case err != nil:
		writeErr(q.w, 500, "could not create user")
	default:
		q.committed(u, ids, "user.create")
		writeJSON(q.w, 201, map[string]any{"id": u.ID, "expire_at": u.ExpireAt})
	}
}

func (q openRequest) editUser(action string, change func(*store.User) (map[string]any, error)) {
	var u store.User
	var patch map[string]any
	ids, err := saveUserChange(q.deps.Store.DB().WithContext(q.r.Context()), func(tx *gorm.DB) error {
		if err := tx.Select("id,uuid,enabled,expire_at").First(&u, q.id).Error; err != nil {
			return err
		}
		var err error
		patch, err = change(&u)
		if err != nil {
			return err
		}
		return writeCurrentUser(tx, u, patch)
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeErr(q.w, 404, "user not found")
	case errors.Is(err, errRenewalChanged):
		writeErr(q.w, 409, "expiry changed or account is permanent")
	case errors.Is(err, store.ErrInvalidExpiry):
		writeErr(q.w, 400, "invalid duration")
	case err != nil:
		writeErr(q.w, 500, "could not update user")
	default:
		q.committed(u, ids, action)
		writeJSON(q.w, 200, patch)
	}
}

func openRenew(q openRequest) {
	var body struct {
		Days     int        `json:"days"`
		Expected *time.Time `json:"expected_expire_at"`
	}
	if readJSON(q.r, &body) != nil || body.Days <= 0 || body.Expected == nil {
		writeErr(q.w, 400, "days and expected_expire_at required")
		return
	}
	q.editUser("user.renew", func(u *store.User) (map[string]any, error) {
		// 到期时间既防止重复续期，也防止覆盖管理员的并发调整。续期不能绕过停用权限。
		if u.ExpireAt == nil || !u.ExpireAt.Equal(*body.Expected) {
			return nil, errRenewalChanged
		}
		expiry, err := (planTermEdit{Days: body.Days}).expiry(u.ExpireAt, q.deps.currentTime())
		return map[string]any{"expire_at": expiry}, err
	})
}

func openEnabled(q openRequest) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if readJSON(q.r, &body) != nil || body.Enabled == nil {
		writeErr(q.w, 400, "enabled must be a boolean")
		return
	}
	action := "user.disable"
	if *body.Enabled {
		action = "user.enable"
	}
	q.editUser(action, func(*store.User) (map[string]any, error) { return map[string]any{"enabled": *body.Enabled}, nil })
}
