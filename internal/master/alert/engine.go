package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"w-ui/internal/master/hub"
	"w-ui/internal/master/store"
)

// ==================== CONFIG SCHEMA ====================

type TelegramChannel struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
	APIBase  string `json:"api_base"` // Default: https://api.telegram.org
}

type WebhookChannel struct {
	Enabled      bool   `json:"enabled"`
	URL          string `json:"url"`
	Method       string `json:"method"`        // POST | GET
	HeadersJSON  string `json:"headers_json"`  // Optional JSON object of headers
	BodyTemplate string `json:"body_template"` // Optional template with {{title}}, {{message}}, {{node}}, {{metric}}, {{value}}, {{level}}, {{time}}
}

type SMTPChannel struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	To       string `json:"to"` // Comma-separated recipients
	UseTLS   bool   `json:"use_tls"`
}

type BarkChannel struct {
	Enabled   bool   `json:"enabled"`
	ServerURL string `json:"server_url"` // Default: https://api.day.app
	DeviceKey string `json:"device_key"`
	Sound     string `json:"sound"`
}

type WeComChannel struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
}

type FeishuChannel struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
	Secret     string `json:"secret"`
}

type DingTalkChannel struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
	Secret     string `json:"secret"`
}

type AlertChannels struct {
	Telegram TelegramChannel `json:"telegram"`
	Webhook  WebhookChannel  `json:"webhook"`
	SMTP     SMTPChannel     `json:"smtp"`
	Bark     BarkChannel     `json:"bark"`
	WeCom    WeComChannel    `json:"wecom"`
	Feishu   FeishuChannel   `json:"feishu"`
	DingTalk DingTalkChannel `json:"dingtalk"`
}

type AlertRules struct {
	OfflineEnabled    bool    `json:"offline_enabled"`
	OfflineGraceSec   int     `json:"offline_grace_sec"`
	NotifyRecovery    bool    `json:"notify_recovery"`
	ResourceEnabled   bool    `json:"resource_enabled"`
	CPUThreshold      float64 `json:"cpu_threshold"`
	MemThreshold      float64 `json:"mem_threshold"`
	DiskThreshold     float64 `json:"disk_threshold"`
	LoadThreshold     float64 `json:"load_threshold"` // 0 = disabled
	SustainSec        int     `json:"sustain_sec"`
	CooldownMin       int     `json:"cooldown_min"`
	TrafficEnabled    bool    `json:"traffic_enabled"`
	TrafficWarnPct    float64 `json:"traffic_warn_pct"`
	TrafficCritPct    float64 `json:"traffic_crit_pct"`
	ExpiryEnabled     bool    `json:"expiry_enabled"`
	ExpiryWarnDays    []int   `json:"expiry_warn_days"`
	SubAlertsEnabled  bool    `json:"sub_alerts_enabled"`
	SubExpiryWarnDays []int   `json:"sub_expiry_warn_days"`
	SubQuotaWarnPct   float64 `json:"sub_quota_warn_pct"`
	SubQuotaCritPct   float64 `json:"sub_quota_crit_pct"`
}

type AlertConfig struct {
	Enabled  bool          `json:"enabled"`
	Rules    AlertRules    `json:"rules"`
	Channels AlertChannels `json:"channels"`
}

// DefaultConfig returns sensible out-of-box alert defaults.
func DefaultConfig() AlertConfig {
	return AlertConfig{
		Enabled: false,
		Rules: AlertRules{
			OfflineEnabled:    true,
			OfflineGraceSec:   60,
			NotifyRecovery:    true,
			ResourceEnabled:   true,
			CPUThreshold:      90,
			MemThreshold:      90,
			DiskThreshold:     90,
			LoadThreshold:     0,
			SustainSec:        180,
			CooldownMin:       30,
			TrafficEnabled:    true,
			TrafficWarnPct:    80,
			TrafficCritPct:    95,
			ExpiryEnabled:     true,
			ExpiryWarnDays:    []int{7, 3, 1},
			SubAlertsEnabled:  true,
			SubExpiryWarnDays: []int{7, 3, 1},
			SubQuotaWarnPct:   80,
			SubQuotaCritPct:   95,
		},
		Channels: AlertChannels{
			Telegram: TelegramChannel{APIBase: "https://api.telegram.org"},
			Webhook:  WebhookChannel{Method: "POST"},
			SMTP:     SMTPChannel{Port: 465, UseTLS: true},
			Bark:     BarkChannel{ServerURL: "https://api.day.app"},
		},
	}
}

// LoadConfig reads AlertConfig from SystemSetting merged with safe defaults.
func LoadConfig(ctx context.Context, st *store.Store) AlertConfig {
	cfg := DefaultConfig()
	if st == nil {
		return cfg
	}
	raw := strings.TrimSpace(st.GetSetting(ctx, store.SettingAlertConfigJSON, ""))
	if raw == "" || raw == "{}" {
		return cfg
	}
	_ = json.Unmarshal([]byte(raw), &cfg)
	if cfg.Rules.OfflineGraceSec <= 0 {
		cfg.Rules.OfflineGraceSec = 60
	}
	if cfg.Rules.SustainSec <= 0 {
		cfg.Rules.SustainSec = 180
	}
	if cfg.Rules.CooldownMin <= 0 {
		cfg.Rules.CooldownMin = 30
	}
	if len(cfg.Rules.SubExpiryWarnDays) == 0 {
		cfg.Rules.SubExpiryWarnDays = []int{7, 3, 1}
	}
	if cfg.Rules.SubQuotaWarnPct <= 0 {
		cfg.Rules.SubQuotaWarnPct = 80
	}
	if cfg.Rules.SubQuotaCritPct <= 0 {
		cfg.Rules.SubQuotaCritPct = 95
	}
	if cfg.Channels.Telegram.APIBase == "" {
		cfg.Channels.Telegram.APIBase = "https://api.telegram.org"
	}
	if cfg.Channels.Webhook.Method == "" {
		cfg.Channels.Webhook.Method = "POST"
	}
	if cfg.Channels.SMTP.Port <= 0 {
		cfg.Channels.SMTP.Port = 465
	}
	if cfg.Channels.Bark.ServerURL == "" {
		cfg.Channels.Bark.ServerURL = "https://api.day.app"
	}
	return cfg
}

// SaveConfig persists AlertConfig JSON into SystemSetting.
func SaveConfig(ctx context.Context, st *store.Store, cfg AlertConfig) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return st.SetSetting(ctx, store.SettingAlertConfigJSON, string(b))
}

// ==================== ALERT MESSAGE & ENGINE ====================

type Notification struct {
	NodeID   uint
	NodeName string
	RuleType string // offline | recovery | resource | traffic | expiry | sub_expiry | sub_quota | test
	Severity string // info | warning | critical | resolved
	Metric   string
	Value    string
	Title    string
	Message  string
	Time     time.Time
}

type nodeWatchState struct {
	seenOnline      bool
	offlineAlerted  bool
	offlineStartAt  time.Time
	breachSince     map[string]time.Time
	lastMetricAlert map[string]time.Time
	trafficCycle    string
	trafficLevel    string
	expiryDedup     map[string]bool
}

// Engine evaluates probe node & subscriber states on a 15-second tick and dispatches multi-channel notifications.
type Engine struct {
	store      *store.Store
	hub        *hub.Hub
	httpClient *http.Client

	mu       sync.Mutex
	states   map[uint]*nodeWatchState
	subDedup map[string]bool
}

func NewEngine(st *store.Store, h *hub.Hub) *Engine {
	return &Engine{
		store: st,
		hub:   h,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		states:   make(map[uint]*nodeWatchState),
		subDedup: make(map[string]bool),
	}
}

// Run 每 15 秒检查一次告警，退出前等待所有发送任务停止。
func (e *Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	e.run(ctx, ticker.C)
}

const (
	dispatchWorkers   = 8
	dispatchQueueSize = 64
)

type dispatchJob struct {
	channels     *AlertChannels
	notification Notification
}

func (e *Engine) run(ctx context.Context, ticks <-chan time.Time) {
	jobs := make(chan dispatchJob, dispatchQueueSize)
	var workers sync.WaitGroup
	for range dispatchWorkers {
		workers.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				e.dispatchAll(ctx, *job.channels, job.notification)
			}
		})
	}
	defer func() {
		close(jobs)
		workers.Wait()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			e.evaluate(ctx, time.Now().UTC(), jobs)
		}
	}
}

func (e *Engine) stateFor(nodeID uint) *nodeWatchState {
	st, ok := e.states[nodeID]
	if !ok {
		st = &nodeWatchState{
			breachSince:     make(map[string]time.Time),
			lastMetricAlert: make(map[string]time.Time),
			expiryDedup:     make(map[string]bool),
		}
		e.states[nodeID] = st
	}
	return st
}

// EvaluateOnce executes one deterministic evaluation cycle synchronously (exported for unit tests).
func (e *Engine) EvaluateOnce(ctx context.Context, now time.Time) {
	e.evaluate(ctx, now, nil)
}

func (e *Engine) evaluate(ctx context.Context, now time.Time, jobs chan<- dispatchJob) {
	if e.store == nil || e.hub == nil {
		return
	}
	cfg := LoadConfig(ctx, e.store)
	if !cfg.Enabled {
		return
	}

	nodes, cycleTraffic, err := hub.LoadNodeUsage(e.store.ReadDB().WithContext(ctx), now, cfg.Rules.TrafficEnabled)
	if err != nil && ctx.Err() == nil {
		log.Printf("[alert] 读取节点或配额失败，跳过不可用的检查: %v", err)
	}
	if len(nodes) == 0 || ctx.Err() != nil {
		return
	}

	liveMap := e.hub.AlertSnapshot()

	var toDispatch []Notification
	liveNodeIDs := make(map[uint]struct{}, len(nodes))

	e.mu.Lock()
	for _, n := range nodes {
		liveNodeIDs[n.ID] = struct{}{}
		ws := e.stateFor(n.ID)
		lv := liveMap[n.ID]
		online := lv.Online

		// 1. Offline & Recovery evaluation.
		if online {
			if ws.offlineAlerted && cfg.Rules.OfflineEnabled && cfg.Rules.NotifyRecovery {
				downDur := now.Sub(ws.offlineStartAt).Round(time.Second)
				toDispatch = append(toDispatch, Notification{
					NodeID:   n.ID,
					NodeName: n.Name,
					RuleType: "recovery",
					Severity: "resolved",
					Metric:   "status",
					Value:    "online",
					Title:    fmt.Sprintf("[恢复] 节点 %s 已重新上线", n.Name),
					Message:  fmt.Sprintf("服务器 %s (%s) 已恢复在线，本次离线时长 %s。", n.Name, n.RegionCode, downDur.String()),
					Time:     now,
				})
			}
			ws.seenOnline = true
			ws.offlineAlerted = false
			ws.offlineStartAt = time.Time{}
		} else if cfg.Rules.OfflineEnabled && ws.seenOnline {
			if ws.offlineStartAt.IsZero() {
				if !lv.OfflineSince.IsZero() {
					ws.offlineStartAt = lv.OfflineSince
				} else {
					ws.offlineStartAt = now
				}
			}
			grace := time.Duration(cfg.Rules.OfflineGraceSec) * time.Second
			if !ws.offlineAlerted && now.Sub(ws.offlineStartAt) >= grace {
				ws.offlineAlerted = true
				toDispatch = append(toDispatch, Notification{
					NodeID:   n.ID,
					NodeName: n.Name,
					RuleType: "offline",
					Severity: "critical",
					Metric:   "status",
					Value:    "offline",
					Title:    fmt.Sprintf("[离线告警] 节点 %s 连接中断", n.Name),
					Message:  fmt.Sprintf("服务器 %s (%s) 已离线超过 %d 秒，请及时排查网络或服务状态。", n.Name, n.RegionCode, cfg.Rules.OfflineGraceSec),
					Time:     now,
				})
			}
		}

		// 2. Resource Load Threshold evaluation (CPU / RAM / Disk / Load1).
		if online && cfg.Rules.ResourceEnabled {
			t := lv
			var memPct, diskPct float64
			if t.MemTotal > 0 {
				memPct = float64(t.MemUsed) / float64(t.MemTotal) * 100.0
			}
			if t.DiskTotal > 0 {
				diskPct = float64(t.DiskUsed) / float64(t.DiskTotal) * 100.0
			}
			checks := []struct {
				key   string
				label string
				val   float64
				limit float64
				unit  string
			}{
				{"cpu", "CPU 使用率", t.CPUPercent, cfg.Rules.CPUThreshold, "%"},
				{"mem", "内存占用率", memPct, cfg.Rules.MemThreshold, "%"},
				{"disk", "硬盘占用率", diskPct, cfg.Rules.DiskThreshold, "%"},
				{"load", "1分钟系统负载", t.Load1, cfg.Rules.LoadThreshold, ""},
			}
			sustain := time.Duration(cfg.Rules.SustainSec) * time.Second
			cooldown := time.Duration(cfg.Rules.CooldownMin) * time.Minute

			for _, ck := range checks {
				if ck.limit <= 0 {
					delete(ws.breachSince, ck.key)
					continue
				}
				if ck.val >= ck.limit {
					since, exists := ws.breachSince[ck.key]
					if !exists {
						ws.breachSince[ck.key] = now
						since = now
					}
					if now.Sub(since) >= sustain {
						last := ws.lastMetricAlert[ck.key]
						if last.IsZero() || now.Sub(last) >= cooldown {
							ws.lastMetricAlert[ck.key] = now
							valStr := fmt.Sprintf("%.1f%s", ck.val, ck.unit)
							limStr := fmt.Sprintf("%.1f%s", ck.limit, ck.unit)
							toDispatch = append(toDispatch, Notification{
								NodeID:   n.ID,
								NodeName: n.Name,
								RuleType: "resource",
								Severity: "warning",
								Metric:   ck.key,
								Value:    valStr,
								Title:    fmt.Sprintf("[资源预警] %s %s 达到 %s", n.Name, ck.label, valStr),
								Message:  fmt.Sprintf("服务器 %s (%s) %s 持续 %d 秒高于阈值 %s（当前 %s）。", n.Name, n.RegionCode, ck.label, cfg.Rules.SustainSec, limStr, valStr),
								Time:     now,
							})
						}
					}
				} else {
					delete(ws.breachSince, ck.key)
				}
			}
		}

		// 3. Monthly Traffic Quota Alerting (cycle-accurate).
		if ct, available := cycleTraffic[n.ID]; available && n.MonthlyQuotaBytes > 0 {
			used := ct.Used
			pct := float64(used) / float64(n.MonthlyQuotaBytes) * 100.0
			// --- 每个周期只允许升级，校正后回落不补发低级别预警 ---
			if ws.trafficCycle != ct.CycleStartDate {
				ws.trafficCycle, ws.trafficLevel = ct.CycleStartDate, ""
			}
			type tLevel struct {
				severity string
				thresh   float64
			}
			levels := []tLevel{
				{"critical", cfg.Rules.TrafficCritPct},
				{"warning", cfg.Rules.TrafficWarnPct},
			}
			for _, lvDef := range levels {
				if lvDef.thresh <= 0 || pct < lvDef.thresh {
					continue
				}
				if ws.trafficLevel == "critical" || ws.trafficLevel == lvDef.severity {
					break
				}
				ws.trafficLevel = lvDef.severity
				toDispatch = append(toDispatch, Notification{
					NodeID:   n.ID,
					NodeName: n.Name,
					RuleType: "traffic",
					Severity: lvDef.severity,
					Metric:   "monthly_traffic",
					Value:    fmt.Sprintf("%.1f%%", pct),
					Title:    fmt.Sprintf("[流量预警] %s 本周期配额已用 %.1f%%", n.Name, pct),
					Message:  fmt.Sprintf("服务器 %s (%s) 本周期流量已消耗 %.2f GB / %.2f GB (%.1f%%)，达到 %.0f%% 告警阈值。", n.Name, n.RegionCode, float64(used)/1073741824.0, float64(n.MonthlyQuotaBytes)/1073741824.0, pct, lvDef.thresh),
					Time:     now,
				})
				break
			}
		}

		// 4. VPS Billing Expiry Countdown Alerting (deduplicated per expiry date + threshold to stop daily spam).
		if cfg.Rules.ExpiryEnabled && n.BillingExpireAt != nil && len(cfg.Rules.ExpiryWarnDays) > 0 {
			val := hub.ComputeNodeAssetValuation(n, nil, now)
			if val.ExpireDays != nil && *val.ExpireDays >= 0 {
				daysLeft := *val.ExpireDays
				warnDays := append([]int(nil), cfg.Rules.ExpiryWarnDays...)
				sort.Ints(warnDays)
				expDateKey := val.ExpireDate
				if expDateKey == "" {
					expDateKey = n.BillingExpireAt.UTC().Format("2006-01-02")
				}
				if len(ws.expiryDedup) > 32 {
					clear(ws.expiryDedup)
				}
				for _, wd := range warnDays {
					if wd > 0 && daysLeft <= wd {
						dedupKey := fmt.Sprintf("%s:%d", expDateKey, wd)
						if !ws.expiryDedup[dedupKey] {
							ws.expiryDedup[dedupKey] = true
							sev := "warning"
							if daysLeft <= 1 {
								sev = "critical"
							}
							toDispatch = append(toDispatch, Notification{
								NodeID:   n.ID,
								NodeName: n.Name,
								RuleType: "expiry",
								Severity: sev,
								Metric:   "expiry_days",
								Value:    fmt.Sprintf("%dd", daysLeft),
								Title:    fmt.Sprintf("[到期提醒] %s 将在 %d 天后到期", n.Name, daysLeft),
								Message:  fmt.Sprintf("服务器 %s (%s) 续费到期日为 %s（剩余 %d 天），请留意及时续费以免停机。", n.Name, n.RegionCode, val.ExpireDate, daysLeft),
								Time:     now,
							})
						}
						break
					}
				}
			}
		}
	}
	// Prune watch state for deleted nodes.
	for nid := range e.states {
		if _, ok := liveNodeIDs[nid]; !ok {
			delete(e.states, nid)
		}
	}
	e.mu.Unlock()

	// 5. Subscriber Expiry & Traffic Quota Alerting (U11).
	if cfg.Rules.SubAlertsEnabled {
		var users []store.User
		if err := e.store.ReadDB().WithContext(ctx).Preload("Plan").Where("enabled = ?", true).Find(&users).Error; err == nil && len(users) > 0 {
			monthKey := now.Format("2006-01")
			warnDays := append([]int(nil), cfg.Rules.SubExpiryWarnDays...)
			sort.Ints(warnDays)

			e.mu.Lock()
			if e.subDedup == nil {
				e.subDedup = make(map[string]bool)
			}
			if len(e.subDedup) > 5000 {
				clear(e.subDedup)
			}
			for _, u := range users {
				label := u.Username
				if strings.TrimSpace(u.Nickname) != "" {
					label = fmt.Sprintf("%s (%s)", u.Username, strings.TrimSpace(u.Nickname))
				}
				// 5a. Subscriber Expiry Warning (deduplicated per expiry date + threshold)
				if u.ExpireAt != nil && len(warnDays) > 0 {
					rem := u.ExpireAt.UTC().Sub(now)
					if rem >= 0 {
						daysLeft := int(rem.Hours() / 24)
						expKey := u.ExpireAt.UTC().Format("2006-01-02")
						for _, wd := range warnDays {
							if wd > 0 && daysLeft <= wd {
								dk := fmt.Sprintf("sub_exp:%d:%s:%d", u.ID, expKey, wd)
								if !e.subDedup[dk] {
									e.subDedup[dk] = true
									sev := "warning"
									if daysLeft <= 1 {
										sev = "critical"
									}
									toDispatch = append(toDispatch, Notification{
										NodeID:   0,
										NodeName: u.Username,
										RuleType: "sub_expiry",
										Severity: sev,
										Metric:   "sub_expiry_days",
										Value:    fmt.Sprintf("%dd", daysLeft),
										Title:    fmt.Sprintf("[订阅到期预警] 用户 %s 将在 %d 天后到期", label, daysLeft),
										Message:  fmt.Sprintf("订阅用户 %s（套餐：%s）将于 %s 到期（剩余 %d 天）。", label, u.Plan.Name, expKey, daysLeft),
										Time:     now,
									})
								}
								break
							}
						}
					}
				}
				// 5b. Subscriber Traffic Quota Warning
				limit := u.EffectiveTrafficLimit()
				if limit > 0 {
					pct := float64(u.TrafficUsedBytes) / float64(limit) * 100.0
					type qLevel struct {
						tag      string
						severity string
						thresh   float64
					}
					levels := []qLevel{
						{"crit", "critical", cfg.Rules.SubQuotaCritPct},
						{"warn", "warning", cfg.Rules.SubQuotaWarnPct},
					}
					for _, lvDef := range levels {
						if lvDef.thresh <= 0 || pct < lvDef.thresh {
							continue
						}
						dk := fmt.Sprintf("sub_quota:%d:%s:%s", u.ID, monthKey, lvDef.tag)
						if e.subDedup[dk] {
							break
						}
						e.subDedup[dk] = true
						toDispatch = append(toDispatch, Notification{
							NodeID:   0,
							NodeName: u.Username,
							RuleType: "sub_quota",
							Severity: lvDef.severity,
							Metric:   "sub_quota_pct",
							Value:    fmt.Sprintf("%.1f%%", pct),
							Title:    fmt.Sprintf("[订阅流量预警] 用户 %s 流量已用 %.1f%%", label, pct),
							Message:  fmt.Sprintf("订阅用户 %s（套餐：%s）当前周期已用 %.2f GB / %.2f GB (%.1f%%)，达到 %.0f%% 预警阈值。", label, u.Plan.Name, float64(u.TrafficUsedBytes)/1073741824.0, float64(limit)/1073741824.0, pct, lvDef.thresh),
							Time:     now,
						})
						break
					}
				}
			}
			e.mu.Unlock()
		}
	}

	// --- 去重已生效，不能丢弃排队中的通知。释放状态锁后再等待队列空位 ---
	for _, notif := range toDispatch {
		if jobs == nil {
			e.dispatchAll(ctx, cfg.Channels, notif)
			continue
		}
		select {
		case jobs <- dispatchJob{channels: &cfg.Channels, notification: notif}:
		case <-ctx.Done():
			return
		}
	}
}

// TestResult reports outcome of testing one notification channel.
type TestResult struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// SendTest sends a test notification to a single named channel (or all enabled channels when channel == "" / "all").
func (e *Engine) SendTest(ctx context.Context, channel string, cfg AlertConfig) []TestResult {
	notif := Notification{
		NodeID:   0,
		NodeName: "Master",
		RuleType: "test",
		Severity: "info",
		Metric:   "test",
		Value:    "ok",
		Title:    "[探针测试通知] 告警通道连通性测试成功",
		Message:  "这是一条来自服务器监控平台的测试消息，说明您的告警推送通道配置正确、可以正常接收离线/负载/流量与到期预警。",
		Time:     time.Now().UTC(),
	}
	ch := strings.ToLower(strings.TrimSpace(channel))
	var targets []string
	if ch == "" || ch == "all" {
		targets = enabledChannelNames(cfg.Channels)
	} else {
		targets = []string{ch}
	}
	results := make([]TestResult, 0, len(targets))
	for _, name := range targets {
		err := e.sendChannel(ctx, name, cfg.Channels, notif)
		tr := TestResult{Channel: name, OK: err == nil}
		if err != nil {
			tr.Error = err.Error()
		}
		e.recordEvent(ctx, notif, name, err)
		results = append(results, tr)
	}
	return results
}

func enabledChannelNames(c AlertChannels) []string {
	var out []string
	if c.Telegram.Enabled {
		out = append(out, "telegram")
	}
	if c.Webhook.Enabled {
		out = append(out, "webhook")
	}
	if c.SMTP.Enabled {
		out = append(out, "smtp")
	}
	if c.Bark.Enabled {
		out = append(out, "bark")
	}
	if c.WeCom.Enabled {
		out = append(out, "wecom")
	}
	if c.Feishu.Enabled {
		out = append(out, "feishu")
	}
	if c.DingTalk.Enabled {
		out = append(out, "dingtalk")
	}
	return out
}

func (e *Engine) dispatchAll(ctx context.Context, chs AlertChannels, notif Notification) {
	names := enabledChannelNames(chs)
	if len(names) == 0 {
		e.recordEvent(ctx, notif, "none", errors.New("no enabled notification channel"))
		return
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		// --- 单个通道超时不影响其他通道和本地事件写入 ---
		sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := e.sendChannel(sendCtx, name, chs, notif)
		cancel()
		if err != nil {
			log.Printf("[alert] channel=%s node=%s rule=%s failed: %v", name, notif.NodeName, notif.RuleType, err)
		}
		e.recordEvent(ctx, notif, name, err)
	}
}

func (e *Engine) recordEvent(ctx context.Context, n Notification, channel string, err error) {
	if e.store == nil {
		return
	}
	ev := store.AlertEvent{
		NodeID:   n.NodeID,
		NodeName: n.NodeName,
		RuleType: n.RuleType,
		Severity: n.Severity,
		Title:    n.Title,
		Message:  n.Message,
		Channel:  channel,
		Status:   "sent",
	}
	if err != nil {
		ev.Status = "failed"
		ev.Error = err.Error()
	}
	if err := e.store.DB().WithContext(ctx).Create(&ev).Error; err != nil && ctx.Err() == nil {
		log.Printf("[alert] 保存告警事件失败 node_id=%d rule=%s channel=%s: %v", n.NodeID, n.RuleType, channel, err)
	}
}

func (e *Engine) sendChannel(ctx context.Context, name string, chs AlertChannels, n Notification) error {
	switch name {
	case "telegram":
		return e.sendTelegram(ctx, chs.Telegram, n)
	case "webhook":
		return e.sendWebhook(ctx, chs.Webhook, n)
	case "smtp":
		return e.sendSMTP(ctx, chs.SMTP, n)
	case "bark":
		return e.sendBark(ctx, chs.Bark, n)
	case "wecom":
		return e.sendWeCom(ctx, chs.WeCom, n)
	case "feishu":
		return e.sendFeishu(ctx, chs.Feishu, n)
	case "dingtalk":
		return e.sendDingTalk(ctx, chs.DingTalk, n)
	default:
		return fmt.Errorf("unknown channel %q", name)
	}
}

func (e *Engine) postJSON(ctx context.Context, endpoint string, body any, headers map[string]string) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (e *Engine) sendTelegram(ctx context.Context, cfg TelegramChannel, n Notification) error {
	if strings.TrimSpace(cfg.BotToken) == "" || strings.TrimSpace(cfg.ChatID) == "" {
		return errors.New("telegram bot_token and chat_id required")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	if base == "" {
		base = "https://api.telegram.org"
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", base, strings.TrimSpace(cfg.BotToken))
	text := fmt.Sprintf("%s\n\n%s\n时间: %s", n.Title, n.Message, n.Time.Local().Format("2006-01-02 15:04:05"))
	return e.postJSON(ctx, endpoint, map[string]any{
		"chat_id": strings.TrimSpace(cfg.ChatID),
		"text":    text,
	}, nil)
}

func renderTemplate(tmpl string, n Notification) string {
	r := strings.NewReplacer(
		"{{title}}", n.Title,
		"{{message}}", n.Message,
		"{{node}}", n.NodeName,
		"{{metric}}", n.Metric,
		"{{value}}", n.Value,
		"{{level}}", n.Severity,
		"{{time}}", n.Time.Format(time.RFC3339),
	)
	return r.Replace(tmpl)
}

func renderTemplateURL(tmpl string, n Notification) string {
	r := strings.NewReplacer(
		"{{title}}", url.QueryEscape(n.Title),
		"{{message}}", url.QueryEscape(n.Message),
		"{{node}}", url.QueryEscape(n.NodeName),
		"{{metric}}", url.QueryEscape(n.Metric),
		"{{value}}", url.QueryEscape(n.Value),
		"{{level}}", url.QueryEscape(n.Severity),
		"{{time}}", url.QueryEscape(n.Time.Format(time.RFC3339)),
	)
	return r.Replace(tmpl)
}

func jsonEscapeScalar(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

func renderTemplateJSON(tmpl string, n Notification) string {
	r := strings.NewReplacer(
		"{{title}}", jsonEscapeScalar(n.Title),
		"{{message}}", jsonEscapeScalar(n.Message),
		"{{node}}", jsonEscapeScalar(n.NodeName),
		"{{metric}}", jsonEscapeScalar(n.Metric),
		"{{value}}", jsonEscapeScalar(n.Value),
		"{{level}}", jsonEscapeScalar(n.Severity),
		"{{time}}", jsonEscapeScalar(n.Time.Format(time.RFC3339)),
	)
	return r.Replace(tmpl)
}

func (e *Engine) sendWebhook(ctx context.Context, cfg WebhookChannel, n Notification) error {
	endpoint := strings.TrimSpace(cfg.URL)
	if endpoint == "" {
		return errors.New("webhook url required")
	}
	endpoint = renderTemplateURL(endpoint, n)
	method := strings.ToUpper(strings.TrimSpace(cfg.Method))
	if method == "" {
		method = http.MethodPost
	}
	headers := map[string]string{}
	if strings.TrimSpace(cfg.HeadersJSON) != "" {
		_ = json.Unmarshal([]byte(cfg.HeadersJSON), &headers)
	}
	var bodyReader io.Reader
	if method != http.MethodGet {
		if bodyTmpl := strings.TrimSpace(cfg.BodyTemplate); bodyTmpl != "" {
			if strings.HasPrefix(bodyTmpl, "{") || strings.HasPrefix(bodyTmpl, "[") {
				bodyReader = strings.NewReader(renderTemplateJSON(cfg.BodyTemplate, n))
			} else {
				bodyReader = strings.NewReader(renderTemplate(cfg.BodyTemplate, n))
			}
		} else {
			raw, _ := json.Marshal(map[string]any{
				"title":   n.Title,
				"message": n.Message,
				"node":    n.NodeName,
				"rule":    n.RuleType,
				"metric":  n.Metric,
				"value":   n.Value,
				"level":   n.Severity,
				"time":    n.Time.Format(time.RFC3339),
			})
			bodyReader = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return err
	}
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (e *Engine) sendBark(ctx context.Context, cfg BarkChannel, n Notification) error {
	if strings.TrimSpace(cfg.DeviceKey) == "" {
		return errors.New("bark device_key required")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if base == "" {
		base = "https://api.day.app"
	}
	payload := map[string]any{
		"device_key": strings.TrimSpace(cfg.DeviceKey),
		"title":      n.Title,
		"body":       n.Message,
		"group":      "ServerMonitor",
	}
	if strings.TrimSpace(cfg.Sound) != "" {
		payload["sound"] = strings.TrimSpace(cfg.Sound)
	}
	return e.postJSON(ctx, base+"/push", payload, nil)
}

func (e *Engine) sendWeCom(ctx context.Context, cfg WeComChannel, n Notification) error {
	if strings.TrimSpace(cfg.WebhookURL) == "" {
		return errors.New("wecom webhook_url required")
	}
	return e.postJSON(ctx, strings.TrimSpace(cfg.WebhookURL), map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"content": fmt.Sprintf("### %s\n%s\n> 时间：%s", n.Title, n.Message, n.Time.Local().Format("2006-01-02 15:04:05")),
		},
	}, nil)
}

func (e *Engine) sendFeishu(ctx context.Context, cfg FeishuChannel, n Notification) error {
	if strings.TrimSpace(cfg.WebhookURL) == "" {
		return errors.New("feishu webhook_url required")
	}
	payload := map[string]any{
		"msg_type": "text",
		"content": map[string]string{
			"text": fmt.Sprintf("%s\n%s\n时间：%s", n.Title, n.Message, n.Time.Local().Format("2006-01-02 15:04:05")),
		},
	}
	if sec := strings.TrimSpace(cfg.Secret); sec != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+sec))
		payload["timestamp"] = ts
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	return e.postJSON(ctx, strings.TrimSpace(cfg.WebhookURL), payload, nil)
}

func (e *Engine) sendDingTalk(ctx context.Context, cfg DingTalkChannel, n Notification) error {
	endpoint := strings.TrimSpace(cfg.WebhookURL)
	if endpoint == "" {
		return errors.New("dingtalk webhook_url required")
	}
	if sec := strings.TrimSpace(cfg.Secret); sec != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(sec))
		mac.Write([]byte(ts + "\n" + sec))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint = fmt.Sprintf("%s%stimestamp=%s&sign=%s", endpoint, sep, ts, sign)
	}
	return e.postJSON(ctx, endpoint, map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": n.Title,
			"text":  fmt.Sprintf("### %s\n\n%s\n\n> 时间：%s", n.Title, n.Message, n.Time.Local().Format("2006-01-02 15:04:05")),
		},
	}, nil)
}

func sanitizeSMTPHeader(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ").Replace(s))
}

func (e *Engine) sendSMTP(ctx context.Context, cfg SMTPChannel, n Notification) error {
	host := strings.TrimSpace(cfg.Host)
	if host == "" || strings.TrimSpace(cfg.To) == "" {
		return errors.New("smtp host and recipient required")
	}
	port := cfg.Port
	if port <= 0 {
		port = 465
	}
	from := sanitizeSMTPHeader(cfg.From)
	if from == "" {
		from = sanitizeSMTPHeader(cfg.Username)
	}
	if from == "" {
		return errors.New("smtp from address required")
	}
	var rcpts []string
	for _, p := range strings.Split(cfg.To, ",") {
		if r := sanitizeSMTPHeader(p); r != "" {
			rcpts = append(rcpts, r)
		}
	}
	if len(rcpts) == 0 {
		return errors.New("smtp recipients empty")
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	encodedSubject := mime.QEncoding.Encode("utf-8", sanitizeSMTPHeader(n.Title))
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n\r\n时间: %s\r\n",
		from, strings.Join(rcpts, ", "), encodedSubject, n.Message, n.Time.Local().Format("2006-01-02 15:04:05"))

	var auth smtp.Auth
	if strings.TrimSpace(cfg.Username) != "" {
		auth = smtp.PlainAuth("", strings.TrimSpace(cfg.Username), cfg.Password, host)
	}

	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	if cfg.UseTLS && port == 465 {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Quit()
		_ = c.Close()
	}()
	if !(cfg.UseTLS && port == 465) {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsCfg); err != nil {
				return err
			}
		} else if cfg.UseTLS {
			return errors.New("smtp server does not support STARTTLS")
		}
	}
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	return w.Close()
}
