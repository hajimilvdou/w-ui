package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
	"w-ui/internal/master/sub"
)

// --- 只读现有遥测与授权快照，既不拨号也不把服务器配置带进响应 ---
type routeHealth struct {
	Name          string   `json:"name"`
	Servers       []string `json:"servers"`
	QuotaWarnings []string `json:"quota_warnings,omitempty"`
	Issues        []string `json:"issues,omitempty"`
	nodes         []uint
	quotas        map[uint]int64
}

type accountHealth struct {
	ID           uint          `json:"id"`
	Username     string        `json:"username"`
	Issues       []string      `json:"issues,omitempty"`
	Lines        []routeHealth `json:"lines,omitempty"`
	Alternatives int           `json:"alternatives"`
	AtRisk       int           `json:"at_risk,omitempty"`
}

type serviceCatalog struct {
	nodes      []store.Node
	entries    []store.Inbound
	chains     []store.ChainRoute
	servers    map[uint]store.Node
	entryByKey map[string]store.Inbound
	transit    map[uint]store.ChainRoute
	dialers    map[string]store.ChainRoute
	live       map[uint]*hub.NodeLiveState
	quotaRisk  map[uint]string
}

func (c *serviceCatalog) load(tx *gorm.DB) error {
	if err := tx.Select("ID", "Name", "MonitorOnly", "ConfigVersion", "PublicHost", "PublicIPv4", "PublicIPv6",
		"MonthlyQuotaBytes", "QuotaResetDay", "TrafficCalcMode", "TrafficOffsetRx", "TrafficOffsetTx").Find(&c.nodes).Error; err != nil {
		return err
	}
	if err := tx.Select("id,node_id,name,tags_json,protocol,listen_port,entry_ip_mode").Where("enabled = ?", true).Order("sort_order,id").Find(&c.entries).Error; err != nil {
		return err
	}
	if err := tx.Omit("ExitPassword", "ExitUsername").Where("enabled = ?", true).Order("id").Find(&c.chains).Error; err != nil {
		return err
	}
	c.servers = make(map[uint]store.Node, len(c.nodes))
	for _, n := range c.nodes {
		c.servers[n.ID] = n
	}
	c.entryByKey = make(map[string]store.Inbound, len(c.entries))
	for _, e := range c.entries {
		c.entryByKey[fmt.Sprintf("inb:%d", e.ID)] = e
	}
	c.transit = make(map[uint]store.ChainRoute)
	c.dialers = make(map[string]store.ChainRoute)
	for _, ch := range c.chains {
		if strings.EqualFold(ch.DeliveryMode, "client_dialer") {
			c.dialers[fmt.Sprintf("chain-%d", ch.ID)] = ch
		} else {
			c.transit[ch.TransitInboundID] = ch
		}
	}
	return nil
}

// --- 一次读完有配额的服务器。只影响备用线路评估，不改变用户授权或实际路由。 ---
func (c *serviceCatalog) assessQuota(tx *gorm.DB, now time.Time) error {
	var ids []uint
	for _, n := range c.nodes {
		if n.MonthlyQuotaBytes > 0 {
			ids = append(ids, n.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	now = now.UTC()
	start := now.AddDate(0, 0, -6).Format(time.DateOnly)
	var rows []store.NodeTrafficDaily
	if err := readTrafficDays(tx.Where("node_id IN ?", ids), now, start, "", "", c.nodes, &rows); err != nil {
		return err
	}
	cycles := hub.ComputeNodesCycleTrafficFromRows(c.nodes, rows, now)
	week := recentNIC(rows, start, now.Format(time.DateOnly))
	c.quotaRisk = make(map[uint]string)
	for _, id := range ids {
		n, cycle := c.servers[id], cycles[id]
		if cycle.Used >= n.MonthlyQuotaBytes {
			c.quotaRisk[id] = n.Name + " 本期配额已用完"
		} else if forecastQuota(n, cycle, week[id], daysUntilResetDay(now, n.QuotaResetDay)).earlyDays > 0 {
			c.quotaRisk[id] = n.Name + " 预计提前用完配额"
		}
	}
	return nil
}

func (c *serviceCatalog) addServer(line *routeHealth, id uint) {
	if id == 0 || slices.Contains(line.nodes, id) {
		return
	}
	n, live := c.servers[id], c.live[id]
	line.nodes = append(line.nodes, id)
	line.Servers = append(line.Servers, n.Name)
	switch {
	case n.MonitorOnly:
		line.Issues = append(line.Issues, n.Name+" 仅监控，请启用代理服务")
	case live == nil || !live.Online:
		line.Issues = append(line.Issues, n.Name+" 离线，请检查 Agent")
	case live.LastConfigError != "":
		line.Issues = append(line.Issues, n.Name+" 配置下发失败，请在服务器管理重新同步")
	case live.AppliedConfigVersion < n.ConfigVersion:
		line.Issues = append(line.Issues, n.Name+" 正在等待配置同步")
	}
	if risk := c.quotaRisk[id]; risk != "" {
		line.QuotaWarnings = append(line.QuotaWarnings, risk)
	}
}

// --- 每种套餐只计算一次。服务端转发在入口扣量，客户端链还要检查落地账号额度 ---
func (c *serviceCatalog) routes(u *store.User) ([]routeHealth, error) {
	acl, err := u.NodePolicy()
	if err != nil {
		return nil, err
	}
	items, err := projectUserNodes(u, acl, c.entries, c.chains, c.nodes, nil)
	if err != nil {
		return nil, err
	}
	limits := acl.NodeLimits(c.entries)
	var lines []routeHealth
	for _, ir := range sub.ResolveDialers(items) {
		key := ir.NodeKey
		client, dialer := c.dialers[ir.ID]
		if dialer {
			key = ir.DialerKey
		}
		entry := c.entryByKey[key]
		line := routeHealth{Name: ir.Name}
		c.addServer(&line, entry.NodeID)
		c.addServer(&line, c.transit[entry.ID].LandingNodeID)
		c.addServer(&line, client.LandingNodeID)
		if limits != nil {
			for _, id := range []uint{entry.ID, client.LandingInboundID} {
				if quota := limits.Lines[id].QuotaBytes; quota > 0 {
					if line.quotas == nil {
						line.quotas = make(map[uint]int64)
					}
					line.quotas[id] = quota
				}
			}
		}
		lines = append(lines, line)
	}
	return lines, nil
}

func inspectAccounts(tx *gorm.DB, live map[uint]*hub.NodeLiveState, userID, serverID uint, now time.Time) ([]accountHealth, error) {
	catalog := serviceCatalog{live: live}
	if err := catalog.load(tx); err != nil {
		return nil, err
	}
	var users []store.User
	var usage []store.LineUsage
	query := tx.Select("id,username,plan_id,enabled,sub_enabled,expire_at,traffic_used_bytes,traffic_limit_override").Preload("Plan").Order("id")
	meter := tx.Model(&store.LineUsage{})
	if userID != 0 {
		query = query.Where("id = ?", userID)
		meter = meter.Where("user_id = ?", userID)
	} else {
		if _, ok := catalog.servers[serverID]; !ok {
			return nil, gorm.ErrRecordNotFound
		}
		if err := catalog.assessQuota(tx, now); err != nil {
			return nil, err
		}
		query = query.Where("enabled = ?", true)
	}
	if err := query.Find(&users).Error; err != nil {
		return nil, err
	}
	if userID != 0 && len(users) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if err := meter.Find(&usage).Error; err != nil {
		return nil, err
	}
	used := make(map[[2]uint]int64, len(usage))
	for _, row := range usage {
		used[[2]uint{row.UserID, row.InboundID}] = row.BilledBytes
	}

	plans := make(map[uint][]routeHealth)
	out := make([]accountHealth, 0)
	for i := range users {
		u := &users[i]
		if serverID != 0 && u.IsBlockedAt(now) {
			continue
		}
		report := accountHealth{ID: u.ID, Username: u.Username}
		switch {
		case !u.Enabled:
			report.Issues = append(report.Issues, "账号已停用，请在用户管理启用")
		case u.ExpiredAt(now):
			report.Issues = append(report.Issues, "套餐已到期，请续期")
		case u.IsBlockedAt(now):
			report.Issues = append(report.Issues, "本期流量已用完，请调整额度或等待重置")
		}
		if !u.SubEnabled {
			report.Issues = append(report.Issues, "订阅已关闭，已导入的配置仍可能可用")
		}
		lines, ok := plans[u.PlanID]
		if !ok {
			var err error
			lines, err = catalog.routes(u)
			plans[u.PlanID] = lines
			if err != nil {
				if serverID != 0 {
					continue
				}
				report.Issues = append(report.Issues, "套餐配置无效，请检查套餐及线路授权")
			}
		}
		for _, line := range lines {
			exhausted := false
			for id, quota := range line.quotas {
				if used[[2]uint{u.ID, id}] >= quota {
					exhausted = true
					break
				}
			}
			if serverID != 0 {
				if exhausted {
					continue
				}
				if !slices.Contains(line.nodes, serverID) {
					if len(line.Issues) == 0 {
						if len(line.QuotaWarnings) > 0 {
							report.AtRisk++
						} else {
							report.Alternatives++
						}
					}
					continue
				}
			} else if exhausted {
				line.Issues = append(slices.Clone(line.Issues), "单线流量已用完，请换线或调整套餐")
			}
			report.Lines = append(report.Lines, line)
		}
		if userID != 0 || len(report.Lines) > 0 {
			out = append(out, report)
		}
	}
	return out, nil
}

func registerDiagnostics(pr chi.Router, deps AdminDeps) {
	serve := func(w http.ResponseWriter, r *http.Request, userID, serverID uint) {
		if userID == 0 && serverID == 0 {
			writeErr(w, 400, "编号无效")
			return
		}
		live := deps.Hub.LiveNodeSnapshot(false)
		var reports []accountHealth
		err := deps.Store.ReadDB().WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
			var err error
			reports, err = inspectAccounts(tx, live, userID, serverID, time.Now())
			return err
		})
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			writeErr(w, 404, "找不到该用户或服务器")
		case err != nil:
			writeErr(w, 500, "读取线路状态失败")
		case userID != 0:
			if !subscriptionServiceEnabled(r.Context(), deps.Store) {
				reports[0].Issues = append(reports[0].Issues, "全站订阅已关闭，请联系主管理员检查订阅设置")
			}
			writeUserDetails(w, 200, reports[0])
		default:
			writeUserDetails(w, 200, reports)
		}
	}
	pr.Get("/api/users/{id}/diagnosis", func(w http.ResponseWriter, r *http.Request) { serve(w, r, parseID(chi.URLParam(r, "id")), 0) })
	pr.Get("/api/nodes/{id}/impact", func(w http.ResponseWriter, r *http.Request) { serve(w, r, 0, parseID(chi.URLParam(r, "id"))) })
}
