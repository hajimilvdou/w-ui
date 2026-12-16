import React, { useCallback, useState } from 'react'
import { Calendar, Layers, RefreshCw } from 'lucide-react'
import { formatBytes } from '@shared/format'
import { DashboardSkeleton } from '@shared/PageSkeleton'
import { useKeyedSwr } from '@shared/useKeyedSwr'
import { StackedBarChart } from '../components/TrafficCharts'
import { ToastFn } from '../types'
import { ImpactDialog } from './ServiceHealth'

interface Forecast {
  node_id: number
  name: string
  used_bytes: number
  quota_bytes: number
  remaining_bytes: number
  avg7_daily: number
  days_to_reset: number
  early_days: number
  projected_add_bytes: number
  exhausted: boolean
}

function isoDateOffset(days: number): string {
  const d = new Date(Date.now() + days * 86400000)
  return d.toISOString().slice(0, 10)
}

function detailURL(f: string, t: string): string {
  return `./api/analytics/detail?from=${encodeURIComponent(f)}&to=${encodeURIComponent(t)}`
}

function formatSharePct(part: number, total: number): string {
  if (!total || total <= 0 || !part || part <= 0) return '0%'
  const pct = (part / total) * 100
  if (pct < 0.1) return '<0.1%'
  if (pct >= 99.95) return '100%'
  return `${pct.toFixed(1)}%`
}

export const TrafficDetailPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const [from, setFrom] = useState(() => isoDateOffset(-29))
  const [to, setTo] = useState(() => isoDateOffset(0))
  const [impact, setImpact] = useState<Forecast>()
  const url = from && to && from <= to ? detailURL(from, to) : ''
  const onError = useCallback((err: unknown) => {
    notify(err instanceof Error ? err.message : '加载流量明细失败', 'err')
  }, [notify])
  const { data, loading, failed, load } = useKeyedSwr<any>(url, onError)

  const kpi = data?.kpi || {}
  const daily = data?.daily_stacked || []
  const forecasts: Forecast[] = data?.forecasts ?? []
  const servers = data?.servers || []

  const reconciledTotal = Number(kpi.nic_total_bytes) || 0
  const proxyPctText = formatSharePct(Number(kpi.proxy_total_bytes) || 0, reconciledTotal)
  const chainPctText = formatSharePct(Number(kpi.chain_total_bytes) || 0, reconciledTotal)
  const otherPctText = formatSharePct(Number(kpi.other_total_bytes) || 0, reconciledTotal)

  return (
    <div className="space-y-4">
      {/* Date Range Controls */}
      <div className="m-card p-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <Layers className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
          <div>
            <div className="text-sm font-semibold">三层流量对账明细</div>
            <div className="text-[11px] m-muted">按天对账，取网卡双向记录和业务合计中较大的值。差额无法直接归因。</div>
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <div className="inline-flex items-center gap-1.5 m-subtle px-3 py-1.5 rounded-xl border m-border">
            <Calendar className="w-3.5 h-3.5 m-muted" />
            <input
              type="date"
              value={from}
              onChange={(e) => setFrom(e.target.value)}
              className="bg-transparent outline-none text-xs"
            />
            <span className="m-muted">至</span>
            <input
              type="date"
              value={to}
              onChange={(e) => setTo(e.target.value)}
              className="bg-transparent outline-none text-xs"
            />
          </div>
          <button
            onClick={() => {
              setFrom(isoDateOffset(-6))
              setTo(isoDateOffset(0))
            }}
            className="px-3 py-1.5 rounded-xl m-subtle hover:opacity-80"
          >
            近 7 天
          </button>
          <button
            onClick={() => {
              setFrom(isoDateOffset(-29))
              setTo(isoDateOffset(0))
            }}
            className="px-3 py-1.5 rounded-xl m-subtle hover:opacity-80"
          >
            近 30 天
          </button>
          <button
            onClick={() => void load()}
            disabled={!url}
            className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-cocoa disabled:opacity-50"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            刷新
          </button>
        </div>
      </div>

      {!data ? (
        !url
          ? <div className="m-card m-muted p-4 text-xs" role="status">请选择有效的起止日期。</div>
          : failed
            ? <div className="m-card m-muted p-4 text-xs" role="status">加载流量明细失败，请点击刷新重试。</div>
            : <DashboardSkeleton />
      ) : (
      <>
      {/* 4 Layer KPI Cards */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <div className="m-card p-4">
          <div className="text-[11px] m-muted">对账总流量</div>
          <div className="text-lg font-bold mt-1">{formatBytes(kpi.nic_total_bytes)}</div>
          <div className="text-[11px] m-muted mt-1">网卡记录 {formatBytes(kpi.recorded_bytes)} · 调整 +{formatBytes(kpi.adjustment_bytes)}</div>
        </div>
        <div className="m-card p-4">
          <div className="text-[11px] m-muted">代理业务流量</div>
          <div className="text-lg font-bold mt-1" style={{ color: 'var(--m-rose)' }}>
            {formatBytes(kpi.proxy_total_bytes)}
          </div>
          <div className="text-[11px] m-muted mt-1">占对账总量 {proxyPctText}</div>
        </div>
        <div className="m-card p-4">
          <div className="text-[11px] m-muted">中转转发流量</div>
          <div className="text-lg font-bold mt-1" style={{ color: 'var(--m-violet)' }}>
            {formatBytes(kpi.chain_total_bytes)}
          </div>
          <div className="text-[11px] m-muted mt-1">占对账总量 {chainPctText}</div>
        </div>
        <div className="m-card p-4">
          <div className="text-[11px] m-muted">未归类流量</div>
          <div className="text-lg font-bold mt-1" style={{ color: 'var(--m-teal)' }}>
            {formatBytes(kpi.other_total_bytes)}
          </div>
          <div className="text-[11px] m-muted mt-1">网卡超出业务合计的部分 ({otherPctText})</div>
        </div>
      </div>

      {/* Stacked Daily Bar + Composition Bar */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
        <div className="lg:col-span-8 m-card p-5">
          <div className="flex items-center justify-between mb-3">
            <div className="text-sm font-semibold">每日三层堆叠柱状图</div>
            <div className="flex items-center gap-3 text-[11px]">
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-rose)' }} />
                代理
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-violet)' }} />
                转发
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-teal)' }} />
                未归类
              </span>
            </div>
          </div>
          <StackedBarChart data={daily} />
        </div>

        {/* 7-Day Burn-Rate Exhaustion Forecast with Hatched Bar */}
        <div className="lg:col-span-4 m-card p-5 space-y-3">
          <div>
            <div className="text-sm font-semibold">服务器配额与停服影响</div>
            <div className="text-xs m-muted">按近 7 天用量估算，斜纹表示可能提前用完。实际限速或停服以服务商规则为准。</div>
          </div>
          {forecasts.length === 0 ? (
            <div className="text-xs m-muted py-10 text-center">当前没有设置月配额上限的服务器</div>
          ) : (
            <div className="space-y-3 max-h-56 overflow-y-auto pr-1">
              {forecasts.map(f => {
                const usedPct = Math.min(100, (f.used_bytes / f.quota_bytes) * 100)
                const projected = f.projected_add_bytes
                const projAdd = Math.min(100 - usedPct, (projected / f.quota_bytes) * 100)
                const exhausted = f.exhausted
                const willExhaust = f.early_days > 0
                const resetLabel = `距重置 ${f.days_to_reset} 天`
                return (
                  <div key={f.node_id} className="space-y-1">
                    <div className="flex flex-wrap items-center justify-between gap-1 text-xs">
                      <span className="font-medium break-all">{f.name}</span>
                      <span className={`font-mono text-[11px] ${exhausted || willExhaust ? 'text-red-500 font-semibold' : 'm-muted'}`}>
                        {exhausted
                          ? `已耗尽 · ${resetLabel}`
                          : willExhaust
                            ? `预计提前约 ${f.early_days} 天耗尽`
                            : `日均 ${formatBytes(f.avg7_daily)} · ${resetLabel}`}
                      </span>
                    </div>
                    <div className="h-3 rounded-full m-subtle overflow-hidden flex">
                      <div
                        className="h-full"
                        style={{ width: `${usedPct}%`, background: exhausted ? 'var(--m-danger)' : 'var(--m-teal)' }}
                        title={`已用 ${formatBytes(f.used_bytes)}`}
                      />
                      <div
                        className={`h-full ${willExhaust ? 'hatched-danger' : ''}`}
                        style={{
                          width: `${projAdd}%`,
                          backgroundColor: willExhaust ? undefined : 'rgba(217,130,43,0.35)',
                        }}
                        title={`按近 7 日速率预计新增 ${formatBytes(projected)}`}
                      />
                    </div>
                    <div className="flex flex-wrap justify-between items-center gap-2 text-xs">
                      <span className="m-muted">
                        {exhausted ? `已用 ${formatBytes(f.used_bytes)} / ${formatBytes(f.quota_bytes)}` : `剩余 ${formatBytes(f.remaining_bytes)}`}
                        {willExhaust && ` · 预计缺 ${formatBytes(projected - f.remaining_bytes)}`}
                      </span>
                      <button className={`px-3 py-1.5 rounded-full font-medium ${exhausted || willExhaust ? 'm-rose-pill' : 'm-subtle'}`}
                        onClick={() => setImpact(f)} aria-label={`查看${f.name}停服影响`}>查看影响</button>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>

      {/* Per-Server 3-Layer Reconciliation Table */}
      <div className="m-card p-5 overflow-x-auto">
        <div className="text-sm font-semibold mb-3">各服务器三层流量对账表</div>
        <table className="w-full text-xs text-left">
          <thead>
            <tr className="m-muted border-b m-border">
              <th className="py-2 pr-3">服务器</th>
              <th className="py-2 pr-3">对账总流量</th>
              <th className="py-2 pr-3">代理用户流量</th>
              <th className="py-2 pr-3">中转链式流量</th>
              <th className="py-2 pr-3">未归类</th>
              <th className="py-2">月配额</th>
            </tr>
          </thead>
          <tbody className="divide-y m-border">
            {servers.map((s: any) => (
              <tr key={s.node_id}>
                <td className="py-2.5 pr-3 font-medium">{s.name}</td>
                <td className="py-2.5 pr-3 font-mono font-semibold">
                  {formatBytes(s.nic_bytes)}
                  {s.adjustment_bytes > 0 && (
                    <div className="text-[11px] font-normal m-muted">
                      网卡记录 {formatBytes(s.recorded_bytes)} · 调整 +{formatBytes(s.adjustment_bytes)}
                    </div>
                  )}
                  {reconciledTotal > 0 && (
                    <span className="ml-1.5 text-[10px] font-normal m-muted">
                      ({formatSharePct(s.nic_bytes, reconciledTotal)})
                    </span>
                  )}
                </td>
                <td className="py-2.5 pr-3 font-mono" style={{ color: 'var(--m-rose)' }}>
                  {formatBytes(s.proxy_bytes)}
                  {s.nic_bytes > 0 && (
                    <span className="ml-1 text-[10px] m-muted">({formatSharePct(s.proxy_bytes, s.nic_bytes)})</span>
                  )}
                </td>
                <td className="py-2.5 pr-3 font-mono" style={{ color: 'var(--m-violet)' }}>
                  {formatBytes(s.chain_bytes)}
                </td>
                <td className="py-2.5 pr-3 font-mono" style={{ color: 'var(--m-teal)' }}>
                  {formatBytes(s.other_bytes)}
                  {s.nic_bytes > 0 && (
                    <span className="ml-1 text-[10px] m-muted">({formatSharePct(s.other_bytes, s.nic_bytes)})</span>
                  )}
                </td>
                <td className="py-2.5 font-mono m-muted">
                  {s.node_id === 0 ? '—' : s.quota_bytes > 0 ? formatBytes(s.quota_bytes) : '不限'}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {impact && <ImpactDialog id={impact.node_id} name={impact.name} onClose={() => setImpact(undefined)} />}
      </>
      )}
    </div>
  )
}

