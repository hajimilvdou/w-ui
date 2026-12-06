import React, { useEffect, useRef, useState } from 'react'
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
import { fetchSwr, readSwrCache } from '@shared/swrCache'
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
  const [subTab, setSubTab] = useState<SubTab>('dashboard')
  const [range, setRange] = useState<RangeOpt>('month')
  const [loading, setLoading] = useState(false)
  const [dash, setDash] = useState<any>(() => readSwrCache(analyticsURL('dashboard', 'month')) ?? null)
  const [usersData, setUsersData] = useState<any>(() => readSwrCache(analyticsURL('users', 'month')) ?? null)
  const [nodesData, setNodesData] = useState<any>(() => readSwrCache(analyticsURL('nodes', 'month')) ?? null)
  const [serversData, setServersData] = useState<any>(() => readSwrCache(analyticsURL('servers', 'month')) ?? null)
  const [onlyOnline, setOnlyOnline] = useState(false)
  const [donutMode, setDonutMode] = useState<'composition' | 'servers'>('composition')
  const [planDonutMode, setPlanDonutMode] = useState<'auto' | 'bytes' | 'users'>('auto')
  const [protoDonutMode, setProtoDonutMode] = useState<'auto' | 'bytes' | 'count'>('auto')
  const [ipCert, setIpCert] = useState<SubIPCertStatus | null>(null)
  const [ipCertModalOpen, setIpCertModalOpen] = useState(false)
  const abortRef = useRef<AbortController | null>(null)
  const reqSeqRef = useRef(0)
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
    loadIpCertStatus()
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

  const load = async (tab = subTab, rng = range, silent = false) => {
    const url = analyticsURL(tab, rng)
    const cached = readSwrCache(url)
    if (cached !== undefined) {
      if (tab === 'dashboard') setDash(cached)
      else if (tab === 'users') setUsersData(cached)
      else if (tab === 'nodes') setNodesData(cached)
      else setServersData(cached)
    }

    abortRef.current?.abort()
    const ctrl = new AbortController()
    abortRef.current = ctrl
    const seq = ++reqSeqRef.current
    if (!silent) setLoading(true)
    try {
      const res = await fetchSwr(url, { signal: ctrl.signal })
      if (seq === reqSeqRef.current && mountedRef.current) {
        if (tab === 'dashboard') setDash(res)
        else if (tab === 'users') setUsersData(res)
        else if (tab === 'nodes') setNodesData(res)
        else setServersData(res)
      }
    } catch (err: any) {
      if (err?.name === 'AbortError' || !mountedRef.current) return
      if (!silent) {
        notify(err.message || '加载流量统计失败', 'err')
      }
    } finally {
      if (seq === reqSeqRef.current && mountedRef.current && !silent) setLoading(false)
    }
  }

  useEffect(() => {
    load(subTab, range, false)
    const onTick = () => {
      if (document.visibilityState === 'visible') {
        load(subTab, range, true)
      }
    }
    const timer = window.setInterval(onTick, 15000)
    document.addEventListener('visibilitychange', onTick)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onTick)
      abortRef.current?.abort()
    }
  }, [subTab, range])

  const subTabs: { id: SubTab; label: string }[] = [
    { id: 'dashboard', label: '仪表盘' },
    { id: 'users', label: '用户' },
    { id: 'nodes', label: '节点' },
    { id: 'servers', label: '服务器' },
  ]

  const currentTabReady =
    (subTab === 'dashboard' && Boolean(dash)) ||
    (subTab === 'users' && Boolean(usersData)) ||
    (subTab === 'nodes' && Boolean(nodesData)) ||
    (subTab === 'servers' && Boolean(serversData))

  return (
    <div className="space-y-4">
      {/* Header Row: 4-tab switcher + Sub-IP HTTPS Warning Badge + Time Range Pills */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="inline-flex items-center gap-1.5 p-1.5 rounded-full m-card">
            {subTabs.map((t) => (
              <button
                key={t.id}
                onClick={() => setSubTab(t.id)}
                className={`px-4 py-1.5 rounded-full text-xs font-medium transition cursor-pointer ${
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
              title="点击查看 Let's Encrypt 公网 IP HTTPS 证书检测详情与解决方案"
            >
              <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
              <span>
                {ipCert.cert_valid
                  ? `IP 证书续签失败（剩约 ${ipCert.hours_left ?? 0}h）· 点击排查`
                  : '订阅 HTTPS IP 证书未就绪 · 点击排查'}
              </span>
            </button>
          )}
        </div>

        <div className="flex items-center gap-2">
          {subTab !== 'servers' && (
            <div className="inline-flex items-center gap-1 p-1 rounded-full m-card">
              {(
                [
                  ['today', '今天'],
                  ['week', '本周'],
                  ['month', '本月'],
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
              load(subTab, range)
              loadIpCertStatus()
            }}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-card text-xs font-medium hover:opacity-80 cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            刷新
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

      {!currentTabReady && <DashboardSkeleton />}

      {/* ==================== TAB 1: DASHBOARD ==================== */}
      {subTab === 'dashboard' && dash && (
        <div className="space-y-4">
          {/* 5 KPI Cards */}
          <div className="grid grid-cols-2 lg:grid-cols-5 gap-3">
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label="周期网卡总流量"
              value={formatBytes(dash.kpi.period_used_bytes)}
              sub={
                (dash.kpi.period_other_bytes || 0) > 0
                  ? `代理 ${formatBytes(dash.kpi.period_proxy_bytes || 0)} · 其他 ${formatBytes(dash.kpi.period_other_bytes || 0)}`
                  : `计入 ${dash.kpi.counted_servers} 台服务器`
              }
            />
            <KpiCard
              icon={<Activity className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label="实时总速率"
              value={formatSpeed((dash.kpi.live_up_bps || 0) + (dash.kpi.live_down_bps || 0))}
              sub={`上 ${formatSpeed(dash.kpi.live_up_bps)} / 下 ${formatSpeed(dash.kpi.live_down_bps)}`}
            />
            <KpiCard
              icon={<Users className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label="在线会话"
              value={`${dash.kpi.online_users} 人`}
              sub={`${dash.kpi.active_conns} 连接 · ${dash.kpi.online_ips} 在线 IP`}
            />
            <KpiCard
              icon={<Server className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label="服务器状态"
              value={`${dash.kpi.online_servers} / ${dash.kpi.total_servers}`}
              sub={`限额池消耗 ${dash.kpi.limited_quota_pct}%`}
            />
            <KpiCard
              icon={<ShieldAlert className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label="待处理关注"
              value={`${(dash.alerts || []).length} 项`}
              sub={`超额 ${dash.kpi.over_limit_users} · 快到期 ${dash.kpi.expiring_users}`}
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
              label: u.username,
              value: u.total_bytes || 0,
              sub: u.deleted
                ? `已删账号历史记录 · 上 ${formatBytes(u.up_bytes)} · 下 ${formatBytes(u.down_bytes)}`
                : `上 ${formatBytes(u.up_bytes)} · 下 ${formatBytes(u.down_bytes)}`,
            }))
            const topNodeItems = (dash.top_nodes || []).map((n: any) => ({
              label: n.name,
              value: n.bytes || 0,
              sub: `${(n.protocol || '').toUpperCase()} · ${n.server_name || '—'}`,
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
                name: '代理业务流量',
                value: proxyTotal,
                valueText: formatBytes(proxyTotal),
                sub: '用户经节点产生的代理流量',
                color: 'var(--m-rose)',
              },
              ...(chainTotal > 0
                ? [
                    {
                      name: '中转转发流量',
                      value: chainTotal,
                      valueText: formatBytes(chainTotal),
                      sub: '链式入口转发开销',
                      color: 'var(--m-violet)',
                    },
                  ]
                : []),
              {
                name: '系统其他开销',
                value: otherTotal,
                valueText: formatBytes(otherTotal),
                sub: '测速 / 探针 / 更新等非代理流量',
                color: 'var(--m-teal)',
              },
            ]

            const serverSegments = (dash.server_dest || []).map((s: any, i: number) => {
              const p = Number(s.proxy_bytes) || 0
              const c = Number(s.chain_bytes) || 0
              const o = Number(s.other_bytes) || 0
              const parts = [`代理 ${formatBytes(p)}`]
              if (c > 0) parts.push(`转发 ${formatBytes(c)}`)
              if (o > 0) parts.push(`其他 ${formatBytes(o)}`)
              return {
                name: s.name,
                value: Number(s.bytes) || 0,
                valueText: formatBytes(s.bytes || 0),
                sub: parts.join(' · '),
                color: PALETTE[i % PALETTE.length],
              }
            })

            return (
              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                <div className="lg:col-span-4 m-card p-5">
                  <div className="flex items-center justify-between gap-2 mb-3">
                    <div className="text-sm font-semibold">用户流量排行</div>
                    <span className="text-[10px] font-mono m-muted">
                      代理口径 · {formatBytes(userBase)}
                    </span>
                  </div>
                  <HorizontalRankBars
                    items={topUserItems}
                    color="var(--m-rose)"
                    totalBase={userBase}
                    nicTotal={nicTotal}
                    baseLabel="周期代理流量"
                  />
                </div>

                <div className="lg:col-span-4 m-card p-5">
                  <div className="flex items-center justify-between gap-2 mb-3">
                    <div className="text-sm font-semibold">节点流量排行</div>
                    <span className="text-[10px] font-mono m-muted">
                      代理口径 · {formatBytes(nodeBase)}
                    </span>
                  </div>
                  <HorizontalRankBars
                    items={topNodeItems}
                    color="var(--m-teal)"
                    totalBase={nodeBase}
                    nicTotal={nicTotal}
                    baseLabel="周期代理流量"
                  />
                </div>

                <div className="lg:col-span-4 m-card p-5 flex flex-col justify-between" data-card="traffic-share-donut">
                  <div>
                    <div className="flex items-center justify-between gap-2 mb-3">
                      <div className="text-sm font-semibold">
                        {donutMode === 'composition' ? '网卡流量构成' : '服务器网卡占比'}
                      </div>
                      <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setDonutMode('composition')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            donutMode === 'composition' ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按构成
                        </button>
                        <button
                          type="button"
                          onClick={() => setDonutMode('servers')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            donutMode === 'servers' ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按服务器
                        </button>
                      </div>
                    </div>
                    <SimpleDonut
                      segments={donutMode === 'composition' ? compSegments : serverSegments}
                      centerLabel={formatBytes(nicTotal)}
                      centerSub="网卡总计"
                      valueFormatter={(v) => formatBytes(v)}
                    />
                  </div>
                  <div className="text-[10px] m-muted mt-3 pt-2 border-t m-border leading-relaxed">
                    {donutMode === 'composition'
                      ? otherTotal > proxyTotal && nicTotal > 0
                        ? `当前 ${formatSharePct(otherTotal, nicTotal)} 为非代理系统流量（如测速/更新/探针），实际代理仅占 ${formatSharePct(proxyTotal, nicTotal)}。`
                        : '按操作系统网卡双向总流量拆分代理、转发与系统开销。'
                      : '口径为各服务器网卡双向总流量（含代理、转发及系统开销），细分见各行副标。'}
                  </div>
                </div>
              </div>
            )
          })()}

          {/* Row 4: Needs Attention & Server Quota Progress with Cycle Tick */}
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-5 m-card p-5">
              <div className="text-sm font-semibold mb-3">需要关注</div>
              {(dash.alerts || []).length === 0 ? (
                <div className="flex flex-col items-center justify-center py-6 text-center">
                  <SleepingCatIllustration />
                  <div className="text-xs font-medium mt-2">一切平稳，小猫安心打盹中</div>
                  <div className="text-[11px] m-muted mt-0.5">当前无离线服务器、无超额或临期告警</div>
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
                        <span className="font-medium">{al.title}</span>
                      </div>
                      <span className="font-mono m-muted">{al.detail}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>

            <div className="lg:col-span-7 m-card p-5">
              <div className="flex items-center justify-between mb-3">
                <div className="text-sm font-semibold">服务器配额消耗与周期进度</div>
                <span className="text-[11px] m-muted">竖线标记为当前计费周期已过比例</span>
              </div>
              <div className="space-y-3">
                {(dash.server_statuses || []).length === 0 ? (
                  <div className="text-xs m-muted py-6 text-center">尚未接入服务器</div>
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
                          {s.pace_status === 'exhaust_early' && (
                            <span className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-red-500/15 text-red-500">
                              预计提前耗尽
                            </span>
                          )}
                          {s.pace_status === 'fast' && (
                            <span className="px-1.5 py-0.5 rounded text-[10px] font-medium m-amber-pill">
                              消耗偏快
                            </span>
                          )}
                        </div>
                        <div className="font-mono text-[11px] m-muted">
                          {formatBytes(s.used_bytes)} /{' '}
                          {s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : '不限'} · ↓
                          {formatSpeed(s.down_bps)}
                        </div>
                      </div>
                      <SkinMeterBar
                        pct={Math.min(100, s.quota_pct || 0)}
                        color={
                          s.pace_status === 'exhaust_early'
                            ? 'var(--m-danger)'
                            : s.pace_status === 'fast'
                              ? 'var(--m-amber)'
                              : 'var(--m-teal)'
                        }
                        label={`${s.name} · 月度配额`}
                        valueText={`${formatBytes(s.used_bytes)} / ${s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : '不限'}`}
                        detailText={
                          s.monthly_quota_bytes > 0
                            ? `实时下行 ${formatSpeed(s.down_bps)} · 已耗 ${(s.quota_pct || 0).toFixed(1)}%`
                            : `实时下行 ${formatSpeed(s.down_bps)} · 未设月限额`
                        }
                        markerPct={s.monthly_quota_bytes > 0 ? Math.min(99, Math.max(1, s.elapsed_pct || 0)) : undefined}
                        markerTitle={s.monthly_quota_bytes > 0 ? `周期已过 ${s.elapsed_pct}%` : undefined}
                      />
                    </div>
                  ))
                )}
              </div>
            </div>
          </div>
        </div>
      )}

      {/* ==================== TAB 2: USERS ANALYTICS ==================== */}
      {subTab === 'users' && usersData && (
        <div className="space-y-4">
          <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
            <KpiCard
              icon={<Users className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label="用户总数"
              value={`${usersData.kpi.total_users}`}
              sub={`今日活跃 ${usersData.kpi.today_active} 人`}
            />
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label="人均已用流量"
              value={formatBytes(usersData.kpi.avg_bytes)}
              sub="按当前计费周期汇总"
            />
            <KpiCard
              icon={<ShieldAlert className="w-4 h-4" style={{ color: 'var(--m-danger)' }} />}
              label="流量预警"
              value={`${usersData.kpi.over_limit} 超额`}
              sub={`接近上限 (≥80%) ${usersData.kpi.near_limit} 人`}
            />
            <KpiCard
              icon={<AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label="到期预警"
              value={`${usersData.kpi.expiring_7d} 临期`}
              sub={`已过期 ${usersData.kpi.expired_count} 人`}
            />
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-4 m-card p-5">
              <div className="text-sm font-semibold mb-3">用户配额消耗分段</div>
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
                        <span>{bk}</span>
                        <span className="font-mono m-muted">
                          {cnt} 人 ({formatSharePct(cnt, usersData.kpi.total_users || 0)})
                        </span>
                      </div>
                      <SkinMeterBar
                        pct={(cnt / max) * 100}
                        color={colorMap[bk] || 'var(--m-teal)'}
                        label={`配额分段 ${bk}`}
                        valueText={`${cnt} / ${usersData.kpi.total_users || 0} 人`}
                        detailText={`占比 ${formatSharePct(cnt, usersData.kpi.total_users || 0)}`}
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
                      <div className="text-sm font-semibold">套餐人数与流量分布</div>
                      <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setPlanDonutMode('bytes')}
                          disabled={!hasBytes}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer disabled:opacity-40 ${
                            showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按流量
                        </button>
                        <button
                          type="button"
                          onClick={() => setPlanDonutMode('users')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            !showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按人数
                        </button>
                      </div>
                    </div>
                    <SimpleDonut
                      segments={dist.map((p: any, i: number) => ({
                        name: p.name || '未分组',
                        value: showBytes ? Number(p.bytes) || 0 : Number(p.users) || 0,
                        valueText: showBytes ? formatBytes(p.bytes || 0) : `${p.users || 0} 人`,
                        sub: showBytes ? `${p.users || 0} 人` : `已用 ${formatBytes(p.bytes || 0)}`,
                        color: PALETTE[i % PALETTE.length],
                      }))}
                      centerLabel={showBytes ? formatBytes(totalPlanBytes) : `${usersData.kpi.total_users} 人`}
                      centerSub={showBytes ? '套餐总流量' : '用户总数'}
                      valueFormatter={(v) => (showBytes ? formatBytes(v) : `${v} 人`)}
                    />
                  </>
                )
              })()}
            </div>

            <div className="lg:col-span-4 m-card p-5">
              <div className="text-sm font-semibold mb-1">近 30 天日活用户 (DAU)</div>
              <MiniBarChart
                values={(usersData.dau_30d || []).map((d: any) => ({ label: d.date, val: d.count }))}
                color="var(--m-blue)"
                unit="人"
              />
            </div>
          </div>

          <div className="m-card p-5">
            <div className="flex items-center justify-between mb-3">
              <div className="text-sm font-semibold">用户实时流量明细</div>
              <label className="inline-flex items-center gap-1.5 text-xs m-muted cursor-pointer">
                <input
                  type="checkbox"
                  checked={onlyOnline}
                  onChange={(e) => setOnlyOnline(e.target.checked)}
                  className="rounded"
                />
                仅看当前在线
              </label>
            </div>
            <div className="overflow-x-auto">
              <table className="w-full text-xs text-left">
                <thead>
                  <tr className="m-muted border-b m-border">
                    <th className="py-2 pr-3">用户</th>
                    <th className="py-2 pr-3">套餐</th>
                    <th className="py-2 pr-3">已用 / 配额</th>
                    <th className="py-2 pr-3">周期上/下行</th>
                    <th className="py-2 pr-3">实时速率</th>
                    <th className="py-2 pr-3">连接 / IP</th>
                    <th className="py-2">到期时间</th>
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
                              {formatBytes(u.used_bytes)} / {u.limit_bytes > 0 ? formatBytes(u.limit_bytes) : '不限'}
                            </div>
                            {u.limit_bytes > 0 && (
                              <div className="mt-1">
                                <SkinMeterBar
                                  pct={pct}
                                  color={pct >= 100 ? 'var(--m-danger)' : pct >= 80 ? 'var(--m-amber)' : 'var(--m-rose)'}
                                  label={`${u.username} · 配额消耗`}
                                  valueText={`${formatBytes(u.used_bytes)} / ${formatBytes(u.limit_bytes)}`}
                                  detailText={`当前周期已使用 ${pct.toFixed(1)}%`}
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
                              <span className="m-muted">离线</span>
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
              label="入站节点总数"
              value={`${nodesData.kpi.total_nodes}`}
              sub={`分布于 ${nodesData.kpi.server_count} 台服务器`}
            />
            <KpiCard
              icon={<Activity className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
              label="活跃节点"
              value={`${nodesData.kpi.active_nodes}`}
              sub="所选周期内有流量记录"
            />
            <KpiCard
              icon={<Cpu className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label="最繁忙节点"
              value={nodesData.kpi.busiest_name || '暂无'}
              sub={formatBytes(nodesData.kpi.busiest_bytes)}
            />
            <KpiCard
              icon={<Server className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label="协议种类"
              value={`${(nodesData.protocol_dist || []).length} 种`}
              sub={`代理总计 ${formatBytes(nodesData.kpi.period_total_bytes || 0)}`}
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
                      <div className="text-sm font-semibold">协议分布占比</div>
                      <div className="inline-flex items-center gap-0.5 p-0.5 rounded-full m-subtle text-[10px]">
                        <button
                          type="button"
                          onClick={() => setProtoDonutMode('bytes')}
                          disabled={!hasProtoBytes}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer disabled:opacity-40 ${
                            showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按流量
                        </button>
                        <button
                          type="button"
                          onClick={() => setProtoDonutMode('count')}
                          className={`px-2 py-0.5 rounded-full transition cursor-pointer ${
                            !showBytes ? 'm-cocoa font-medium shadow-xs' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          按节点数
                        </button>
                      </div>
                    </div>
                    <SimpleDonut
                      segments={pdist.map((p: any, i: number) => ({
                        name: p.protocol,
                        value: showBytes ? Number(p.bytes) || 0 : Number(p.count) || 0,
                        valueText: showBytes ? formatBytes(p.bytes || 0) : `${p.count || 0} 个`,
                        sub: showBytes ? `${p.count || 0} 个入站` : formatBytes(p.bytes || 0),
                        color: PALETTE[i % PALETTE.length],
                      }))}
                      centerLabel={showBytes ? formatBytes(totalProtoBytes) : `${nodesData.kpi.total_nodes} 个`}
                      centerSub={showBytes ? '代理总流量' : '入站总数'}
                      valueFormatter={(v) => (showBytes ? formatBytes(v) : `${v} 个`)}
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
                      <div className="text-sm font-semibold">节点流量热力分布</div>
                      <span className="text-[10px] font-mono m-muted">代理总计 {formatBytes(totalNodeBytes)}</span>
                    </div>
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
                      {nodeRows.length === 0 ? (
                        <div className="col-span-full text-xs m-muted py-8 text-center">暂无代理入站</div>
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
                                <span className="text-xs font-semibold truncate">{n.name}</span>
                                <span className="text-[10px] font-mono px-1.5 py-0.5 rounded m-card shrink-0">
                                  {n.protocol}
                                </span>
                              </div>
                              <div className="mt-2 flex items-end justify-between gap-1">
                                <span className="text-[11px] m-muted truncate">{n.server_name}</span>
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
                  <th className="py-2 pr-3">节点名称</th>
                  <th className="py-2 pr-3">所属服务器</th>
                  <th className="py-2 pr-3">协议</th>
                  <th className="py-2 pr-3">双栈入口 / 出口</th>
                  <th className="py-2 pr-3">上传</th>
                  <th className="py-2 pr-3">下载</th>
                  <th className="py-2">总计</th>
                </tr>
              </thead>
              <tbody className="divide-y m-border">
                {(nodesData.nodes || []).map((n: any) => (
                  <tr key={n.id}>
                    <td className="py-2.5 pr-3 font-medium">{n.name}</td>
                    <td className="py-2.5 pr-3">
                      <span className="inline-flex items-center gap-1.5">
                        <RegionFlag code={n.region_code} />
                        {n.server_name}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 font-mono">{n.protocol}</td>
                    <td className="py-2.5 pr-3 text-[11px] m-muted">
                      入:{formatEntryExitLabel(n.entry_ip_mode)} / 出:{formatEntryExitLabel(n.exit_ip_mode)}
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
              label="在线服务器"
              value={`${serversData.kpi.online_servers} / ${serversData.kpi.total_servers}`}
              sub={`${serversData.kpi.active_conns} 活跃连接`}
            />
            <KpiCard
              icon={<ArrowDown className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />}
              label="合计实时带宽"
              value={formatSpeed((serversData.kpi.total_up_bps || 0) + (serversData.kpi.total_down_bps || 0))}
              sub={`↑${formatSpeed(serversData.kpi.total_up_bps)} ↓${formatSpeed(serversData.kpi.total_down_bps)}`}
            />
            <KpiCard
              icon={<HardDrive className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
              label="本周期总耗流量"
              value={formatBytes(serversData.kpi.period_used)}
              sub={`按各机重置日 · 吃紧 ${serversData.kpi.tight_servers} 台`}
            />
            <KpiCard
              icon={<AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />}
              label="30 天内待续费"
              value={`¥${Number(serversData.kpi.this_month_cny || 0).toFixed(2)}`}
              sub="按汇率自动折算人民币"
            />
            <KpiCard
              icon={<ArrowUp className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />}
              label="下月预估续费"
              value={`¥${Number(serversData.kpi.next_month_cny || 0).toFixed(2)}`}
              sub="未来 31-60 天到期"
            />
          </div>

          {/* 45-Degree Quota Burn-Slope Scatter & 60-Day Renewal Timeline */}
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <div className="lg:col-span-6 m-card p-5">
              <div className="flex items-center justify-between mb-2">
                <div>
                  <div className="text-sm font-semibold">45° 配额消耗斜率散点图</div>
                  <div className="text-[11px] m-muted">对角线上方代表流量消耗快于时间流逝</div>
                </div>
              </div>
              <QuotaSlopeScatter points={serversData.slope_points || []} />
            </div>

            <div className="lg:col-span-6 m-card p-5">
              <div className="text-sm font-semibold mb-2">未来 60 天服务器续费日历</div>
              {(serversData.renewals_60d || []).length === 0 ? (
                <div className="flex flex-col items-center justify-center py-8 text-center">
                  <SleepingCatIllustration />
                  <div className="text-xs m-muted mt-2">未来 60 天内暂无待续费服务器</div>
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
                          {r.expire_date} · 剩 {r.days_left} 天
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
                    {s.online_users} 人 · {s.conns} 连
                  </span>
                </div>
                <div className="flex items-center justify-between text-[11px] font-mono">
                  <span style={{ color: 'var(--m-rose)' }}>↑ {formatSpeed(s.up_bps)}</span>
                  <span style={{ color: 'var(--m-teal)' }}>↓ {formatSpeed(s.down_bps)}</span>
                </div>
                <LiveSpeedAreaChart points={s.speed_history || []} compact />
                <div className="flex items-center justify-between text-[11px] m-muted pt-1 border-t m-border">
                  <span>
                    已用 {formatBytes(s.used_bytes)} /{' '}
                    {s.monthly_quota_bytes > 0 ? formatBytes(s.monthly_quota_bytes) : '不限'}
                  </span>
                  <span>每月 {s.reset_day} 日重置</span>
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
}> = ({ items, color, totalBase, nicTotal, baseLabel = '总量' }) => {
  if (!items.length) return <div className="text-xs m-muted py-6 text-center">暂无记录</div>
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
            ? ` · 占网卡总计 ${formatSharePct(val, nicTotal)}`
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
              detailText={`占${baseLabel} ${shareText}${nicShare} · ${item.sub}`}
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
            name: `其他 (${clean.length - 5}项)`,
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
          <div className="text-xs m-muted py-4 text-center">暂无数据</div>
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
            <>峰值 {peak} {unit} · 活跃 {activeDays} 天</>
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
            {active.name}：时间已过 {active.elapsed_pct}% · 配额已用 {active.used_pct}%
          </span>
        ) : (
          <span>悬停散点查看各服务器时间与配额对比</span>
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
          周期时间已过比例 (0% - 100%)
        </text>
        <text
          x={8}
          y={pad + ph / 2}
          fontSize="9"
          fill="var(--m-muted)"
          transform={`rotate(-90 8 ${pad + ph / 2})`}
          textAnchor="middle"
        >
          配额消耗比例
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
