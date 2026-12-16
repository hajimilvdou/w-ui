import { tr } from '../../shared/language.ts'
import React, { useEffect, useState } from 'react'
import {
  Activity,
  Bell,
  CalendarClock,
  CheckCircle2,
  Gauge,
  Loader2,
  Mail,
  MessageSquare,
  RefreshCw,
  Save,
  Send,
  Smartphone,
  Trash2,
  Users,
  Webhook,
  WifiOff,
  XCircle,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { SplitPaneSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, hasSwrCache, readSwrCache, writeSwrCache } from '@shared/swrCache'
import { ToastFn } from '../types'

interface AlertConfig {
  enabled: boolean
  rules: {
    offline_enabled: boolean
    offline_grace_sec: number
    notify_recovery: boolean
    resource_enabled: boolean
    cpu_threshold: number
    mem_threshold: number
    disk_threshold: number
    load_threshold: number
    sustain_sec: number
    cooldown_min: number
    traffic_enabled: boolean
    traffic_warn_pct: number
    traffic_crit_pct: number
    expiry_enabled: boolean
    expiry_warn_days: number[]
    sub_alerts_enabled?: boolean
    sub_expiry_warn_days?: number[]
    sub_quota_warn_pct?: number
    sub_quota_crit_pct?: number
  }
  channels: {
    telegram: { enabled: boolean; bot_token: string; chat_id: string; api_base: string }
    webhook: { enabled: boolean; url: string; method: string; headers_json: string; body_template: string }
    smtp: {
      enabled: boolean
      host: string
      port: number
      username: string
      password: string
      from: string
      to: string
      use_tls: boolean
    }
    bark: { enabled: boolean; server_url: string; device_key: string; sound: string }
    wecom: { enabled: boolean; webhook_url: string }
    feishu: { enabled: boolean; webhook_url: string; secret: string }
    dingtalk: { enabled: boolean; webhook_url: string; secret: string }
  }
}

interface AlertEvent {
  ID: number
  NodeID: number
  NodeName: string
  RuleType: string
  Severity: string
  Title: string
  Message: string
  Channel: string
  Status: string
  Error: string
  CreatedAt: string
}

type ChannelKey = 'telegram' | 'webhook' | 'smtp' | 'bark' | 'wecom' | 'feishu' | 'dingtalk'

const CHANNEL_TABS: { id: ChannelKey; label: string; icon: React.ReactNode }[] = [
  { id: 'telegram', label: 'Telegram', icon: <Send className="w-3.5 h-3.5" /> },
  { id: 'webhook', label: 'Webhook', icon: <Webhook className="w-3.5 h-3.5" /> },
  { id: 'smtp', label: tr('SMTP 邮件', 'SMTP email'), icon: <Mail className="w-3.5 h-3.5" /> },
  { id: 'bark', label: 'Bark', icon: <Smartphone className="w-3.5 h-3.5" /> },
  { id: 'wecom', label: tr('企业微信', 'WeCom'), icon: <MessageSquare className="w-3.5 h-3.5" /> },
  { id: 'feishu', label: tr('飞书', 'Feishu'), icon: <MessageSquare className="w-3.5 h-3.5" /> },
  { id: 'dingtalk', label: tr('钉钉', 'DingTalk'), icon: <MessageSquare className="w-3.5 h-3.5" /> },
]

export const AlertSettingsPanel: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const cachedCfg = readSwrCache<AlertConfig>('./api/alerts/config')
  const [cfg, setCfg] = useState<AlertConfig | null>(() => cachedCfg ?? null)
  const [events, setEvents] = useState<AlertEvent[]>(() => readSwrCache<AlertEvent[]>('./api/alerts/events?limit=80') || [])
  const [activeChannel, setActiveChannel] = useState<ChannelKey>('telegram')
  const [expiryInput, setExpiryInput] = useState(() => (cachedCfg?.rules?.expiry_warn_days || [7, 3, 1]).join(','))
  const [subExpiryInput, setSubExpiryInput] = useState(() => (cachedCfg?.rules?.sub_expiry_warn_days || [7, 3, 1]).join(','))
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState<string>('')
  const [loadingEvents, setLoadingEvents] = useState(false)
  const [loading, setLoading] = useState<boolean>(() => !hasSwrCache('./api/alerts/config'))

  const loadAll = async () => {
    setLoading(true)
    try {
      const [cfgRes, evRes] = await Promise.allSettled([
        fetchSwr<AlertConfig>('./api/alerts/config'),
        fetchSwr<AlertEvent[]>('./api/alerts/events?limit=80'),
      ])
      if (cfgRes.status === 'fulfilled') {
        const c = cfgRes.value
        setCfg(c)
        setExpiryInput((c.rules.expiry_warn_days || [7, 3, 1]).join(','))
        setSubExpiryInput((c.rules.sub_expiry_warn_days || [7, 3, 1]).join(','))
      } else if ((cfgRes.reason as any)?.name !== 'AbortError') {
        notify((cfgRes.reason as any)?.message || tr('读取告警配置失败', 'Could not read alert settings'), 'err')
      }
      if (evRes.status === 'fulfilled') {
        setEvents(evRes.value || [])
      } else if ((evRes.reason as any)?.name !== 'AbortError') {
        // 读取历史记录失败时保留界面已有列表，不伪装为空列表。
        notify((evRes.reason as any)?.message || tr('读取告警记录失败', 'Could not read alert history'), 'err')
      }
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    loadAll()
  }, [])

  const loadEvents = async () => {
    setLoadingEvents(true)
    try {
      setEvents((await fetchSwr<AlertEvent[]>('./api/alerts/events?limit=80')) || [])
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message, 'err')
    } finally {
      setLoadingEvents(false)
    }
  }

  const clearEvents = async () => {
    try {
      await apiFetch('./api/alerts/events', { method: 'DELETE' })
      setEvents([])
      writeSwrCache('./api/alerts/events?limit=80', [])
      notify(tr('告警历史日志已清空', 'Alert history cleared'))
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const buildPayload = (): AlertConfig | null => {
    if (!cfg) return null
    const parseDays = (raw: string) =>
      raw
        .split(/[,，\s]+/)
        .map((s) => Number(s.trim()))
        .filter((n) => Number.isFinite(n) && n > 0)
    const days = parseDays(expiryInput)
    const subDays = parseDays(subExpiryInput)
    return {
      ...cfg,
      rules: {
        ...cfg.rules,
        expiry_warn_days: days.length > 0 ? days : [7, 3, 1],
        sub_expiry_warn_days: subDays.length > 0 ? subDays : [7, 3, 1],
      },
    }
  }

  const saveConfig = async () => {
    const payload = buildPayload()
    if (!payload) return
    setSaving(true)
    try {
      const res = await apiFetch<{ config: AlertConfig }>('./api/alerts/config', {
        method: 'PUT',
        body: JSON.stringify(payload),
      })
      if (res?.config) {
        setCfg(res.config)
        writeSwrCache('./api/alerts/config', res.config)
      }
      notify(tr('告警规则与通知渠道已保存并立即生效', 'Alert rules and notification channels saved and active'))
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  const sendTest = async (channel: string) => {
    const payload = buildPayload()
    if (!payload) return
    setTesting(channel)
    try {
      const res = await apiFetch<{ results: { channel: string; ok: boolean; error?: string }[] }>('./api/alerts/test', {
        method: 'POST',
        body: JSON.stringify({ channel, config: payload }),
      })
      const list = res?.results || []
      const okCnt = list.filter((r) => r.ok).length
      const failList = list.filter((r) => !r.ok)
      if (failList.length === 0) {
        notify(tr('测试通知发送成功 ({0} 个渠道)', 'Test notification sent to {0} channels', okCnt))
      } else {
        notify(tr('部分渠道失败: {0}', 'Some channels failed: {0}', failList.map((f) => `${f.channel}: ${f.error}`).join('; ')), 'err')
      }
      loadEvents()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setTesting('')
    }
  }

  if (!cfg) {
    if (loading) {
      return <SplitPaneSkeleton />
    }
    return (
      <div className="m-card p-10 text-center text-xs m-muted min-h-[540px] flex flex-col items-center justify-center gap-3">
        <div>{tr('加载告警配置失败，请重试', 'Could not load alert settings. Try again.')}</div>
        <button
          type="button"
          onClick={loadAll}
          className="px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
        >
          {tr('重新加载', 'Reload')}
        </button>
      </div>
    )
  }

  const setRule = <K extends keyof AlertConfig['rules']>(k: K, v: AlertConfig['rules'][K]) => {
    setCfg((prev) => (prev ? { ...prev, rules: { ...prev.rules, [k]: v } } : prev))
  }

  const setChannel = <K extends ChannelKey>(k: K, patch: Partial<AlertConfig['channels'][K]>) => {
    setCfg((prev) =>
      prev
        ? {
            ...prev,
            channels: {
              ...prev.channels,
              [k]: { ...prev.channels[k], ...patch },
            },
          }
        : prev,
    )
  }

  return (
    <div className="space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="alerts">
      {/* Master Header & Global Toggle */}
      <div className="m-card p-6 flex flex-wrap items-center justify-between gap-4">
        <div className="space-y-1">
          <div className="text-base font-bold flex items-center gap-2">
            <Bell className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
            <span>{tr('多渠道探针主动告警引擎', 'Monitoring alerts')}</span>
          </div>
          <div className="text-xs m-muted">
            {tr('每 15 秒自动巡检全部纳管服务器：离线/恢复、CPU/内存/硬盘/负载过载、月流量配额预警与 VPS 到期续费提醒（内置冷却防抖防刷屏）。', 'Every 15 seconds, checks servers for downtime, recovery, high CPU, memory, disk or load, monthly traffic limits and upcoming renewals. Cooldowns limit repeat alerts.')}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2.5">
          <label className="inline-flex items-center gap-2 px-3.5 py-2 rounded-xl m-subtle cursor-pointer font-semibold">
            <input
              type="checkbox"
              data-alert-master-toggle="true"
              checked={cfg.enabled}
              onChange={(e) => setCfg({ ...cfg, enabled: e.target.checked })}
            />
            <span>{cfg.enabled ? tr('告警引擎已启用', 'Alerts enabled') : tr('启用告警引擎', 'Enable alerts')}</span>
          </label>
          <button
            type="button"
            onClick={() => sendTest('all')}
            disabled={!!testing}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl m-subtle border m-border font-medium cursor-pointer hover:opacity-85"
          >
            {testing === 'all' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Send className="w-3.5 h-3.5" />}
            <span>{tr('测试全部已启用渠道', 'Test all enabled channels')}</span>
          </button>
          <button
            type="button"
            data-alert-save="true"
            onClick={saveConfig}
            disabled={saving}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer"
          >
            {saving ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
            <span>{tr('保存告警配置', 'Save alert settings')}</span>
          </button>
        </div>
      </div>

      {/* 4 Built-in Alert Rules Grid */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        {/* Rule 1: Offline & Recovery */}
        <div className="m-card p-5 space-y-3.5">
          <div className="flex items-center justify-between">
            <div className="font-bold flex items-center gap-2">
              <WifiOff className="w-4 h-4" style={{ color: 'var(--m-danger)' }} />
              <span>{tr('节点离线与恢复通知', 'Node downtime and recovery alerts')}</span>
            </div>
            <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
              <input
                type="checkbox"
                checked={cfg.rules.offline_enabled}
                onChange={(e) => setRule('offline_enabled', e.target.checked)}
              />
              <span>{tr('开启', 'Enable')}</span>
            </label>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block text-xs m-muted mb-1">{tr('离线判定宽限 (秒)', 'Offline grace period (seconds)')}</label>
              <input
                type="number"
                min={15}
                className="m-input w-full font-mono"
                value={cfg.rules.offline_grace_sec}
                onChange={(e) => setRule('offline_grace_sec', Number(e.target.value) || 60)}
              />
            </div>
            <label className="flex items-center gap-2 px-3 py-2 rounded-xl m-subtle cursor-pointer self-end text-xs">
              <input
                type="checkbox"
                checked={cfg.rules.notify_recovery}
                onChange={(e) => setRule('notify_recovery', e.target.checked)}
              />
              <span>{tr('节点重新上线时推送恢复通知', 'Notify when a node comes back online')}</span>
            </label>
          </div>
        </div>

        {/* Rule 2: Resource Thresholds */}
        <div className="m-card p-5 space-y-3.5">
          <div className="flex items-center justify-between">
            <div className="font-bold flex items-center gap-2">
              <Gauge className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
              <span>{tr('资源过载持续阈值告警', 'Sustained high resource usage')}</span>
            </div>
            <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
              <input
                type="checkbox"
                checked={cfg.rules.resource_enabled}
                onChange={(e) => setRule('resource_enabled', e.target.checked)}
              />
              <span>{tr('开启', 'Enable')}</span>
            </label>
          </div>
          <div className="grid grid-cols-3 sm:grid-cols-6 gap-2.5">
            <div>
              <label className="block text-[11px] m-muted mb-1">CPU %</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.cpu_threshold}
                onChange={(e) => setRule('cpu_threshold', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-[11px] m-muted mb-1">{tr('内存 %', 'Memory %')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.mem_threshold}
                onChange={(e) => setRule('mem_threshold', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-[11px] m-muted mb-1">{tr('硬盘 %', 'Disk %')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.disk_threshold}
                onChange={(e) => setRule('disk_threshold', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-[11px] m-muted mb-1">{tr('Load1 (0关)', '1-minute load (0 = off)')}</label>
              <input
                type="number"
                step="0.5"
                className="m-input w-full font-mono"
                value={cfg.rules.load_threshold}
                onChange={(e) => setRule('load_threshold', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-[11px] m-muted mb-1">{tr('持续 (秒)', 'Duration (seconds)')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.sustain_sec}
                onChange={(e) => setRule('sustain_sec', Number(e.target.value) || 180)}
              />
            </div>
            <div>
              <label className="block text-[11px] m-muted mb-1">{tr('冷却 (分)', 'Cooldown (minutes)')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.cooldown_min}
                onChange={(e) => setRule('cooldown_min', Number(e.target.value) || 30)}
              />
            </div>
          </div>
        </div>

        {/* Rule 3: Monthly Traffic Quota */}
        <div className="m-card p-5 space-y-3.5">
          <div className="flex items-center justify-between">
            <div className="font-bold flex items-center gap-2">
              <Activity className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />
              <span>{tr('VPS 月流量配额预警', 'Monthly VPS traffic quota alerts')}</span>
            </div>
            <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
              <input
                type="checkbox"
                checked={cfg.rules.traffic_enabled}
                onChange={(e) => setRule('traffic_enabled', e.target.checked)}
              />
              <span>{tr('开启', 'Enable')}</span>
            </label>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block text-xs m-muted mb-1">{tr('提醒阈值 (%)', 'Warning threshold (%)')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.traffic_warn_pct}
                onChange={(e) => setRule('traffic_warn_pct', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-xs m-muted mb-1">{tr('紧急阈值 (%)', 'Critical threshold (%)')}</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                value={cfg.rules.traffic_crit_pct}
                onChange={(e) => setRule('traffic_crit_pct', Number(e.target.value))}
              />
            </div>
          </div>
        </div>

        {/* Rule 4: VPS Expiry Countdown */}
        <div className="m-card p-5 space-y-3.5">
          <div className="flex items-center justify-between">
            <div className="font-bold flex items-center gap-2">
              <CalendarClock className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />
              <span>{tr('VPS 续费到期倒计时提醒', 'VPS renewal reminders')}</span>
            </div>
            <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
              <input
                type="checkbox"
                checked={cfg.rules.expiry_enabled}
                onChange={(e) => setRule('expiry_enabled', e.target.checked)}
              />
              <span>{tr('开启', 'Enable')}</span>
            </label>
          </div>
          <div>
            <label className="block text-xs m-muted mb-1">{tr('提前提醒天数（英文逗号分隔，如 7,3,1）', 'Days in advance (comma-separated, e.g. 7,3,1)')}</label>
            <input
              className="m-input w-full font-mono"
              value={expiryInput}
              onChange={(e) => setExpiryInput(e.target.value)}
              placeholder="7,3,1"
            />
          </div>
        </div>

        {/* Rule 5 (U11): Subscriber Expiry & Traffic Quota Alerts */}
        <div className="m-card p-5 space-y-3.5 lg:col-span-2" data-sub-alerts-rule="true">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="font-bold flex items-center gap-2">
                <Users className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span>{tr('好友订阅到期与流量配额通知告警', 'Subscription expiry and traffic quota alerts')}</span>
              </div>
              <div className="text-xs m-muted mt-0.5">
                {tr('当好友用户订阅临近到期或套餐流量消耗达到阈值时，主动向下方已启用渠道推送提醒，并在好友自助门户顶部同步展示醒目提示条。', 'When a subscription nears expiry or reaches its traffic threshold, send alerts to enabled channels and show a banner in the user portal.')}
              </div>
            </div>
            <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer font-medium">
              <input
                type="checkbox"
                data-sub-alerts-toggle="true"
                checked={cfg.rules.sub_alerts_enabled !== false}
                onChange={(e) => setRule('sub_alerts_enabled', e.target.checked)}
              />
              <span>{tr('开启订阅告警', 'Enable subscription alerts')}</span>
            </label>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div>
              <label className="block text-xs m-muted mb-1">{tr('订阅到期提前提醒天数 (逗号分隔)', 'Days before subscription expiry (comma-separated)')}</label>
              <input
                className="m-input w-full font-mono"
                data-sub-expiry-days="true"
                value={subExpiryInput}
                onChange={(e) => setSubExpiryInput(e.target.value)}
                placeholder="7,3,1"
              />
            </div>
            <div>
              <label className="block text-xs m-muted mb-1">{tr('好友配额预警阈值 (%)', 'User quota warning (%)')}</label>
              <input
                type="number"
                min={1}
                max={100}
                data-sub-quota-warn="true"
                className="m-input w-full font-mono"
                value={cfg.rules.sub_quota_warn_pct ?? 80}
                onChange={(e) => setRule('sub_quota_warn_pct', Number(e.target.value))}
              />
            </div>
            <div>
              <label className="block text-xs m-muted mb-1">{tr('好友配额告急阈值 (%)', 'User quota critical level (%)')}</label>
              <input
                type="number"
                min={1}
                max={100}
                data-sub-quota-crit="true"
                className="m-input w-full font-mono"
                value={cfg.rules.sub_quota_crit_pct ?? 95}
                onChange={(e) => setRule('sub_quota_crit_pct', Number(e.target.value))}
              />
            </div>
          </div>
        </div>
      </div>

      {/* 7 Notification Channels Configurator */}
      <div className="m-card p-6 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="text-sm font-bold">{tr('通知渠道配置（支持 7 大渠道同时推送）', 'Notification channels (up to 7 at once)')}</div>
          <div className="flex flex-wrap gap-1.5">
            {CHANNEL_TABS.map((ch) => {
              const isAct = activeChannel === ch.id
              const isOn = cfg.channels[ch.id].enabled
              return (
                <button
                  key={ch.id}
                  type="button"
                  data-alert-channel-tab={ch.id}
                  onClick={() => setActiveChannel(ch.id)}
                  className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full text-xs font-medium cursor-pointer transition ${
                    isAct ? 'm-cocoa shadow-sm' : 'm-subtle m-muted hover:opacity-85'
                  }`}
                >
                  <span
                    className="w-2 h-2 rounded-full shrink-0"
                    style={{ backgroundColor: isOn ? 'var(--m-teal)' : 'currentColor', opacity: isOn ? 1 : 0.3 }}
                  />
                  {ch.icon}
                  <span>{ch.label}</span>
                </button>
              )
            })}
          </div>
        </div>

        <div className="p-4 rounded-2xl m-subtle space-y-4 min-h-[210px]">
          {activeChannel === 'telegram' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.telegram.enabled}
                    onChange={(e) => setChannel('telegram', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用 Telegram Bot 通知', 'Enable Telegram Bot notifications')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('telegram')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试 Telegram', 'Test Telegram')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <label className="block text-xs m-muted mb-1">Bot Token</label>
                  <input
                    type="password"
                    className="m-input w-full font-mono"
                    value={cfg.channels.telegram.bot_token}
                    onChange={(e) => setChannel('telegram', { bot_token: e.target.value })}
                    placeholder="123456:ABC-DEF..."
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">Chat ID</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.telegram.chat_id}
                    onChange={(e) => setChannel('telegram', { chat_id: e.target.value })}
                    placeholder="-1001234567890"
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('API 地址（可填反代）', 'API URL (can use a reverse proxy)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.telegram.api_base}
                    onChange={(e) => setChannel('telegram', { api_base: e.target.value })}
                    placeholder="https://api.telegram.org"
                  />
                </div>
              </div>
            </>
          )}

          {activeChannel === 'webhook' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.webhook.enabled}
                    onChange={(e) => setChannel('webhook', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用自定义 Webhook', 'Enable custom webhook')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('webhook')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试 Webhook', 'Test webhook')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-4 gap-3">
                <div className="sm:col-span-3">
                  <label className="block text-xs m-muted mb-1">Webhook URL</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.webhook.url}
                    onChange={(e) => setChannel('webhook', { url: e.target.value })}
                    placeholder="https://hooks.example.com/notify"
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('请求方法', 'Request method')}</label>
                  <SkinSelect
                    value={cfg.channels.webhook.method || 'POST'}
                    onChange={(v) => setChannel('webhook', { method: v })}
                    options={[
                      { value: 'POST', label: 'POST' },
                      { value: 'GET', label: 'GET' },
                    ]}
                    className="w-full"
                    testId="webhook-method"
                  />
                </div>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('自定义 Header (JSON，可选)', 'Custom headers (JSON, optional)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.webhook.headers_json}
                    onChange={(e) => setChannel('webhook', { headers_json: e.target.value })}
                    placeholder='{"Authorization":"Bearer xxx"}'
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('Body 模板（留空用默认 JSON；支持 &#123;&#123;title&#125;&#125; &#123;&#123;message&#125;&#125; &#123;&#123;node&#125;&#125; &#123;&#123;value&#125;&#125;）', 'Body template (blank for default JSON). Supports {{title}}, {{message}}, {{node}} and {{value}}.')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.webhook.body_template}
                    onChange={(e) => setChannel('webhook', { body_template: e.target.value })}
                    placeholder='{"text":"{{title}} - {{message}}"}'
                  />
                </div>
              </div>
            </>
          )}

          {activeChannel === 'smtp' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.smtp.enabled}
                    onChange={(e) => setChannel('smtp', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用 SMTP 邮件通知', 'Enable SMTP email')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('smtp')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试邮件', 'Send test email')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('SMTP 服务器', 'SMTP server')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.host}
                    onChange={(e) => setChannel('smtp', { host: e.target.value })}
                    placeholder="smtp.qq.com"
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('端口 (465 SSL / 587 STARTTLS)', 'Port (465 SSL / 587 STARTTLS)')}</label>
                  <input
                    type="number"
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.port}
                    onChange={(e) => setChannel('smtp', { port: Number(e.target.value) || 465 })}
                  />
                </div>
                <label className="flex items-center gap-2 px-3 py-2 rounded-xl border m-border cursor-pointer self-end text-xs">
                  <input
                    type="checkbox"
                    checked={cfg.channels.smtp.use_tls}
                    onChange={(e) => setChannel('smtp', { use_tls: e.target.checked })}
                  />
                  <span>{tr('使用 SSL/TLS 加密连接', 'Use SSL/TLS encryption')}</span>
                </label>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('发件账号 / 用户名', 'Sender account / username')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.username}
                    onChange={(e) => setChannel('smtp', { username: e.target.value })}
                    placeholder="alert@example.com"
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('授权码 / 密码', 'App password / password')}</label>
                  <input
                    type="password"
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.password}
                    onChange={(e) => setChannel('smtp', { password: e.target.value })}
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('发件人地址 From（选填，默认同账号）', 'From address (defaults to sender account)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.from || ''}
                    onChange={(e) => setChannel('smtp', { from: e.target.value })}
                    placeholder="noreply@example.com"
                  />
                </div>
                <div className="sm:col-span-3">
                  <label className="block text-xs m-muted mb-1">{tr('收件人邮箱（多个用逗号分隔）', 'Recipients (comma-separated)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.smtp.to}
                    onChange={(e) => setChannel('smtp', { to: e.target.value })}
                    placeholder="ops@example.com"
                  />
                </div>
              </div>
            </>
          )}

          {activeChannel === 'bark' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.bark.enabled}
                    onChange={(e) => setChannel('bark', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用 Bark (iOS 强提醒)', 'Enable Bark (iOS alerts)')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('bark')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试 Bark', 'Test Bark')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('Bark 服务地址', 'Bark server URL')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.bark.server_url}
                    onChange={(e) => setChannel('bark', { server_url: e.target.value })}
                    placeholder="https://api.day.app"
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">Device Key</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.bark.device_key}
                    onChange={(e) => setChannel('bark', { device_key: e.target.value })}
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('提示音（可选）', 'Sound (optional)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.bark.sound}
                    onChange={(e) => setChannel('bark', { sound: e.target.value })}
                    placeholder="alarm"
                  />
                </div>
              </div>
            </>
          )}

          {activeChannel === 'wecom' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.wecom.enabled}
                    onChange={(e) => setChannel('wecom', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用企业微信群机器人', 'Enable WeCom group bot')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('wecom')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试企业微信', 'Test WeCom')}</span>
                </button>
              </div>
              <div>
                <label className="block text-xs m-muted mb-1">{tr('群机器人 Webhook URL', 'Group bot webhook URL')}</label>
                <input
                  className="m-input w-full font-mono"
                  value={cfg.channels.wecom.webhook_url}
                  onChange={(e) => setChannel('wecom', { webhook_url: e.target.value })}
                  placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=..."
                />
              </div>
            </>
          )}

          {activeChannel === 'feishu' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.feishu.enabled}
                    onChange={(e) => setChannel('feishu', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用飞书自定义机器人', 'Enable Feishu custom bot')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('feishu')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试飞书', 'Test Feishu')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div className="sm:col-span-2">
                  <label className="block text-xs m-muted mb-1">Webhook URL</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.feishu.webhook_url}
                    onChange={(e) => setChannel('feishu', { webhook_url: e.target.value })}
                    placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..."
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('签名密钥 Secret（可选）', 'Signing secret (optional)')}</label>
                  <input
                    type="password"
                    className="m-input w-full font-mono"
                    value={cfg.channels.feishu.secret}
                    onChange={(e) => setChannel('feishu', { secret: e.target.value })}
                  />
                </div>
              </div>
            </>
          )}

          {activeChannel === 'dingtalk' && (
            <>
              <div className="flex items-center justify-between">
                <label className="inline-flex items-center gap-2 font-semibold cursor-pointer">
                  <input
                    type="checkbox"
                    checked={cfg.channels.dingtalk.enabled}
                    onChange={(e) => setChannel('dingtalk', { enabled: e.target.checked })}
                  />
                  <span>{tr('启用钉钉群机器人', 'Enable DingTalk group bot')}</span>
                </label>
                <button
                  type="button"
                  onClick={() => sendTest('dingtalk')}
                  disabled={!!testing}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Send className="w-3 h-3" />
                  <span>{tr('测试钉钉', 'Test DingTalk')}</span>
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div className="sm:col-span-2">
                  <label className="block text-xs m-muted mb-1">Webhook URL</label>
                  <input
                    className="m-input w-full font-mono"
                    value={cfg.channels.dingtalk.webhook_url}
                    onChange={(e) => setChannel('dingtalk', { webhook_url: e.target.value })}
                    placeholder="https://oapi.dingtalk.com/robot/send?access_token=..."
                  />
                </div>
                <div>
                  <label className="block text-xs m-muted mb-1">{tr('加签密钥 SEC...（可选）', 'Signing key SEC… (optional)')}</label>
                  <input
                    type="password"
                    className="m-input w-full font-mono"
                    value={cfg.channels.dingtalk.secret}
                    onChange={(e) => setChannel('dingtalk', { secret: e.target.value })}
                  />
                </div>
              </div>
            </>
          )}
        </div>
      </div>

      {/* Alert Delivery History Table */}
      <div className="m-card p-6 space-y-3">
        <div className="flex items-center justify-between gap-2">
          <div className="text-sm font-bold">{tr('最近告警推送记录 (', 'Recent alert deliveries (')}{events.length})</div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={loadEvents}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-subtle text-xs cursor-pointer"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loadingEvents ? 'animate-spin' : ''}`} />
              <span>{tr('刷新', 'Refresh')}</span>
            </button>
            {events.length > 0 && (
              <button
                type="button"
                onClick={clearEvents}
                className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl text-xs text-red-500 hover:bg-red-500/10 cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                <span>{tr('清空记录', 'Clear history')}</span>
              </button>
            )}
          </div>
        </div>

        {events.length === 0 ? (
          <div className="py-8 text-center text-xs m-muted rounded-xl m-subtle">{tr('暂无告警记录', 'No alerts yet')}</div>
        ) : (
          <div className="overflow-x-auto max-h-[300px] overflow-y-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="m-muted border-b m-border">
                  <th className="py-2 pr-3">{tr('时间', 'Time')}</th>
                  <th className="py-2 pr-3">{tr('节点', 'Nodes')}</th>
                  <th className="py-2 pr-3">{tr('类型 / 渠道', 'Type / channel')}</th>
                  <th className="py-2 pr-3">{tr('标题与内容', 'Title and message')}</th>
                  <th className="py-2 text-right">{tr('状态', 'Status')}</th>
                </tr>
              </thead>
              <tbody className="divide-y m-border">
                {events.map((ev) => (
                  <tr key={ev.ID}>
                    <td className="py-2 pr-3 font-mono whitespace-nowrap m-muted">
                      {new Date(ev.CreatedAt).toLocaleString()}
                    </td>
                    <td className="py-2 pr-3 font-medium whitespace-nowrap">{ev.NodeName || '—'}</td>
                    <td className="py-2 pr-3 whitespace-nowrap">
                      <span className="px-1.5 py-0.5 rounded m-subtle font-mono text-[10.5px] uppercase mr-1">
                        {ev.RuleType}
                      </span>
                      <span className="px-1.5 py-0.5 rounded m-subtle font-mono text-[10.5px] uppercase">
                        {ev.Channel}
                      </span>
                    </td>
                    <td className="py-2 pr-3">
                      <div className="font-semibold">{ev.Title}</div>
                      <div className="text-[11px] m-muted">{ev.Error ? `${ev.Message} (${ev.Error})` : ev.Message}</div>
                    </td>
                    <td className="py-2 text-right whitespace-nowrap">
                      {ev.Status === 'sent' ? (
                        <span className="inline-flex items-center gap-1 font-semibold" style={{ color: 'var(--m-teal)' }}>
                          <CheckCircle2 className="w-3.5 h-3.5" />
                          {tr('成功', 'succeeded')}
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1 font-semibold text-red-500">
                          <XCircle className="w-3.5 h-3.5" />
                          {tr('失败', 'failed')}
                        </span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  )
}
