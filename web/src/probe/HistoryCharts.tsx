import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Activity, HardDrive, Network, RefreshCw, Wifi } from 'lucide-react'
import { formatSpeed } from '@shared/format'
import { ProbeMessages } from './i18n'
import { HistoryRange, ProbeHistoryResponse } from './types'

interface SeriesDef {
  id: string
  label: string
  color: string
  values: (number | null)[]
  extra?: (string | null)[]
  fill?: boolean
}

interface InteractiveLineChartProps {
  title: string
  icon: React.ReactNode
  timestamps: number[]
  series: SeriesDef[]
  yMaxFixed?: number
  formatY: (v: number) => string
  formatTooltipVal: (v: number | null, extra?: string | null) => string
  range: HistoryRange
  emptyText: string
  headerExtra?: React.ReactNode
  tall?: boolean
  testId?: string
}

const RANGES: HistoryRange[] = ['1h', '6h', '12h', '24h', '7d']

const CARRIER_PALETTE = [
  'var(--p-info)',
  'var(--p-ok)',
  'var(--p-warn)',
  'var(--p-violet)',
  'var(--p-hot)',
  'var(--p-accent)',
  '#14b8a6',
  '#ec4899',
]

function formatTimeAxis(ts: number, spanSec: number): string {
  const d = new Date(ts * 1000)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  if (spanSec > 48 * 3600) {
    const m = String(d.getMonth() + 1).padStart(2, '0')
    const day = String(d.getDate()).padStart(2, '0')
    return `${m}-${day}`
  }
  if (spanSec > 14 * 3600) {
    const m = String(d.getMonth() + 1).padStart(2, '0')
    const day = String(d.getDate()).padStart(2, '0')
    return `${m}-${day} ${hh}:${mm}`
  }
  return `${hh}:${mm}`
}

function formatFullTime(ts: number): string {
  const d = new Date(ts * 1000)
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  return `${m}-${day} ${hh}:${mm}:${ss}`
}

const InteractiveLineChart: React.FC<InteractiveLineChartProps> = ({
  title,
  icon,
  timestamps,
  series,
  yMaxFixed,
  formatY,
  formatTooltipVal,
  emptyText,
  headerExtra,
  tall = false,
  testId,
}) => {
  const [hidden, setHidden] = useState<Record<string, boolean>>({})
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const svgRef = useRef<SVGSVGElement | null>(null)

  const toggleSeries = (id: string) => {
    setHidden((prev) => ({ ...prev, [id]: !prev[id] }))
  }

  const visibleSeries = useMemo(() => series.filter((s) => !hidden[s.id]), [series, hidden])

  const W = 640
  const H = tall ? 230 : 185
  const padL = 56
  const padR = 14
  const padT = 14
  const padB = 26
  const plotW = W - padL - padR
  const plotH = H - padT - padB

  const yMax = useMemo(() => {
    if (yMaxFixed !== undefined) return yMaxFixed
    let mx = 0
    for (const s of visibleSeries) {
      for (const v of s.values) {
        if (v !== null && v > mx) mx = v
      }
    }
    if (mx <= 0) return 10
    return mx * 1.15
  }, [visibleSeries, yMaxFixed])

  const n = timestamps.length
  const spanSec = n > 1 ? Math.max(0, timestamps[n - 1] - timestamps[0]) : 0
  const xFor = (i: number) => (n <= 1 ? padL + plotW / 2 : padL + (i / (n - 1)) * plotW)
  const yFor = (v: number) => {
    const clamped = Math.max(0, Math.min(yMax, v))
    return padT + plotH - (clamped / yMax) * plotH
  }

  const buildPaths = (s: SeriesDef) => {
    const segments: string[] = []
    const areas: string[] = []
    let curPts: [number, number][] = []
    const flush = () => {
      if (curPts.length === 0) return
      const line = curPts.map((p, idx) => `${idx === 0 ? 'M' : 'L'}${p[0].toFixed(1)},${p[1].toFixed(1)}`).join(' ')
      segments.push(line)
      if (s.fill && curPts.length >= 2) {
        const firstX = curPts[0][0].toFixed(1)
        const lastX = curPts[curPts.length - 1][0].toFixed(1)
        const baseY = (padT + plotH).toFixed(1)
        areas.push(`${line} L${lastX},${baseY} L${firstX},${baseY} Z`)
      }
      curPts = []
    }
    for (let i = 0; i < n; i++) {
      const v = s.values[i]
      if (v === null || v < 0) {
        flush()
      } else {
        curPts.push([xFor(i), yFor(v)])
      }
    }
    flush()
    return { segments, areas }
  }

  const handlePointerMove = (e: React.PointerEvent<SVGSVGElement>) => {
    if (n === 0 || !svgRef.current) return
    const rect = svgRef.current.getBoundingClientRect()
    if (rect.width <= 0) return
    const relX = ((e.clientX - rect.left) / rect.width) * W
    const frac = Math.max(0, Math.min(1, (relX - padL) / plotW))
    const idx = n <= 1 ? 0 : Math.round(frac * (n - 1))
    setHoverIdx(idx)
  }

  const yTicks = [0, 0.25, 0.5, 0.75, 1]
  const xTickIdxs = useMemo(() => {
    if (n <= 1) return n === 1 ? [0] : []
    const count = Math.min(5, n)
    const out: number[] = []
    for (let k = 0; k < count; k++) {
      out.push(Math.round((k / (count - 1)) * (n - 1)))
    }
    return Array.from(new Set(out))
  }, [n])

  const hoverX = hoverIdx !== null && n > 0 ? xFor(hoverIdx) : null
  const tooltipRight = hoverIdx !== null && n > 1 && hoverIdx > n * 0.6

  return (
    <div className="p-4 rounded-xl p-subtle space-y-2.5 flex flex-col justify-between h-full" data-history-chart={testId}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 font-semibold text-[13px]">
          {icon}
          <span>{title}</span>
        </div>
        <div className="flex flex-wrap items-center gap-1">
          {headerExtra}
          {series.map((s) => {
            const off = !!hidden[s.id]
            return (
              <button
                key={s.id}
                type="button"
                onClick={() => toggleSeries(s.id)}
                className="px-2 py-0.5 rounded-full text-[10.5px] font-medium inline-flex items-center gap-1 cursor-pointer border transition-opacity"
                style={{
                  borderColor: off ? 'var(--p-border)' : `color-mix(in srgb, ${s.color} 45%, transparent)`,
                  backgroundColor: off ? 'transparent' : `color-mix(in srgb, ${s.color} 14%, transparent)`,
                  color: off ? 'var(--p-muted)' : 'var(--p-text)',
                  opacity: off ? 0.55 : 1,
                }}
              >
                <span className="w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: s.color }} />
                <span>{s.label}</span>
              </button>
            )
          })}
        </div>
      </div>

      {n === 0 ? (
        <div
          className="flex items-center justify-center rounded-lg border border-dashed text-[11px] px-4 text-center"
          style={{ height: tall ? 180 : 145, borderColor: 'var(--p-border)', color: 'var(--p-muted)' }}
        >
          {emptyText}
        </div>
      ) : (
        <div className="relative select-none mt-auto">
          <svg
            ref={svgRef}
            viewBox={`0 0 ${W} ${H}`}
            className="w-full h-auto block overflow-visible"
            onPointerMove={handlePointerMove}
            onPointerLeave={() => setHoverIdx(null)}
          >
            <defs>
              {series.map((s) => (
                <linearGradient key={s.id} id={`grad-${testId}-${s.id}`} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor={s.color} stopOpacity="0.24" />
                  <stop offset="100%" stopColor={s.color} stopOpacity="0.01" />
                </linearGradient>
              ))}
            </defs>

            {/* Horizontal gridlines + Y labels */}
            {yTicks.map((t) => {
              const val = yMax * t
              const y = yFor(val)
              return (
                <g key={t}>
                  <line
                    x1={padL}
                    y1={y}
                    x2={W - padR}
                    y2={y}
                    stroke="var(--p-border)"
                    strokeWidth="1"
                    strokeDasharray={t === 0 ? undefined : '3 3'}
                    opacity="0.7"
                  />
                  <text
                    x={padL - 7}
                    y={y + 3.5}
                    textAnchor="end"
                    fontSize="10"
                    fontFamily="ui-monospace, SFMono-Regular, Menlo, monospace"
                    fill="var(--p-muted)"
                  >
                    {formatY(val)}
                  </text>
                </g>
              )
            })}

            {/* X axis labels */}
            {xTickIdxs.map((idx) => (
              <text
                key={idx}
                x={xFor(idx)}
                y={H - 6}
                textAnchor={idx === 0 ? 'start' : idx === n - 1 ? 'end' : 'middle'}
                fontSize="10"
                fontFamily="ui-monospace, SFMono-Regular, Menlo, monospace"
                fill="var(--p-muted)"
              >
                {formatTimeAxis(timestamps[idx], spanSec)}
              </text>
            ))}

            {/* Series area fills & strokes */}
            {visibleSeries.map((s) => {
              const { segments, areas } = buildPaths(s)
              return (
                <g key={s.id}>
                  {areas.map((d, i) => (
                    <path key={`a-${i}`} d={d} fill={`url(#grad-${testId}-${s.id})`} />
                  ))}
                  {segments.map((d, i) => (
                    <path
                      key={`l-${i}`}
                      d={d}
                      fill="none"
                      stroke={s.color}
                      strokeWidth="2"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    />
                  ))}
                  {n === 1 && s.values[0] !== null && s.values[0] >= 0 && (
                    <circle cx={xFor(0)} cy={yFor(s.values[0])} r="4" fill={s.color} />
                  )}
                </g>
              )
            })}

            {/* Hover crosshair & dots */}
            {hoverIdx !== null && hoverX !== null && (
              <g pointerEvents="none">
                <line
                  x1={hoverX}
                  y1={padT}
                  x2={hoverX}
                  y2={padT + plotH}
                  stroke="var(--p-muted)"
                  strokeWidth="1"
                  strokeDasharray="3 2"
                />
                {visibleSeries.map((s) => {
                  const v = s.values[hoverIdx]
                  if (v === null || v < 0) return null
                  return (
                    <circle
                      key={`dot-${s.id}`}
                      cx={hoverX}
                      cy={yFor(v)}
                      r="4"
                      fill={s.color}
                      stroke="var(--p-card)"
                      strokeWidth="2"
                    />
                  )
                })}
              </g>
            )}
          </svg>

          {/* Hover Tooltip Overlay */}
          {hoverIdx !== null && timestamps[hoverIdx] !== undefined && (
            <div
              className="pointer-events-none absolute top-2 z-20 rounded-xl border px-3 py-2 text-[11px] shadow-lg min-w-[168px]"
              style={{
                backgroundColor: 'var(--p-card)',
                borderColor: 'var(--p-border)',
                color: 'var(--p-text)',
                left: tooltipRight ? undefined : `${Math.min(62, Math.max(8, (hoverIdx / Math.max(1, n - 1)) * 75 + 10))}%`,
                right: tooltipRight ? `${Math.min(62, Math.max(8, (1 - hoverIdx / Math.max(1, n - 1)) * 75 + 10))}%` : undefined,
              }}
            >
              <div className="font-mono text-[10.5px] mb-1.5 pb-1 border-b" style={{ color: 'var(--p-muted)', borderColor: 'var(--p-border)' }}>
                {formatFullTime(timestamps[hoverIdx])}
              </div>
              <div className="space-y-1">
                {visibleSeries.map((s) => (
                  <div key={s.id} className="flex items-center justify-between gap-3 font-mono">
                    <span className="inline-flex items-center gap-1.5 font-sans truncate max-w-[120px]">
                      <span className="w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: s.color }} />
                      <span className="truncate">{s.label}</span>
                    </span>
                    <span className="font-semibold shrink-0">{formatTooltipVal(s.values[hoverIdx], s.extra?.[hoverIdx])}</span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  )
}

interface HistoryChartsProps {
  nodeId: number
  msg: ProbeMessages
  onUnauthorized?: () => void
}

export const HistoryCharts: React.FC<HistoryChartsProps> = ({ nodeId, msg, onUnauthorized }) => {
  const [range, setRange] = useState<HistoryRange>('6h')
  const [ioMode, setIoMode] = useState<'disk' | 'sockets'>('disk')
  const [data, setData] = useState<ProbeHistoryResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const abortRef = useRef<AbortController | null>(null)
  const reqSeqRef = useRef(0)
  const onUnauthorizedRef = useRef(onUnauthorized)
  onUnauthorizedRef.current = onUnauthorized

  // Clear previous node's chart immediately when switching nodes
  useEffect(() => {
    setData(null)
    setLoading(true)
  }, [nodeId])

  const loadHistory = useCallback(async () => {
    abortRef.current?.abort()
    const ctrl = new AbortController()
    abortRef.current = ctrl
    const seq = ++reqSeqRef.current
    setLoading(true)
    try {
      const res = await fetch(`/api/probe/history?node_id=${nodeId}&range=${range}`, {
        cache: 'no-store',
        signal: ctrl.signal,
      })
      if (seq !== reqSeqRef.current) return
      if (res.status === 401) {
        onUnauthorizedRef.current?.()
        return
      }
      if (res.ok) {
        const json: ProbeHistoryResponse = await res.json()
        if (seq === reqSeqRef.current) setData(json)
      }
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      // ignore transient network error
    } finally {
      if (seq === reqSeqRef.current) setLoading(false)
    }
  }, [nodeId, range])

  useEffect(() => {
    loadHistory()
    return () => abortRef.current?.abort()
  }, [loadHistory])

  const points = data?.points || []
  const ts = useMemo(() => points.map((p) => p.ts), [points])

  const sysSeries: SeriesDef[] = useMemo(
    () => [
      { id: 'cpu', label: msg.cpu, color: 'var(--p-info)', values: points.map((p) => p.cpu_pct), fill: true },
      { id: 'mem', label: msg.mem, color: 'var(--p-violet)', values: points.map((p) => p.mem_pct), fill: true },
      { id: 'swap', label: msg.swap, color: 'var(--p-hot)', values: points.map((p) => p.swap_pct) },
    ],
    [points, msg],
  )

  const netSeries: SeriesDef[] = useMemo(
    () => [
      { id: 'up', label: `↑ ${msg.up}`, color: 'var(--p-warn)', values: points.map((p) => p.net_up_bps), fill: true },
      { id: 'down', label: `↓ ${msg.down}`, color: 'var(--p-ok)', values: points.map((p) => p.net_down_bps), fill: true },
    ],
    [points, msg],
  )

  const diskSeries: SeriesDef[] = useMemo(
    () => [
      { id: 'read', label: msg.readSpeed, color: 'var(--p-info)', values: points.map((p) => p.disk_read_bps), fill: true },
      { id: 'write', label: msg.writeSpeed, color: 'var(--p-hot)', values: points.map((p) => p.disk_write_bps), fill: true },
    ],
    [points, msg],
  )

  const sockSeries: SeriesDef[] = useMemo(
    () => [
      { id: 'tcp', label: 'TCP', color: 'var(--p-accent)', values: points.map((p) => p.tcp_conns), fill: true },
      { id: 'udp', label: 'UDP', color: 'var(--p-violet)', values: points.map((p) => p.udp_conns) },
    ],
    [points],
  )

  // Merge timestamps across all historical carrier series onto a unified timeline.
  const carrierTimeline = useMemo(() => {
    const raw = data?.carriers || []
    if (raw.length === 0) return { timestamps: [] as number[], series: [] as SeriesDef[] }
    const tsSet = new Set<number>()
    raw.forEach((c) => c.ts.forEach((t) => tsSet.add(t)))
    const unified = Array.from(tsSet).sort((a, b) => a - b)
    const series: SeriesDef[] = raw.map((c, idx) => {
      const valMap = new Map<number, { ms: number; loss: number }>()
      c.ts.forEach((t, i) => valMap.set(t, { ms: c.avg_ms[i], loss: c.loss_pct[i] }))
      return {
        id: `c-${idx}`,
        label: c.name,
        color: CARRIER_PALETTE[idx % CARRIER_PALETTE.length],
        values: unified.map((t) => {
          const item = valMap.get(t)
          return item && item.ms >= 0 ? item.ms : null
        }),
        extra: unified.map((t) => {
          const item = valMap.get(t)
          if (!item) return null
          return item.loss > 0 ? `${msg.loss} ${item.loss.toFixed(0)}%` : null
        }),
      }
    })
    return { timestamps: unified, series }
  }, [data?.carriers, msg.loss])

  return (
    <section className="p-card p-5 space-y-4 text-xs" data-history-section="true">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex items-center gap-2">
          <Activity size={15} style={{ color: 'var(--p-accent)' }} />
          <span className="text-sm font-bold">{msg.historyTitle}</span>
          <span className="px-2 py-0.5 rounded-full p-subtle font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
            {points.length} pts
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <div className="p-subtle inline-flex p-1 gap-1 rounded-full border" style={{ borderColor: 'var(--p-border)' }}>
            {RANGES.map((r) => (
              <button
                key={r}
                type="button"
                data-history-range={r}
                onClick={() => setRange(r)}
                className={`px-2.5 py-0.5 font-mono font-semibold cursor-pointer p-pill ${
                  range === r ? 'p-pill-active' : ''
                }`}
              >
                {r}
              </button>
            ))}
          </div>
          <button
            type="button"
            onClick={loadHistory}
            className="p-btn px-2.5 py-1 inline-flex items-center gap-1 cursor-pointer font-medium"
            title={msg.historyRefresh}
          >
            <RefreshCw size={12} className={loading ? 'animate-spin' : ''} />
            <span>{msg.historyRefresh}</span>
          </button>
        </div>
      </div>

      {/* U7: 24h / 7d SLA Uptime + Per-Carrier P95 & Jitter Quality Strip */}
      {(data?.sla || (data?.carriers && data.carriers.length > 0)) && (
        <div
          className="p-3.5 rounded-xl p-subtle border space-y-2.5"
          style={{ borderColor: 'var(--p-border)' }}
          data-probe-sla-panel="true"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-semibold text-[12px]">{msg.slaQualityTitle}</span>
            {data?.sla && (
              <div className="flex flex-wrap items-center gap-2 font-mono text-[11px]">
                <span
                  data-probe-sla-24h={data.sla.uptime_24h_pct.toFixed(2)}
                  className="px-2.5 py-0.5 rounded-full font-semibold"
                  style={{
                    backgroundColor: `color-mix(in srgb, ${
                      data.sla.uptime_24h_pct >= 99 ? 'var(--p-ok)' : data.sla.uptime_24h_pct >= 95 ? 'var(--p-warn)' : 'var(--p-danger)'
                    } 16%, transparent)`,
                    color:
                      data.sla.uptime_24h_pct >= 99 ? 'var(--p-ok)' : data.sla.uptime_24h_pct >= 95 ? 'var(--p-warn)' : 'var(--p-danger)',
                  }}
                >
                  {msg.sla24h}: {data.sla.uptime_24h_pct.toFixed(2)}%
                </span>
                <span
                  data-probe-sla-7d={data.sla.uptime_7d_pct.toFixed(2)}
                  className="px-2.5 py-0.5 rounded-full font-semibold"
                  style={{
                    backgroundColor: `color-mix(in srgb, ${
                      data.sla.uptime_7d_pct >= 99 ? 'var(--p-ok)' : data.sla.uptime_7d_pct >= 95 ? 'var(--p-warn)' : 'var(--p-danger)'
                    } 16%, transparent)`,
                    color:
                      data.sla.uptime_7d_pct >= 99 ? 'var(--p-ok)' : data.sla.uptime_7d_pct >= 95 ? 'var(--p-warn)' : 'var(--p-danger)',
                  }}
                >
                  {msg.sla7d}: {data.sla.uptime_7d_pct.toFixed(2)}%
                </span>
              </div>
            )}
          </div>
          {data?.carriers && data.carriers.length > 0 && (
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2">
              {data.carriers.map((c, idx) => {
                const color = CARRIER_PALETTE[idx % CARRIER_PALETTE.length]
                const avgVal = typeof c.avg_ms_overall === 'number' && c.avg_ms_overall >= 0 ? `${c.avg_ms_overall.toFixed(1)}ms` : '—'
                const p95Val = typeof c.p95_ms === 'number' && c.p95_ms >= 0 ? `${c.p95_ms.toFixed(1)}ms` : '—'
                const jitVal = typeof c.jitter_ms === 'number' && c.jitter_ms >= 0 ? `${c.jitter_ms.toFixed(1)}ms` : '—'
                const lossVal = typeof c.loss_pct_overall === 'number' ? `${c.loss_pct_overall.toFixed(1)}%` : '0.0%'
                return (
                  <div
                    key={`${c.name}-${idx}`}
                    data-carrier-quality-row={c.name}
                    className="px-3 py-2 rounded-lg border flex flex-wrap items-center justify-between gap-2 text-[11px]"
                    style={{ borderColor: 'var(--p-border)', backgroundColor: 'var(--p-card)' }}
                  >
                    <span className="inline-flex items-center gap-1.5 font-semibold truncate">
                      <span className="w-2 h-2 rounded-full shrink-0" style={{ backgroundColor: color }} />
                      <span className="truncate">{c.name}</span>
                    </span>
                    <div className="flex items-center gap-2 font-mono text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                      <span>
                        {msg.avg} <strong style={{ color: 'var(--p-text)' }}>{avgVal}</strong>
                      </span>
                      <span>
                        {msg.p95Label} <strong style={{ color: 'var(--p-text)' }}>{p95Val}</strong>
                      </span>
                      <span>
                        {msg.jitterLabel} <strong style={{ color: 'var(--p-text)' }}>{jitVal}</strong>
                      </span>
                      <span>
                        {msg.loss}{' '}
                        <strong style={{ color: (c.loss_pct_overall || 0) > 2 ? 'var(--p-danger)' : 'var(--p-ok)' }}>
                          {lossVal}
                        </strong>
                      </span>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}

      {loading && !data ? (
        <div className="py-10 text-center" style={{ color: 'var(--p-muted)' }}>
          {msg.historyLoading}
        </div>
      ) : (
        <div className="space-y-4">
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <InteractiveLineChart
              testId="sys"
              title={msg.chartSysTitle}
              icon={<Activity size={14} style={{ color: 'var(--p-info)' }} />}
              timestamps={ts}
              series={sysSeries}
              yMaxFixed={100}
              formatY={(v) => `${v.toFixed(0)}%`}
              formatTooltipVal={(v) => (v === null ? '—' : `${v.toFixed(1)}%`)}
              range={range}
              emptyText={msg.historyEmpty}
            />

            <InteractiveLineChart
              testId="net"
              title={msg.chartNetTitle}
              icon={<Network size={14} style={{ color: 'var(--p-ok)' }} />}
              timestamps={ts}
              series={netSeries}
              formatY={(v) => formatSpeed(v)}
              formatTooltipVal={(v) => (v === null ? '—' : formatSpeed(v))}
              range={range}
              emptyText={msg.historyEmpty}
            />
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            <InteractiveLineChart
              testId="io-sockets"
              title={ioMode === 'disk' ? msg.chartIoTitle : msg.chartConnTitle}
              icon={<HardDrive size={14} style={{ color: 'var(--p-hot)' }} />}
              timestamps={ts}
              series={ioMode === 'disk' ? diskSeries : sockSeries}
              formatY={(v) => (ioMode === 'disk' ? formatSpeed(v) : `${Math.round(v)}`)}
              formatTooltipVal={(v) => (v === null ? '—' : ioMode === 'disk' ? formatSpeed(v) : `${Math.round(v)}`)}
              range={range}
              emptyText={msg.historyEmpty}
              headerExtra={
                <div className="inline-flex rounded-full p-0.5 border mr-1" style={{ borderColor: 'var(--p-border)' }}>
                  <button
                    type="button"
                    onClick={() => setIoMode('disk')}
                    className={`px-2 py-0.5 text-[10.5px] cursor-pointer p-pill ${ioMode === 'disk' ? 'p-pill-active' : ''}`}
                  >
                    {msg.tabDiskIO}
                  </button>
                  <button
                    type="button"
                    onClick={() => setIoMode('sockets')}
                    className={`px-2 py-0.5 text-[10.5px] cursor-pointer p-pill ${ioMode === 'sockets' ? 'p-pill-active' : ''}`}
                  >
                    {msg.tabSockets}
                  </button>
                </div>
              }
            />

            <InteractiveLineChart
              testId="latency"
              title={msg.chartLatTitle}
              icon={<Wifi size={14} style={{ color: 'var(--p-ok)' }} />}
              timestamps={carrierTimeline.timestamps}
              series={carrierTimeline.series}
              formatY={(v) => `${v.toFixed(0)}ms`}
              formatTooltipVal={(v, ex) => {
                if (v === null) return ex || msg.timeout
                return ex ? `${v.toFixed(1)}ms (${ex})` : `${v.toFixed(1)}ms`
              }}
              range={range}
              emptyText={msg.historyEmpty}
            />
          </div>
        </div>
      )}
    </section>
  )
}
