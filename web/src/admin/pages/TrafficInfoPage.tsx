import { serverMessage } from '@shared/serverMessages'
import { useAccess } from '../adminRole'
import { tr } from '../../shared/language.ts'
import React, { useCallback, useEffect, useRef, useState } from 'react'
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Cpu,
  HardDrive,
  RefreshCw,
  Server,
  ShieldAlert,
  Users,
  Wifi,
} from 'lucide-react'
import { apiFetch, formatBytes, formatEntryExitLabel, formatShortDate, formatSpeed } from '@shared/format'
import { RegionFlag } from '@shared/Flags'
import { SleepingCatIllustration } from '@shared/CatArt'
import { DashboardSkeleton } from '@shared/PageSkeleton'
import { SkinMeterBar } from '@shared/StatusBlocks'
import { useKeyedSwr } from '@shared/useKeyedSwr'
import { SubIPCertStatus, SubIPCertWarningModal } from '../components/SubIPCertWarningModal'
import { DailyBarWithAvgChart, LiveSpeedAreaChart } from '../components/TrafficCharts'
import { ToastFn } from '../types'

type SubTab = 'dashboard' | 'users' | 'nodes' | 'servers'
type RangeOpt = 'today' | 'week' | 'month'

const PALETTE = ['var(--m-rose)', 'var(--m-teal)', 'var(--m-blue)', 'var(--m-violet)', 'var(--m-amber)', 'var(--m-cocoa)', 'var(--m-danger)']

function formatSharePct(part: number, total: number): string {
  if (!total || total <= 0 || !part || part <= 0) return '0%'
  const pct = (part / total) * 100
  if (pct < 0.1) return '<0.1%'
  if (pct >= 99.95) return '100%'
  return `${pct.toFixed(1)}%`
}

function analyticsURL(tab: SubTab, rng: RangeOpt): string {
  if (tab === 'servers') return './api/analytics/servers'
  return `./api/analytics/${tab}?range=${rng}`
}

export const TrafficInfoPage: React.FC<{ notify: ToastFn; onOpenCerts?: () => void }> = ({ notify, onOpenCerts }) => {
  const access = useAccess()
  const [subTab, setSubTab] = useState<SubTab>('dashboard')
  const [range, setRange] = useState<RangeOpt>('month')
  const onError = useCallback((err: unknown) => {
    notify(err instanceof Error ? err.message : tr('加载流量统计失败', 'Couldn\'t load traffic statistics'), 'err')
  }, [notify])
  const { data, loading, failed, load } = useKeyedSwr<any>(analyticsURL(subTab, range), onError)
  const dash = subTab === 'dashboard' ? data ?? null : null
  const usersData = subTab === 'users' ? data ?? null : null
  const nodesData = subTab === 'nodes' ? data ?? null : null
  const serversData = subTab === 'servers' ? data ?? null : null
  const [onlyOnline, setOnlyOnline] = useState(false)
  const [donutMode, setDonutMode] = useState<'composition' | 'servers'>('composition')
  const [planDonutMode, setPlanDonutMode] = useState<'auto' | 'bytes' | 'users'>('auto')
  const [protoDonutMode, setProtoDonutMode] = useState<'auto' | 'bytes' | 'count'>('auto')
  const [ipCert, setIpCert] = useState<SubIPCertStatus | null>(null)
  const [ipCertModalOpen, setIpCertModalOpen] = useState(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const loadIpCertStatus = async () => {
    try {
      const res = (await apiFetch('./api/sub-ip-cert/status')) as SubIPCertStatus
      if (mountedRef.current) setIpCert(res)
    } catch {
      // ignore transient network glitches
    }
  }

  useEffect(() => {
    if (onOpenCerts) void loadIpCertStatus()
  }, [])

  useEffect(() => {
    if (ipCert?.status !== 'checking') return
    let active = true
    let timer: number | null = null
    const schedule = () => {
      if (!active) return
      timer = window.setTimeout(async () => {
        if (!active) return
        if (document.visibilityState === 'visible') {
          await loadIpCertStatus()
        }
        schedule()
      }, 3000)
    }
    schedule()
    return () => {
      active = false
      if (timer !== null) window.clearTimeout(timer)
    }
  }, [ipCert?.status])

  useEffect(() => {
    const onTick = () => {
      if (document.visibilityState === 'visible') {
        void load(true)
      }
    }
    const timer = window.setInterval(onTick, 15000)
    document.addEventListener('visibilitychange', onTick)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onTick)
    }
  }, [load])

  const subTabs: { id: SubTab; label: string }[] = [
    { id: 'dashboard', label: tr('仪表盘', 'Dashboard') },
    { id: 'users', label: tr('用户', 'Users') },
    { id: 'nodes', label: tr('节点', 'Nodes') },
    { id: 'servers', label: tr('服务器', 'Servers') },
  ]

  return (
    <div className="space-y-4">
      {/* Header Row: 4-tab switcher + Sub-IP HTTPS Warning Badge + Time Range Pills */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="inline-flex flex-wrap items-center gap-1.5 p-1.5 rounded-2xl m-card">
            {subTabs.filter(t => t.id === 'dashboard' || access[t.id]).map((t) => (
              <button
                key={t.id}
                onClick={() => setSubTab(t.id)}
                className={`px-2 sm:px-4 py-1.5 rounded-full text-xs font-medium transition cursor-pointer ${
                  subTab === t.id ? 'm-cocoa shadow-sm skin-nav-active' : 'm-muted hover:opacity-80'
                }`}
              >
                {t.label}
              </button>
            ))}
          </div>

          {ipCert?.show_warning && (
            <button
              type="button"
              data-sub-ip-cert-warning="true"
              onClick={() => setIpCertModalOpen(true)}
              className="inline-flex items-center gap-2 px-3.5 py-2 rounded-full m-amber-pill border text-xs font-semibold transition cursor-pointer hover:opacity-90 shadow-sm"
              style={{ borderColor: 'var(--m-amber)' }}
              title={tr('点击查看 Let\'s Encrypt 公网 IP HTTPS 证书检测详情与解决方案', 'View Let\'s Encrypt HTTPS certificate checks and fixes for public IPs')}
            >
              <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
              <span>
                {ipCert.cert_valid
                  ? tr('IP 证书续签失败（剩约 {0}h）· 点击排查', 'IP certificate renewal failed (about {0}h left) · Troubleshoot', ipCert.hours_left ?? 0)
                  : tr('订阅 HTTPS IP 证书未就绪 · 点击排查', 'Subscription IP certificate not ready · Troubleshoot')}
              </span>
            </button>
          )}
        </div>

        <div className="flex items-center gap-2">
          {subTab !== 'servers' && (
            <div className="inline-flex items-center gap-1 p-1 rounded-full m-card">
              {(
                [
                  ['today', tr('今天', 'Today')],
                  ['week', tr('本周', 'This week')],
                  ['month', tr('本月', 'This month')],
                ] as [RangeOpt, string][]
              ).map(([r, label]) => (
                <button
                  key={r}
                  onClick={() => setRange(r)}
                  className={`px-3 py-1 rounded-full text-xs font-medium transition ${
                    range === r ? 'm-rose-pill' : 'm-muted'
                  }`}
                >
                  {label}
                </button>
              ))}
            </div>
          )}
          <button
            onClick={() => {
              void load()
              loadIpCertStatus()
            }}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-card text-xs font-medium hover:opacity-80 cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            {tr('刷新', 'Refresh')}
          </button>
        </div>
      </div>

      <SubIPCertWarningModal
        open={ipCertModalOpen}
        status={ipCert}
        onClose={() => setIpCertModalOpen(false)}
        onStatusChange={(next) => setIpCert(next)}
        onOpenCerts={onOpenCerts}
        notify={notify}
      />

      {!data && (failed
        ? <div className="m-card m-muted p-4 text-xs" role="status">{tr('加载流量统计失败，请点击刷新重试。', 'Couldn\'t load traffic statistics. Select Refresh to retry.')}</div>
        : <DashboardSkeleton />)}

      {/* ==================== TAB 1: DASHBOARD ==================== */}
      {subTab === 'dashboard' && dash && (
        <div className="space-y-4">
          {/* 5 KPI Cards */}
          <div className="grid grid-cols-2 lg:grid-cols-5 gap-3">
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label={tr('周期对账流量', 'Total traffic this period')}
              value={formatBytes(dash.kpi.period_used_bytes)}
              sub={
                (dash.kpi.period_other_bytes || 0) > 0
                  ? tr('代理 {0} · 未归类 {1}', 'Proxy {0} · Unclassified {1}', formatBytes(dash.kpi.period_proxy_bytes || 0), formatBytes(dash.kpi.period_other_bytes || 0))
                  : tr('计入 {0} 台服务器', 'Includes {0} servers', dash.kpi.counted_servers)
              }
            />
            <KpiCard
              icon={<Activity className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label={tr('实时总速率', 'Current total speed')}
              value={formatSpeed((dash.kpi.live_up_bps || 0) + (dash.kpi.live_down_bps || 0))}
              sub={tr('上 {0} / 下 {1}', 'Up {0} / Down {1}', formatSpeed(dash.kpi.live_up_bps), formatSpeed(dash.kpi.live_down_bps))}
            />
            <KpiCard
              icon={<Users className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label={tr('在线会话', 'Active sessions')}
              value={tr('{0} 人', '{0} users', dash.kpi.online_users)}
              sub={tr('{0} 连接 · {1} 在线 IP', '{0} connections · {1} active IPs', dash.kpi.active_conns, dash.kpi.online_ips)}
            />
            <KpiCard
              icon={<Server className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label={tr('服务器状态', 'Server status')}
              value={`${dash.kpi.online_servers} / ${dash.kpi.total_servers}`}
              sub={tr('限额池消耗 {0}%', '{0}% of pooled quota used', dash.kpi.limited_quota_pct)}
            />
            <KpiCard
              icon={<ShieldAlert className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label={tr('可见告警', 'Visible alerts')}
              value={tr('{0} 项', '{0} items', (dash.alerts || []).length)}
              sub={tr('超额 {0} · 快到期 {1}', 'Over quota {0} · Expiring soon {1}', dash.kpi.over_limit_users, dash.kpi.expiring_users)}
            />
          </div>

          {/* Row 2: Interactive 30d Daily Bar + 7d Avg Line & Live Speed Dual-Area Pulse */}
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-7 m-card p-5">
              <DailyBarWithAvgChart data={dash.daily_30d || []} />
            </div>

            <div className="lg:col-span-5 m-card p-5">
              <LiveSpeedAreaChart
                points={dash.live_speed_series || []}
                peakSpeedBps={dash.kpi.peak_speed_bps}
              />
            </div>
          </div>

          {/* Row 3: Top Users, Top Nodes, Composition / Server Donut */}
          {(() => {
            const topUserItems = (dash.top_users || []).map((u: any) => ({
              label: u.deleted ? tr('已删除/历史用户', 'Deleted users') : u.username,
              value: u.total_bytes || 0,
              sub: u.deleted
                ? tr('已删账号历史记录 · 上 {0} · 下 {1}', 'Deleted accounts · Up {0} · Down {1}', formatBytes(u.up_bytes), formatBytes(u.down_bytes))
                : tr('上 {0} · 下 {1}', 'Up {0} · Down {1}', formatBytes(u.up_bytes), formatBytes(u.down_bytes)),
            }))
            const topNodeItems = (dash.top_nodes || []).map((n: any) => ({
              label: n.inbound_id === 0 ? tr('已删除入站节点', 'Deleted nodes') : n.name,
              value: n.bytes || 0,
              sub: n.inbound_id === 0 ? tr('历史记录', 'History') : `${(n.protocol || '').toUpperCase()} · ${n.server_name || '—'}`,
            }))
            const nicTotal = Number(dash.kpi.period_used_bytes) || 0
            const proxyTotal = Number(dash.kpi.period_proxy_bytes) || 0
            const chainTotal = Number(dash.kpi.period_chain_bytes) || 0
            const otherTotal = Number(dash.kpi.period_other_bytes) || 0
            const userSum = topUserItems.reduce((a: number, x: any) => a + x.value, 0)
            const nodeSum = topNodeItems.reduce((a: number, x: any) => a + x.value, 0)
            const userBase = Math.max(Number(dash.kpi.period_user_bytes) || 0, proxyTotal, userSum)
            const nodeBase = Math.max(Number(dash.kpi.period_node_bytes) || 0, proxyTotal, nodeSum)

            const compSegments = [
              {
                name: tr('代理业务流量', 'Proxy traffic'),
                value: proxyTotal,
                valueText: formatBytes(proxyTotal),
                sub: tr('用户经节点产生的代理流量', 'Proxy traffic through user nodes'),
                color: 'var(--m-rose)',
              },
              ...(chainTotal > 0
                ? [
                    {
                      name: tr('中转转发流量', 'Relay traffic'),
                      value: chainTotal,
                      valueText: formatBytes(chainTotal),
                      sub: tr('链式入口转发开销', 'Relay overhead at chain entry'),
                      color: 'var(--m-violet)',
                    },
                  ]
                : []),
              {
                name: tr('未归类流量', 'Unclassified traffic'),
                value: otherTotal,
                valueText: formatBytes(otherTotal),
                sub: tr('测速 / 探针 / 更新等非代理流量', 'Other traffic such as speed tests, monitoring and updates'),
                color: 'var(--m-teal)',
              },
            ]

            const serverSegments = (dash.server_dest || []).map((s: any, i: number) => {
              const p = Number(s.proxy_bytes) || 0
              const c = Number(s.chain_bytes) || 0
              const o = Number(s.other_bytes) || 0
              const parts = [tr('代理 {0}', 'Proxy {0}', formatBytes(p))]
              if (c > 0) parts.push(tr('转发 {0}', 'Relay {0}', formatBytes(c)))
              if (o > 0) parts.push(tr('未归类 {0}', 'Unclassified {0}', formatBytes(o)))
              return {
                name: s.node_id === 0 ? tr('已删除服务器', 'Deleted servers') : s.name,
                value: Number(s.bytes) || 0,
                valueText: formatBytes(s.bytes || 0),
                sub: parts.join(' · '),
                color: PALETTE[i % PALETTE.length],
              }
            })

            return (
              <div className="grid gap-4 lg:grid-cols-[repeat(auto-fit,minmax(min(100%,18rem),1fr))]">
                {access.users && <div className="m-card min-w-0 p-5">
                  <div className="flex items-center justify-between gap-2 mb-3">
                    <div className="text-sm font-semibold">{tr('用户流量排行', 'Top users by traffic')}</div>
                    <span className="text-[10px] font-mono m-muted">
                      {tr('代理口径 ·', 'Proxy traffic ·')} {formatBytes(userBase)}
                    </span>
                  </div>
                  <HorizontalRankBars
                    items={topUserItems}
                    color="var(--m-rose)"
                    totalBase={userBase}
                    nicTotal={nicTotal}
                    baseLabel={tr('周期代理流量', 'Proxy traffic this period')}
                  />
                </div>}

                {access.nodes && <div className="m-card min-w-0 p-5">
                  <div className="flex items-center justify-between gap-2 mb-3">
                    <div className="text-sm font-semibold">{tr('节点流量排行', 'Top nodes by traffic')}</div>
                    <span className="text-[10px] font-mono m-muted">
                      {tr('代理口径 ·', 'Proxy traffic ·')} {formatBytes(nodeBase)}
                    </span>
                  </div>
                  <HorizontalRankBars
                    items={topNodeItems}
                    color="var(--m-teal)"
                    totalBase={nodeBase}
                    nicTotal={nicTotal}
                    baseLabel={tr('周期代理流量', 'Proxy traffic this period')}
                  />
                </div>}

                <div className="m-card min-w-0 p-5 flex flex-col justify-between" data-card="traffic-share-donut">
                  <div>
                    <div className="flex items-center justify-between gap-2 mb-3">
                      <div className="text-sm font-semibold">
                        {donutMode === 'composition' ? tr('对账流量构成', 'Traffic mix') : tr('各服务器占比', 'Share by server')}
                      </div>
                      {access.servers && <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setDonutMode('composition')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            donutMode === 'composition' ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按构成', 'By category')}
                        </button>
                        <button
                          type="button"
                          onClick={() => setDonutMode('servers')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            donutMode === 'servers' ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按服务器', 'By server')}
                        </button>
                      </div>}
                    </div>
                    <SimpleDonut
                      segments={donutMode === 'composition' ? compSegments : serverSegments}
                      centerLabel={formatBytes(nicTotal)}
                      centerSub={tr('对账总计', 'Total traffic')}
                      valueFormatter={(v) => formatBytes(v)}
                    />
                  </div>
                  <div className="text-[10px] m-muted mt-3 pt-2 border-t m-border leading-relaxed">
                    {donutMode === 'composition'
                      ? otherTotal > proxyTotal && nicTotal > 0
                        ? tr('当前 {0} 为非代理系统流量（如测速/更新/探针），实际代理仅占 {1}。', 'System traffic such as speed tests, updates and monitoring accounts for {0}. Proxy traffic accounts for {1}.', formatSharePct(otherTotal, nicTotal), formatSharePct(proxyTotal, nicTotal))
                        : tr('按天核对网卡与业务合计，取较大值。网卡多出的部分列为未归类。', 'Each day uses the higher of network traffic and service totals. Excess network traffic appears as unclassified.')
                      : tr('各服务器对账总流量占比，含代理、转发和未归类流量。', 'Each server’s share of total traffic, including proxy, relay and unclassified traffic.')}
                  </div>
                </div>
              </div>
            )
          })()}

          {/* Row 4: Needs Attention & Server Quota Progress with Cycle Tick */}
          {(access.users || access.servers) && <div className={access.servers ? 'grid grid-cols-1 lg:grid-cols-12 gap-4' : ''}>
            <div className="lg:col-span-5 m-card p-5">
              <div className="text-sm font-semibold mb-3">{tr('需要关注', 'Attention needed')}</div>
              {(dash.alerts || []).length === 0 ? (
                <div className="flex flex-col items-center justify-center py-6 text-center">
                  <SleepingCatIllustration />
                  <div className="text-xs font-medium mt-2">{tr('一切平稳，小猫安心打盹中', 'All clear. The cat can nap.')}</div>
                  <div className="text-[11px] m-muted mt-0.5">{tr('当前可查看的范围内没有告警', 'No alerts for the accounts or servers you can view.')}</div>
                </div>
              ) : (
                <div className="space-y-2 max-h-60 overflow-y-auto pr-1">
                  {(dash.alerts || []).map((al: any, idx: number) => (
                    <div
                      key={idx}
                      className="flex items-center justify-between px-3 py-2 rounded-xl m-subtle text-xs"
                    >
                      <div className="flex items-center gap-2">
                        <AlertTriangle
                          className="w-3.5 h-3.5 shrink-0"
                          style={{ color: al.severity === 'high' ? 'var(--m-danger)' : 'var(--m-amber)' }}
                        />
                        <span className="font-medium">{serverMessage(al.title)}</span>
                      </div>
                      <span className="font-mono m-muted">{al.detail}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>

            {access.servers && <div className="lg:col-span-7 m-card p-5">
              <div className="flex flex-wrap gap-1 items-center justify-between mb-3">
                <div className="text-sm font-semibold">{tr('服务器配额消耗与周期进度', 'Server quota and billing cycle')}</div>
                <span className="text-[11px] m-muted">{tr('竖线标记为当前计费周期已过比例', 'The vertical line shows how much of the billing cycle has passed')}</span>
              </div>
              <div className="space-y-3">
                {(dash.server_statuses || []).length === 0 ? (
                  <div className="text-xs m-muted py-6 text-center">{tr('尚未接入服务器', 'No servers connected yet')}</div>
                ) : (
                  (dash.server_statuses || []).map((s: any) => (
                    <div key={s.node_id} className="space-y-1">
                      <div className="flex items-center justify-between text-xs">
                        <div className="flex items-center gap-2">
                          <span
                            className="w-2 h-2 rounded-full"
                            style={{ background: s.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                          />
                          <RegionFlag code={s.region_code} />
                          <span className="font-medium">{s.name}</span>
                          {(s.pace_status === 'exhausted' || s.pace_status === 'exhaust_early') && (
                            <span className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-red-500/15 text-red-500">
                              {s.pace_status === 'exhausted' ? tr('配额已耗尽', 'Quota used up') : tr('预计提前耗尽', 'Likely to run out early')}
                            </span>
                          )}
                          {s.pace_status === 'fast' && (
                            <span className="px-1.5 py-0.5 rounded text-[10px] font-medium m-amber-pill">
                              {tr('消耗偏快', 'Usage running high')}
                            </span>
                          )}
                        </div>
                        <div className="font-mono text-[11px] m-muted">
                          {formatBytes(s.used_bytes)} /{' '}
                          {s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : tr('不限', 'Unlimited')} · ↓
                          {formatSpeed(s.down_bps)}
                        </div>
                      </div>
                      <SkinMeterBar
                        pct={Math.min(100, s.quota_pct || 0)}
                        color={
                          s.pace_status === 'exhausted' || s.pace_status === 'exhaust_early'
                            ? 'var(--m-danger)'
                            : s.pace_status === 'fast'
                              ? 'var(--m-amber)'
                              : 'var(--m-teal)'
                        }
                        label={tr('{0} · 月度配额', '{0} · Monthly quota', s.name)}
                        valueText={`${formatBytes(s.used_bytes)} / ${s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : tr('不限', 'Unlimited')}`}
                        detailText={
                          s.monthly_quota_bytes > 0
                            ? tr('实时下行 {0} · 已耗 {1}%', 'Download {0} · {1}% used', formatSpeed(s.down_bps), (s.quota_pct || 0).toFixed(1))
                            : tr('实时下行 {0} · 未设月限额', 'Download {0} · No monthly limit', formatSpeed(s.down_bps))
                        }
                        markerPct={s.monthly_quota_bytes > 0 ? Math.min(99, Math.max(1, s.elapsed_pct || 0)) : undefined}
                        markerTitle={s.monthly_quota_bytes > 0 ? tr('周期已过 {0}%', '{0}% of cycle elapsed', s.elapsed_pct) : undefined}
                      />
                    </div>
                  ))
                )}
              </div>
            </div>}
          </div>}
        </div>
      )}

      {/* ==================== TAB 2: USERS ANALYTICS ==================== */}
      {subTab === 'users' && usersData && (
        <div className="space-y-4">
          <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
            <KpiCard
              icon={<Users className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label={tr('用户总数', 'Total users')}
              value={`${usersData.kpi.total_users}`}
              sub={tr('今日活跃 {0} 人', '{0} active today', usersData.kpi.today_active)}
            />
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label={tr('人均已用流量', 'Average traffic per user')}
              value={formatBytes(usersData.kpi.avg_bytes)}
              sub={tr('按当前计费周期汇总', 'Current billing cycle')}
            />
            <KpiCard
              icon={<ShieldAlert className="w-4 h-4" style={{ color: 'var(--m-danger)' }} />}
              label={tr('流量预警', 'Quota alerts')}
              value={tr('{0} 超额', '{0} over quota', usersData.kpi.over_limit)}
              sub={tr('接近上限 (≥80%) {0} 人', '{0} near the limit (≥80%)', usersData.kpi.near_limit)}
            />
            <KpiCard
              icon={<AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label={tr('到期预警', 'Expiry alerts')}
              value={tr('{0} 临期', '{0} expiring soon', usersData.kpi.expiring_7d)}
              sub={tr('已过期 {0} 人', '{0} expired', usersData.kpi.expired_count)}
            />
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-4 m-card p-5">
              <div className="text-sm font-semibold mb-3">{tr('用户配额消耗分段', 'Users by quota usage')}</div>
              <div className="space-y-2.5">
                {[
                  ...((usersData.quota_buckets?.['不限流量'] || 0) > 0 ? ['不限流量'] : []),
                  '0-20%',
                  '20-50%',
                  '50-80%',
                  '80-100%',
                  '超额',
                ].map((bk) => {
                  const cnt = usersData.quota_buckets?.[bk] || 0
                  const max = Math.max(1, usersData.kpi.total_users || 1)
                  const colorMap: Record<string, string> = {
                    不限流量: 'var(--m-cocoa)',
                    '0-20%': 'var(--m-teal)',
                    '20-50%': 'var(--m-blue)',
                    '50-80%': 'var(--m-violet)',
                    '80-100%': 'var(--m-amber)',
                    超额: 'var(--m-danger)',
                  }
                  return (
                    <div key={bk} className="space-y-1">
                      <div className="flex justify-between text-xs">
                        <span>{bk === '不限流量' ? tr('不限流量', 'Unlimited') : bk === '超额' ? tr('超额', 'Over quota') : bk}</span>
                        <span className="font-mono m-muted">
                          {cnt} {tr('人 (', 'users (')}{formatSharePct(cnt, usersData.kpi.total_users || 0)})
                        </span>
                      </div>
                      <SkinMeterBar
                        pct={(cnt / max) * 100}
                        color={colorMap[bk] || 'var(--m-teal)'}
                        label={tr('配额分段 {0}', 'Quota range {0}', bk)}
                        valueText={tr('{0} / {1} 人', '{0} / {1} users', cnt, usersData.kpi.total_users || 0)}
                        detailText={tr('占比 {0}', 'Share {0}', formatSharePct(cnt, usersData.kpi.total_users || 0))}
                      />
                    </div>
                  )
                })}
              </div>
            </div>

            <div className="lg:col-span-4 m-card p-5">
              {(() => {
                const dist = usersData.plan_dist || []
                const totalPlanBytes = dist.reduce((acc: number, p: any) => acc + (Number(p.bytes) || 0), 0)
                const hasBytes = totalPlanBytes > 0
                const mode: 'bytes' | 'users' =
                  planDonutMode === 'auto' ? (hasBytes ? 'bytes' : 'users') : planDonutMode
                const showBytes = mode === 'bytes' && hasBytes
                return (
                  <>
                    <div className="flex items-center justify-between gap-2 mb-3">
                      <div className="text-sm font-semibold">{tr('套餐人数与流量分布', 'Users and traffic by plan')}</div>
                      <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setPlanDonutMode('bytes')}
                          disabled={!hasBytes}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer disabled:opacity-40 ${
                            showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按流量', 'By traffic')}
                        </button>
                        <button
                          type="button"
                          onClick={() => setPlanDonutMode('users')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            !showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按人数', 'By users')}
                        </button>
                      </div>
                    </div>
                    <SimpleDonut
                      segments={dist.map((p: any, i: number) => ({
                        name: p.name || tr('未分组', 'Ungrouped'),
                        value: showBytes ? Number(p.bytes) || 0 : Number(p.users) || 0,
                        valueText: showBytes ? formatBytes(p.bytes || 0) : tr('{0} 人', '{0} users', p.users || 0),
                        sub: showBytes ? tr('{0} 人', '{0} users', p.users || 0) : tr('已用 {0}', 'Used {0}', formatBytes(p.bytes || 0)),
                        color: PALETTE[i % PALETTE.length],
                      }))}
                      centerLabel={showBytes ? formatBytes(totalPlanBytes) : tr('{0} 人', '{0} users', usersData.kpi.total_users)}
                      centerSub={showBytes ? tr('套餐总流量', 'Total plan traffic') : tr('用户总数', 'Total users')}
                      valueFormatter={(v) => (showBytes ? formatBytes(v) : tr('{0} 人', '{0} users', v))}
                    />
                  </>
                )
              })()}
            </div>

            <div className="lg:col-span-4 m-card p-5">
              <div className="text-sm font-semibold mb-1">{tr('近 30 天日活用户 (DAU)', 'Daily active users, past 30 days')}</div>
              <MiniBarChart
                values={(usersData.dau_30d || []).map((d: any) => ({ label: d.date, val: d.count }))}
                color="var(--m-blue)"
                unit={tr('人', 'users')}
              />
            </div>
          </div>

          <div className="m-card p-5">
            <div className="flex items-center justify-between mb-3">
              <div className="text-sm font-semibold">{tr('用户实时流量明细', 'Live user traffic')}</div>
              <label className="inline-flex items-center gap-1.5 text-xs m-muted cursor-pointer">
                <input
                  type="checkbox"
                  checked={onlyOnline}
                  onChange={(e) => setOnlyOnline(e.target.checked)}
                  className="rounded"
                />
                {tr('仅看当前在线', 'Online only')}
              </label>
            </div>
            <div className="overflow-x-auto">
              <table className="w-full text-xs text-left">
                <thead>
                  <tr className="m-muted border-b m-border">
                    <th className="py-2 pr-3">{tr('用户', 'Users')}</th>
                    <th className="py-2 pr-3">{tr('套餐', 'Plans')}</th>
                    <th className="py-2 pr-3">{tr('已用 / 配额', 'Used / Quota')}</th>
                    <th className="py-2 pr-3">{tr('周期上/下行', 'Up / Down this cycle')}</th>
                    <th className="py-2 pr-3">{tr('实时速率', 'Live speed')}</th>
                    <th className="py-2 pr-3">{tr('连接 / IP', 'Connections / IPs')}</th>
                    <th className="py-2">{tr('到期时间', 'Expires')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y m-border">
                  {(usersData.users || [])
                    .filter((u: any) => !onlyOnline || u.online)
                    .map((u: any) => {
                      const pct = u.limit_bytes > 0 ? Math.min(100, (u.used_bytes / u.limit_bytes) * 100) : 0
                      return (
                        <tr key={u.id}>
                          <td className="py-2.5 pr-3 font-medium">
                            <span
                              className="inline-block w-2 h-2 rounded-full mr-1.5"
                              style={{ background: u.online ? 'var(--m-teal)' : 'var(--m-border)' }}
                            />
                            {u.username}
                          </td>
                          <td className="py-2.5 pr-3 m-muted">{u.plan_name || '—'}</td>
                          <td className="py-2.5 pr-3 min-w-[140px]">
                            <div className="font-mono text-[11px]">
                              {formatBytes(u.used_bytes)} / {u.limit_bytes > 0 ? formatBytes(u.limit_bytes) : tr('不限', 'Unlimited')}
                            </div>
                            {u.limit_bytes > 0 && (
                              <div className="mt-1">
                                <SkinMeterBar
                                  pct={pct}
                                  color={pct >= 100 ? 'var(--m-danger)' : pct >= 80 ? 'var(--m-amber)' : 'var(--m-rose)'}
                                  label={tr('{0} · 配额消耗', '{0} · Quota usage', u.username)}
                                  valueText={`${formatBytes(u.used_bytes)} / ${formatBytes(u.limit_bytes)}`}
                                  detailText={tr('当前周期已使用 {0}%', '{0}% used this cycle', pct.toFixed(1))}
                                />
                              </div>
                            )}
                          </td>
                          <td className="py-2.5 pr-3 font-mono text-[11px] m-muted">
                            ↑{formatBytes(u.up_bytes)} / ↓{formatBytes(u.down_bytes)}
                          </td>
                          <td className="py-2.5 pr-3 font-mono text-[11px]">
                            {u.online ? (
                              <span style={{ color: 'var(--m-teal)' }}>
                                ↑{formatSpeed(u.live_up_bps)} ↓{formatSpeed(u.live_down_bps)}
                              </span>
                            ) : (
                              <span className="m-muted">{tr('离线', 'Offline')}</span>
                            )}
                          </td>
                          <td className="py-2.5 pr-3 font-mono">
                            {u.conns} / {u.online_ips}
                          </td>
                          <td className="py-2.5 text-[11px] m-muted">{formatShortDate(u.expire_at)}</td>
                        </tr>
                      )
                    })}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      )}

      {/* ==================== TAB 3: NODES ANALYTICS ==================== */}
      {subTab === 'nodes' && nodesData && (
        <div className="space-y-4">
          <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
            <KpiCard
              icon={<Wifi className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label={tr('入站节点总数', 'Total inbound nodes')}
              value={`${nodesData.kpi.total_nodes}`}
              sub={tr('分布于 {0} 台服务器', 'Across {0} servers', nodesData.kpi.server_count)}
            />
            <KpiCard
              icon={<Activity className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label={tr('活跃节点', 'Active nodes')}
              value={`${nodesData.kpi.active_nodes}`}
              sub={tr('所选周期内有流量记录', 'Recorded traffic in the selected period')}
            />
            <KpiCard
              icon={<Cpu className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label={tr('最繁忙节点', 'Busiest node')}
              value={nodesData.kpi.busiest_name || tr('暂无', 'None')}
              sub={formatBytes(nodesData.kpi.busiest_bytes)}
            />
            <KpiCard
              icon={<Server className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label={tr('协议种类', 'Protocols')}
              value={tr('{0} 种', '{0} types', (nodesData.protocol_dist || []).filter((p: any) => p.count > 0).length)}
              sub={tr('代理总计 {0}', 'Total proxy traffic {0}', formatBytes(nodesData.kpi.period_total_bytes || 0))}
            />
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-5 m-card p-5">
              {(() => {
                const pdist = nodesData.protocol_dist || []
                const totalProtoBytes = pdist.reduce((acc: number, p: any) => acc + (Number(p.bytes) || 0), 0)
                const hasProtoBytes = totalProtoBytes > 0
                const mode: 'bytes' | 'count' =
                  protoDonutMode === 'auto' ? (hasProtoBytes ? 'bytes' : 'count') : protoDonutMode
                const showBytes = mode === 'bytes' && hasProtoBytes
                return (
                  <>
                    <div className="flex items-center justify-between gap-2 mb-3">
                      <div className="text-sm font-semibold">{tr('协议分布占比', 'Protocol mix')}</div>
                      <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setProtoDonutMode('bytes')}
                          disabled={!hasProtoBytes}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer disabled:opacity-40 ${
                            showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按流量', 'By traffic')}
                        </button>
                        <button
                          type="button"
                          onClick={() => setProtoDonutMode('count')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            !showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          {tr('按节点数', 'By node count')}
                        </button>
                      </div>
                    </div>
                    <SimpleDonut
                      segments={pdist.filter((p: any) => showBytes || p.count > 0).map((p: any, i: number) => ({
                        name: p.count === 0 ? tr('已删除入站', 'Deleted inbound') : p.protocol,
                        value: showBytes ? Number(p.bytes) || 0 : Number(p.count) || 0,
                        valueText: showBytes ? formatBytes(p.bytes || 0) : tr('{0} 个', '{0} items', p.count || 0),
                        sub: p.count === 0 ? tr('历史记录', 'History') : showBytes ? tr('{0} 个入站', '{0} inbounds', p.count || 0) : formatBytes(p.bytes || 0),
                        color: PALETTE[i % PALETTE.length],
                      }))}
                      centerLabel={showBytes ? formatBytes(totalProtoBytes) : tr('{0} 个', '{0} items', nodesData.kpi.total_nodes)}
                      centerSub={showBytes ? tr('代理总流量', 'Total proxy traffic') : tr('入站总数', 'Total inbounds')}
                      valueFormatter={(v) => (showBytes ? formatBytes(v) : tr('{0} 个', '{0} items', v))}
                    />
                  </>
                )
              })()}
            </div>
            <div className="lg:col-span-7 m-card p-5">
              {(() => {
                const nodeRows = nodesData.nodes || []
                const totalNodeBytes = nodeRows.reduce((acc: number, n: any) => acc + (Number(n.total_bytes) || 0), 0)
                const maxNodeBytes = Math.max(1, ...nodeRows.map((n: any) => Number(n.total_bytes) || 0))
                return (
                  <>
                    <div className="flex items-center justify-between gap-2 mb-3">
                      <div className="text-sm font-semibold">{tr('节点流量热力分布', 'Node traffic heatmap')}</div>
                      <span className="text-[10px] font-mono m-muted">{tr('代理总计', 'Proxy total')} {formatBytes(totalNodeBytes)}</span>
                    </div>
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
                      {nodeRows.length === 0 ? (
                        <div className="col-span-full text-xs m-muted py-8 text-center">{tr('暂无代理入站', 'No proxy inbounds')}</div>
                      ) : (
                        nodeRows.map((n: any, idx: number) => {
                          const bytes = Number(n.total_bytes) || 0
                          const tintPct = bytes > 0 ? Math.round(7 + (bytes / maxNodeBytes) * 18) : 3
                          return (
                            <div
                              key={n.id}
                              className="p-3 rounded-xl border m-border flex flex-col justify-between"
                              style={{
                                background: `color-mix(in srgb, ${PALETTE[idx % PALETTE.length]} ${tintPct}%, transparent)`,
                              }}
                            >
                              <div className="flex items-center justify-between gap-1">
                                <span className="text-xs font-semibold truncate">{n.id === 0 ? tr('已删除入站节点', 'Deleted nodes') : n.name}</span>
                                <span className="text-[10px] font-mono px-1.5 py-0.5 rounded m-card shrink-0">
                                  {n.id === 0 ? tr('历史', 'History') : n.protocol}
                                </span>
                              </div>
                              <div className="mt-2 flex items-end justify-between gap-1">
                                <span className="text-[11px] m-muted truncate">{n.id === 0 ? tr('历史记录', 'History') : n.server_name}</span>
                                <span className="text-xs font-mono font-semibold shrink-0">
                                  {formatBytes(bytes)}
                                  {totalNodeBytes > 0 && (
                                    <span className="ml-1 text-[10px] font-normal m-muted">
                                      ({formatSharePct(bytes, totalNodeBytes)})
                                    </span>
                                  )}
                                </span>
                              </div>
                            </div>
                          )
                        })
                      )}
                    </div>
                  </>
                )
              })()}
            </div>
          </div>

          <div className="m-card p-5 overflow-x-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="m-muted border-b m-border">
                  <th className="py-2 pr-3">{tr('节点名称', 'Node name')}</th>
                  <th className="py-2 pr-3">{tr('所属服务器', 'Server')}</th>
                  <th className="py-2 pr-3">{tr('协议', 'Protocol')}</th>
                  <th className="py-2 pr-3">{tr('双栈入口 / 出口', 'Dual-stack entry / exit')}</th>
                  <th className="py-2 pr-3">{tr('上传', 'Upload')}</th>
                  <th className="py-2 pr-3">{tr('下载', 'Download')}</th>
                  <th className="py-2">{tr('总计', 'Total')}</th>
                </tr>
              </thead>
              <tbody className="divide-y m-border">
                {(nodesData.nodes || []).map((n: any) => (
                  <tr key={n.id}>
                    <td className="py-2.5 pr-3 font-medium">{n.id === 0 ? tr('已删除入站节点', 'Deleted nodes') : n.name}</td>
                    <td className="py-2.5 pr-3">
                      <span className="inline-flex items-center gap-1.5">
                        <RegionFlag code={n.region_code} />
                        {n.id === 0 ? tr('历史记录', 'History') : n.server_name}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 font-mono">{n.id === 0 ? '—' : n.protocol}</td>
                    <td className="py-2.5 pr-3 text-[11px] m-muted">
                      {n.id === 0 ? '—' : tr('入:{0} / 出:{1}', 'In: {0} / Out: {1}', formatEntryExitLabel(n.entry_ip_mode), formatEntryExitLabel(n.exit_ip_mode))}
                    </td>
                    <td className="py-2.5 pr-3 font-mono">{formatBytes(n.up_bytes)}</td>
                    <td className="py-2.5 pr-3 font-mono">{formatBytes(n.down_bytes)}</td>
                    <td className="py-2.5 font-mono font-semibold">{formatBytes(n.total_bytes)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* ==================== TAB 4: SERVERS ANALYTICS ==================== */}
      {subTab === 'servers' && serversData && (
        <div className="space-y-4">
          <div className="grid grid-cols-2 lg:grid-cols-5 gap-3">
            <KpiCard
              icon={<Server className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label={tr('在线服务器', 'Online servers')}
              value={`${serversData.kpi.online_servers} / ${serversData.kpi.total_servers}`}
              sub={tr('{0} 活跃连接', '{0} active connections', serversData.kpi.active_conns)}
            />
            <KpiCard
              icon={<ArrowDown className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label={tr('合计实时带宽', 'Total live bandwidth')}
              value={formatSpeed((serversData.kpi.total_up_bps || 0) + (serversData.kpi.total_down_bps || 0))}
              sub={`↑${formatSpeed(serversData.kpi.total_up_bps)} ↓${formatSpeed(serversData.kpi.total_down_bps)}`}
            />
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label={tr('本周期总耗流量', 'Traffic this cycle')}
              value={formatBytes(serversData.kpi.period_used)}
              sub={tr('按各机重置日 · 吃紧 {0} 台', 'Based on each server’s reset date · {0} running low', serversData.kpi.tight_servers)}
            />
            <KpiCard
              icon={<AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label={tr('30 天内待续费', 'Renewals due within 30 days')}
              value={`¥${Number(serversData.kpi.this_month_cny || 0).toFixed(2)}`}
              sub={tr('按汇率自动折算人民币', 'Converted to CNY at current rates')}
            />
            <KpiCard
              icon={<ArrowUp className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label={tr('下月预估续费', 'Estimated renewals next month')}
              value={`¥${Number(serversData.kpi.next_month_cny || 0).toFixed(2)}`}
              sub={tr('未来 31-60 天到期', 'Due in 31–60 days')}
            />
          </div>

          {/* 45-Degree Quota Burn-Slope Scatter & 60-Day Renewal Timeline */}
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-6 m-card p-5">
              <div className="flex items-center justify-between mb-2">
                <div>
                  <div className="text-sm font-semibold">{tr('45° 配额消耗斜率散点图', 'Quota usage vs. time elapsed')}</div>
                  <div className="text-[11px] m-muted">{tr('对角线上方代表流量消耗快于时间流逝', 'Points above the diagonal are using quota faster than expected')}</div>
                </div>
              </div>
              <QuotaSlopeScatter points={serversData.slope_points || []} />
            </div>

            <div className="lg:col-span-6 m-card p-5">
              <div className="text-sm font-semibold mb-2">{tr('未来 60 天服务器续费日历', 'Server renewals in the next 60 days')}</div>
              {(serversData.renewals_60d || []).length === 0 ? (
                <div className="flex flex-col items-center justify-center py-8 text-center">
                  <SleepingCatIllustration />
                  <div className="text-xs m-muted mt-2">{tr('未来 60 天内暂无待续费服务器', 'No server renewals due in the next 60 days')}</div>
                </div>
              ) : (
                <div className="space-y-2.5 max-h-56 overflow-y-auto pr-1">
                  {(serversData.renewals_60d || []).map((r: any) => (
                    <div
                      key={r.node_id}
                      className="flex items-center justify-between px-3.5 py-2.5 rounded-xl m-subtle text-xs"
                    >
                      <div className="flex items-center gap-2.5">
                        <span
                          className={`px-2 py-0.5 rounded-full font-mono text-[11px] font-semibold ${
                            r.days_left <= 7 ? 'bg-red-500/15 text-red-500' : 'm-rose-pill'
                          }`}
                        >
                          {r.expire_date} {tr('· 剩', '· Left')} {r.days_left} {tr('天', 'days')}
                        </span>
                        <span className="font-medium">{r.name}</span>
                      </div>
                      <div className="font-mono text-right">
                        <span className="font-semibold">
                          {r.currency} {r.amount}
                        </span>
                        <span className="m-muted ml-1.5">(≈ ¥{r.amount_cny})</span>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>

          {/* Per-Server Mini Speed Cards */}
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-3">
            {(serversData.servers || []).map((s: any) => (
              <div key={s.id} className="m-card p-4 space-y-2.5">
                <div className="flex items-center justify-between">
                  <div className="flex items-center gap-2">
                    <span
                      className="w-2 h-2 rounded-full"
                      style={{ background: s.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                    />
                    <RegionFlag code={s.region_code} />
                    <span className="text-xs font-semibold">{s.name}</span>
                  </div>
                  <span className="text-[11px] font-mono m-muted">
                    {s.online_users} {tr('人 ·', 'users ·')} {s.conns} {tr('连', 'connections')}
                  </span>
                </div>
                <div className="flex items-center justify-between text-[11px] font-mono">
                  <span style={{ color: 'var(--m-rose)' }}>↑ {formatSpeed(s.up_bps)}</span>
                  <span style={{ color: 'var(--m-teal)' }}>↓ {formatSpeed(s.down_bps)}</span>
                </div>
                <LiveSpeedAreaChart points={s.speed_history || []} compact />
                <div className="flex items-center justify-between text-[11px] m-muted pt-1 border-t m-border">
                  <span>
                    {tr('已用', 'Used')} {formatBytes(s.used_bytes)} /{' '}
                    {s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : tr('不限', 'Unlimited')}
                  </span>
                  <span>{tr('每月', 'Monthly reset on day')} {s.reset_day} {tr('日重置', 'of the month')}</span>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

/* ==================== Reusable Crisp SVG Charts ==================== */

const KpiCard: React.FC<{ icon: React.ReactNode; label: string; value: string; sub: string }> = ({
  icon,
  label,
  value,
  sub,
}) => (
  <div className="m-card p-4">
    <div className="flex items-center justify-between mb-2">
      <span className="text-[11px] m-muted">{label}</span>
      {icon}
    </div>
    <div className="skin-kpi-num text-lg font-bold tracking-tight truncate">{value}</div>
    <div className="text-[11px] m-muted mt-1 truncate">{sub}</div>
  </div>
)

const HorizontalRankBars: React.FC<{
  items: { label: string; value: number; sub: string }[]
  color: string
  totalBase?: number
  nicTotal?: number
  baseLabel?: string
}> = ({ items, color, totalBase, nicTotal, baseLabel = tr('总量', 'Total') }) => {
  if (!items.length) return <div className="text-xs m-muted py-6 text-center">{tr('暂无记录', 'No records')}</div>
  const sumItems = items.reduce((acc, x) => acc + Math.max(0, x.value), 0)
  const denom = Math.max(totalBase || 0, sumItems)
  return (
    <div className="space-y-2.5">
      {items.slice(0, 6).map((item, idx) => {
        const val = Math.max(0, item.value)
        const rawPct = denom > 0 ? Math.min(100, (val / denom) * 100) : 0
        const barPct = val > 0 ? Math.max(1.5, rawPct) : 0
        const shareText = formatSharePct(val, denom)
        const nicShare =
          nicTotal && nicTotal > 0 && nicTotal !== denom
            ? tr(' · 占对账总计 {0}', ' · {0} of total', formatSharePct(val, nicTotal))
            : ''
        return (
          <div key={idx} className="space-y-1">
            <div className="flex items-center justify-between text-xs gap-2">
              <span className="font-medium truncate">{item.label}</span>
              <span className="font-mono shrink-0 flex items-center gap-1.5">
                <span>{formatBytes(val)}</span>
                <span className="text-[10px] m-muted">({shareText})</span>
              </span>
            </div>
            <SkinMeterBar
              pct={barPct}
              color={color}
              label={item.label}
              valueText={`${formatBytes(val)} (${shareText})`}
              detailText={tr('占{0} {1}{2} · {3}', 'Share of {0}: {1}{2} · {3}', baseLabel, shareText, nicShare, item.sub)}
            />
            <div className="text-[10px] m-muted truncate">{item.sub}</div>
          </div>
        )
      })}
    </div>
  )
}

interface DonutSegment {
  name: string
  value: number
  color: string
  valueText?: string
  sub?: string
}

const SimpleDonut: React.FC<{
  segments: DonutSegment[]
  centerLabel: string
  centerSub: string
  valueFormatter?: (v: number) => string
}> = ({ segments, centerLabel, centerSub, valueFormatter }) => {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const clean = segments.map((s) => ({ ...s, value: Math.max(0, Number(s.value) || 0) }))
  // Collapse tail segments beyond 5 into "其他" so the ring and legend always reconcile to 100%.
  const displaySegments: DonutSegment[] =
    clean.length <= 6
      ? clean
      : [
          ...clean.slice(0, 5),
          {
            name: tr('其他 ({0}项)', 'Other ({0} items)', clean.length - 5),
            value: clean.slice(5).reduce((a, x) => a + x.value, 0),
            color: 'var(--m-cocoa)',
          },
        ]

  const total = displaySegments.reduce((acc, s) => acc + s.value, 0)
  const r = 46
  const circ = 2 * Math.PI * r
  let offset = 0
  const activeSeg = hoverIdx !== null ? displaySegments[hoverIdx] : null
  const fmtVal = (s: DonutSegment) =>
    s.valueText ?? (valueFormatter ? valueFormatter(s.value) : String(s.value))

  return (
    <div className="flex items-center gap-3.5" onMouseLeave={() => setHoverIdx(null)}>
      <svg width="122" height="122" viewBox="0 0 124 124" className="shrink-0 select-none">
        <circle cx="62" cy="62" r={r} fill="none" stroke="var(--m-subtle)" strokeWidth="14" />
        {total > 0 &&
          displaySegments.map((s, i) => {
            if (s.value <= 0) return null
            const len = (s.value / total) * circ
            const dashOffset = -offset
            offset += len
            const isHovered = hoverIdx === i
            const dimmed = hoverIdx !== null && !isHovered
            return (
              <circle
                key={i}
                cx="62"
                cy="62"
                r={r}
                fill="none"
                stroke={s.color}
                strokeWidth={isHovered ? 17 : 14}
                strokeDasharray={`${len} ${circ}`}
                strokeDashoffset={dashOffset}
                transform="rotate(-90 62 62)"
                opacity={dimmed ? 0.35 : 1}
                className="cursor-pointer"
                style={{ transition: 'stroke-width 140ms ease, opacity 140ms ease' }}
                onMouseEnter={() => setHoverIdx(i)}
              />
            )
          })}
        <text x="62" y="58" textAnchor="middle" fontSize="11.5" fontWeight="700" fill="var(--m-text)">
          {activeSeg ? fmtVal(activeSeg) : centerLabel}
        </text>
        <text x="62" y="72" textAnchor="middle" fontSize="9" fill="var(--m-muted)">
          {activeSeg ? formatSharePct(activeSeg.value, total) : centerSub}
        </text>
      </svg>
      <div className="flex-1 space-y-1.5 text-[11px] min-w-0">
        {displaySegments.length === 0 ? (
          <div className="text-xs m-muted py-4 text-center">{tr('暂无数据', 'No data yet')}</div>
        ) : (
          displaySegments.map((s, i) => {
            const isHovered = hoverIdx === i
            return (
              <div
                key={i}
                onMouseEnter={() => setHoverIdx(i)}
                className={`rounded-lg px-1.5 py-1 transition cursor-default ${
                  isHovered ? 'm-subtle' : ''
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1.5 min-w-0">
                    <span className="w-2.5 h-2.5 rounded-full shrink-0" style={{ background: s.color }} />
                    <span className="truncate font-medium">{s.name}</span>
                  </span>
                  <span className="font-mono shrink-0 text-[10.5px]">
                    <span className="font-semibold">{fmtVal(s)}</span>
                    <span className="m-muted ml-1">({formatSharePct(s.value, total)})</span>
                  </span>
                </div>
                {s.sub && <div className="text-[10px] m-muted pl-4 truncate mt-0.5">{s.sub}</div>}
              </div>
            )
          })
        )}
      </div>
    </div>
  )
}

const MiniBarChart: React.FC<{
  values: { label: string; val: number }[]
  color: string
  unit?: string
}> = ({ values, color, unit = '' }) => {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const max = Math.max(1, ...values.map((v) => v.val))
  const peak = values.reduce((m, v) => (v.val > m ? v.val : m), 0)
  const activeDays = values.filter((v) => v.val > 0).length
  const active = hoverIdx !== null ? values[hoverIdx] : null
  return (
    <div>
      <div className="flex items-center justify-between text-[11px] m-muted mb-1">
        <span>
          {active ? (
            <span className="font-mono" style={{ color: 'var(--m-text)' }}>
              {active.label} · <strong>{active.val}</strong> {unit}
            </span>
          ) : (
            <>{tr('峰值', 'Peak')} {peak} {unit} {tr('· 活跃', '· Active')} {activeDays} {tr('天', 'days')}</>
          )}
        </span>
      </div>
      <div className="h-28 flex items-end gap-1 pt-2" onMouseLeave={() => setHoverIdx(null)}>
        {values.map((v, idx) => (
          <div
            key={v.label}
            title={`${v.label}: ${v.val}${unit}`}
            onMouseEnter={() => setHoverIdx(idx)}
            className="flex-1 rounded-t-sm transition-all cursor-pointer"
            style={{
              height: `${v.val > 0 ? Math.max(8, (v.val / max) * 100) : 4}%`,
              background: color,
              opacity: hoverIdx === idx ? 1 : v.val > 0 ? 0.85 : 0.16,
            }}
          />
        ))}
      </div>
    </div>
  )
}

const QuotaSlopeScatter: React.FC<{
  points: { node_id: number; name: string; elapsed_pct: number; used_pct: number }[]
}> = ({ points }) => {
  const [hoverId, setHoverId] = useState<number | null>(null)
  const w = 360
  const h = 190
  const pad = 26
  const pw = w - pad * 2
  const ph = h - pad * 2
  const active = hoverId !== null ? points.find((p) => p.node_id === hoverId) : null
  return (
    <div className="space-y-1">
      <div className="h-4 text-[11px] m-muted font-mono">
        {active ? (
          <span style={{ color: 'var(--m-text)' }}>
            {active.name}{tr('：时间已过', ': Time elapsed')} {active.elapsed_pct}{tr('% · 配额已用', '% · Quota used')} {active.used_pct}%
          </span>
        ) : (
          <span>{tr('悬停散点查看各服务器时间与配额对比', 'Hover over a point to compare elapsed time and quota usage for each server')}</span>
        )}
      </div>
      <svg viewBox={`0 0 ${w} ${h}`} className="w-full h-44" onMouseLeave={() => setHoverId(null)}>
        <rect x={pad} y={pad} width={pw} height={ph} fill="var(--m-subtle)" rx="8" />
        {/* Danger upper triangle above 45-deg line */}
        <polygon
          points={`${pad},${pad} ${pad + pw},${pad} ${pad},${pad + ph}`}
          fill="var(--m-danger)"
          opacity="0.07"
        />
        <line
          x1={pad}
          y1={pad + ph}
          x2={pad + pw}
          y2={pad}
          stroke="var(--m-cocoa)"
          strokeDasharray="4 4"
          strokeWidth="1.5"
        />
        <text x={pad + pw / 2} y={h - 6} textAnchor="middle" fontSize="9" fill="var(--m-muted)">
          {tr('周期时间已过比例 (0% - 100%)', 'Billing cycle elapsed (0% – 100%)')}
        </text>
        <text
          x={8}
          y={pad + ph / 2}
          fontSize="9"
          fill="var(--m-muted)"
          transform={`rotate(-90 8 ${pad + ph / 2})`}
          textAnchor="middle"
        >
          {tr('配额消耗比例', 'Quota used')}
        </text>
        {points.map((p) => {
          const cx = pad + (Math.min(100, p.elapsed_pct) / 100) * pw
          const cy = pad + ph - (Math.min(100, p.used_pct) / 100) * ph
          const fast = p.used_pct > p.elapsed_pct
          const alignEnd = cx > w * 0.65
          const isHovered = hoverId === p.node_id
          return (
            <g
              key={p.node_id}
              className="cursor-pointer"
              onMouseEnter={() => setHoverId(p.node_id)}
            >
              <circle
                cx={cx}
                cy={cy}
                r={isHovered ? 7 : 5.5}
                fill={fast ? 'var(--m-danger)' : 'var(--m-teal)'}
              />
              <text
                x={alignEnd ? cx - 8 : cx + 8}
                y={cy + 3}
                textAnchor={alignEnd ? 'end' : 'start'}
                fontSize="9"
                fill="var(--m-text)"
              >
                {p.name}
              </text>
            </g>
          )
        })}
      </svg>
    </div>
  )
}
