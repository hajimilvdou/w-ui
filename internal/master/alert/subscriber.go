package alert

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

// --- 节点和用户共用告警规则，每个周期只保留已触发的最高级别 ---
type quotaWatch struct {
	cycle, level string
}

func (w *quotaWatch) advance(cycle string, pct, warning, critical float64) (string, float64) {
	if w.cycle != cycle {
		*w = quotaWatch{cycle: cycle}
	}
	switch {
	case w.level == "critical":
		return "", 0
	case critical > 0 && pct >= critical:
		w.level = "critical"
		return w.level, critical
	case w.level == "" && warning > 0 && pct >= warning:
		w.level = "warning"
		return w.level, warning
	}
	return "", 0
}

type expiryWatch struct {
	expiry string
	window int
}

func (w *expiryWatch) advance(expiry string, days int, thresholds []int) string {
	// --- 阈值不要求有序，只触发最近的一档 ---
	window := 0
	for _, d := range thresholds {
		if d > 0 && days <= d && (window == 0 || d < window) {
			window = d
		}
	}
	if window == 0 || (w.expiry == expiry && w.window <= window) {
		return ""
	}
	*w = expiryWatch{expiry: expiry, window: window}
	if days <= 1 {
		return "critical"
	}
	return "warning"
}

type subscriberWatch struct {
	quota  quotaWatch
	expiry expiryWatch
}

// --- 每批只读告警所需字段，整轮成功后再替换状态，避免中途失败吞掉预警 ---
func (e *Engine) subscriberAlerts(ctx context.Context, now time.Time, rules AlertRules) []Notification {
	e.subMu.Lock()
	defer e.subMu.Unlock()

	next := make(map[uint]subscriberWatch)
	var pending []Notification
	err := e.store.ReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var users []store.User
		return tx.Select("id", "username", "nickname", "plan_id", "expire_at", "traffic_used_bytes",
			"traffic_limit_override", "quota_reset_utc_date", "quota_reset_utc_at").
			Where("enabled = ?", true).
			Preload("Plan", func(plan *gorm.DB) *gorm.DB {
				return plan.Select("id", "name", "traffic_limit_bytes")
			}).FindInBatches(&users, 500, func(_ *gorm.DB, _ int) error {
			for i := range users {
				u := &users[i]
				if u.ExpiredAt(now) {
					continue
				}
				state := e.subscribers[u.ID]
				pending = state.check(u, now, rules, pending)
				if state.expiry.window > 0 || state.quota.level != "" {
					next[u.ID] = state
				}
			}
			return ctx.Err()
		}).Error
	})
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[alert] 读取订阅提醒数据失败: %v", err)
		}
		return nil
	}
	e.subscribers = next
	return pending
}

func (s *subscriberWatch) check(u *store.User, now time.Time, rules AlertRules, pending []Notification) []Notification {
	label := func() string {
		if nickname := strings.TrimSpace(u.Nickname); nickname != "" {
			return fmt.Sprintf("%s (%s)", u.Username, nickname)
		}
		return u.Username
	}
	if u.ExpireAt != nil {
		expiry := u.ExpireAt.UTC()
		// --- 剩余时间向上取整，距离到期还有 7 天零 1 秒时不触发 7 天提醒 ---
		days := int((expiry.Sub(now)-time.Nanosecond)/(24*time.Hour)) + 1
		if level := s.expiry.advance(expiry.Format(time.RFC3339Nano), days, rules.SubExpiryWarnDays); level != "" {
			name := label()
			pending = append(pending, Notification{
				NodeName: u.Username, RuleType: "sub_expiry", Severity: level, Time: now,
				Metric: "sub_expiry_days", Value: fmt.Sprintf("%dd", days),
				Title:   fmt.Sprintf("[订阅到期预警] 用户 %s 将在 %d 天后到期", name, days),
				Message: fmt.Sprintf("订阅用户 %s（套餐：%s）将于 %s 到期（剩余 %d 天）。", name, u.Plan.Name, expiry.Format(time.DateOnly), days),
			})
		}
	} else {
		s.expiry = expiryWatch{}
	}

	limit := u.EffectiveTrafficLimit()
	if limit <= 0 {
		return pending
	}
	// --- 实际清零时刻覆盖手动重置、续期、短月与自定义重置日，旧数据保留日期兼容 ---
	cycle := u.QuotaResetUTCDate
	if u.QuotaResetUTCAt != nil {
		cycle = u.QuotaResetUTCAt.UTC().Format(time.RFC3339Nano)
	}
	pct := float64(u.TrafficUsedBytes) / float64(limit) * 100
	if level, threshold := s.quota.advance(cycle, pct, rules.SubQuotaWarnPct, rules.SubQuotaCritPct); level != "" {
		name := label()
		pending = append(pending, Notification{
			NodeName: u.Username, RuleType: "sub_quota", Severity: level, Time: now,
			Metric: "sub_quota_pct", Value: fmt.Sprintf("%.1f%%", pct),
			Title:   fmt.Sprintf("[订阅流量预警] 用户 %s 流量已用 %.1f%%", name, pct),
			Message: fmt.Sprintf("订阅用户 %s（套餐：%s）当前周期已用 %.2f GB / %.2f GB (%.1f%%)，达到 %.0f%% 预警阈值。", name, u.Plan.Name, float64(u.TrafficUsedBytes)/1073741824, float64(limit)/1073741824, pct, threshold),
		})
	}
	return pending
}
