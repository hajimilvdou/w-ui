import { tr } from '../../shared/language.ts'
import React, { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Pin } from 'lucide-react'
import { formatBytes, formatSpeed } from '@shared/format'

export interface DailyTrafficPoint {
  date: string
  bytes: number
  avg7_bytes: number
  rx_bytes?: number
  tx_bytes?: number
  proxy_bytes?: number
  chain_bytes?: number
  other_bytes?: number
  peak_speed_bps?: number
}

export interface LiveSpeedPoint {
  ts?: number
  up_bps?: number
  down_bps?: number
}

export interface StackedDailyPoint {
  date: string
  proxy_bytes: number
  chain_bytes: number
  other_bytes: number
}

const WEEKDAYS = [tr('周日', 'Sun'), tr('周一', 'Mon'), tr('周二', 'Tue'), tr('周三', 'Wed'), tr('周四', 'Thu'), tr('周五', 'Fri'), tr('周六', 'Sat')]

function formatDateWithWeekday(isoDate: string): string {
  if (!isoDate) return '—'
  const parts = isoDate.split('-').map(Number)
  if (parts.length !== 3 || parts.some((n) => !Number.isFinite(n))) return isoDate
  const dt = new Date(parts[0], parts[1] - 1, parts[2])
  const today = new Date()
  const isToday =
    dt.getFullYear() === today.getFullYear() &&
    dt.getMonth() === today.getMonth() &&
    dt.getDate() === today.getDate()
  return `${isoDate} (${isToday ? tr('今天', 'Today') : WEEKDAYS[dt.getDay()]})`
}

function formatClock(ts?: number): string {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return '—'
  const ms = ts > 1e12 ? ts : ts * 1000
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return '—'
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

function formatSpanLabel(firstTs?: number, lastTs?: number): string {
  if (!firstTs || !lastTs || lastTs <= firstTs) return tr('实时采样', 'Live samples')
  const sec = Math.max(1, Math.round((lastTs > 1e12 ? lastTs / 1000 : lastTs) - (firstTs > 1e12 ? firstTs / 1000 : firstTs)))
  if (sec < 90) return tr('近 {0} 秒', 'Last {0} seconds', sec)
  const mins = Math.round(sec / 60)
  if (mins < 60) return tr('近 {0} 分钟', 'Last {0} minutes', mins)
  return tr('近 {0} 小时', 'Last {0} hours', (sec / 3600).toFixed(1))
}

/**
 * Round an upper bound in binary units (1024^k) so Y-axis ticks formatted by
 * formatBytes / formatSpeed land on crisp human numbers (e.g. 800 MB / 400 MB,
 * 8.00 KB/s / 4.00 KB/s) instead of awkward base-10 conversions like 763 MB or 7.81 KB/s.
 */
function niceUpperBoundBinary(raw: number, minFloor: number): number {
  const val = Math.max(minFloor, raw)
  let unit = 1
  const maxUnit = 1024 ** 4
  while (val / unit >= 1024 && unit < maxUnit) {
    unit *= 1024
  }
  const scaled = val / unit // in [1, 1024)
  if (scaled > 800) {
    return (scaled <= 1000 ? 1000 : 1024) * unit
  }
  const exp = Math.pow(10, Math.floor(Math.log10(Math.max(1, scaled))))
  const norm = scaled / exp
  let nice = 1
  if (norm <= 1) nice = 1
  else if (norm <= 1.2) nice = 1.2
  else if (norm <= 1.5) nice = 1.5
  else if (norm <= 2) nice = 2
  else if (norm <= 2.5) nice = 2.5
  else if (norm <= 3) nice = 3
  else if (norm <= 4) nice = 4
  else if (norm <= 5) nice = 5
  else if (norm <= 6) nice = 6
  else if (norm <= 8) nice = 8
  else nice = 10
  return nice * exp * unit
}

/** Measure container width so SVG viewBox matches CSS pixels 1:1 (zero letterboxing & exact hover coordinates). */
function useContainerWidth(ref: React.RefObject<HTMLDivElement | null>, fallback: number): number {
  const [width, setWidth] = useState(fallback)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const update = () => {
      const next = Math.round(el.clientWidth)
      if (next >= 220) setWidth(next)
    }
    update()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => update())
    ro.observe(el)
    return () => ro.disconnect()
  }, [ref])
  return width
}

/** 共用 SVG Y 轴网格线与刻度标签（0 / 50% / 100%）。 */
const ChartYAxisGrid: React.FC<{
  width: number
  padL: number
  padR: number
  padT: number
  plotH: number
  maxVal: number
  formatTick: (v: number) => string
}> = ({ width, padL, padR, padT, plotH, maxVal, formatTick }) => (
  <>
    {[0, 0.5, 1].map((frac) => {
      const y = padT + plotH * (1 - frac)
      return (
        <g key={frac}>
          <line
            x1={padL}
            x2={width - padR}
            y1={y}
            y2={y}
            stroke="var(--m-border)"
            strokeDasharray={frac === 0 ? undefined : '3 3'}
            strokeWidth="1"
          />
          <text
            x={padL - 7}
            y={y + 3}
            textAnchor="end"
            fontSize="9.5"
            className="font-mono"
            fill="var(--m-muted)"
          >
            {frac === 0 ? '0' : formatTick(maxVal * frac)}
          </text>
        </g>
      )
    })}
  </>
)

/* ==================== 1. 近 30 天流量趋势（交互式柱状 + 7 日均线） ==================== */

export const DailyBarWithAvgChart: React.FC<{ data: DailyTrafficPoint[] }> = ({ data }) => {
  const containerRef = useRef<HTMLDivElement | null>(null)
  const measuredW = useContainerWidth(containerRef, 640)
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const [pinnedDate, setPinnedDate] = useState<string | null>(null)
  const [showBars, setShowBars] = useState(true)
  const [showAvg, setShowAvg] = useState(true)

  useEffect(() => {
    if (!pinnedDate) return
    const onDocDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setPinnedDate(null)
      }
    }
    document.addEventListener('mousedown', onDocDown)
    return () => document.removeEventListener('mousedown', onDocDown)
  }, [pinnedDate])

  const stats = useMemo(() => {
    let total = 0
    let activeDays = 0
    let peakIdx = -1
    let peakBytes = 0
    for (let i = 0; i < data.length; i++) {
      const b = data[i].bytes || 0
      total += b
      if (b > 0) activeDays++
      if (b > peakBytes) {
        peakBytes = b
        peakIdx = i
      }
    }
    const avgActive = activeDays > 0 ? total / activeDays : 0
    const latest = data.length > 0 ? data[data.length - 1] : null
    return { total, activeDays, peakIdx, peakBytes, avgActive, latest }
  }, [data])

  const pinnedIdx = useMemo(() => {
    if (!pinnedDate) return null
    const idx = data.findIndex((d) => d.date === pinnedDate)
    return idx >= 0 ? idx : null
  }, [data, pinnedDate])

  const activeIdx = pinnedIdx !== null ? pinnedIdx : hoverIdx
  const activePoint = activeIdx !== null ? data[activeIdx] : null

  if (!data.length) {
    return (
      <div ref={containerRef} className="h-52 flex items-center justify-center text-xs m-muted">
        {tr('暂无数据', 'No data yet')}
      </div>
    )
  }

  const rawMax = Math.max(
    1,
    ...data.map((d) => Math.max(showBars ? d.bytes : 0, showAvg ? d.avg7_bytes : 0)),
  )
  const maxVal = niceUpperBoundBinary(rawMax, 1024)

  const w = measuredW
  const h = 192
  const padL = 54
  const padR = 10
  const padT = 16
  const padB = 26
  const plotW = Math.max(120, w - padL - padR)
  const plotH = h - padT - padB
  const step = plotW / data.length
  const barW = Math.max(5, Math.min(20, step * 0.58))

  const xOf = (i: number) => padL + i * step + step / 2
  const yOf = (val: number) => padT + plotH - Math.min(1, Math.max(0, val / maxVal)) * plotH

  const avgPath = data
    .map((d, i) => `${i === 0 ? 'M' : 'L'}${xOf(i).toFixed(1)},${yOf(d.avg7_bytes).toFixed(1)}`)
    .join(' ')

  const xTickIndices = new Set<number>([0, data.length - 1])
  const tickStep = Math.max(1, Math.floor(data.length / 5))
  for (let i = tickStep; i < data.length - 2; i += tickStep) xTickIndices.add(i)

  const handleSvgPointer = (e: React.MouseEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    if (rect.width <= 0) return
    const relX = ((e.clientX - rect.left) / rect.width) * w
    const idx = Math.floor((relX - padL) / step)
    if (idx >= 0 && idx < data.length) {
      setHoverIdx(idx)
    } else if (relX < padL) {
      setHoverIdx(0)
    } else {
      setHoverIdx(data.length - 1)
    }
  }

  const handleSvgClick = () => {
    if (hoverIdx === null || !data[hoverIdx]) return
    const d = data[hoverIdx].date
    setPinnedDate((prev) => (prev === d ? null : d))
  }

  const tooltipLeftPct = activeIdx !== null ? (xOf(activeIdx) / w) * 100 : 50
  const alignRight = tooltipLeftPct > 60

  return (
    <div ref={containerRef} className="space-y-3" data-chart="daily-30d">
      {/* Header row with title, concrete summary chips & interactive series toggles */}
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div>
          <div className="text-sm font-semibold">{tr('近 30 天流量趋势', '30-day traffic trend')}</div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] m-muted mt-1">
            <span>
              {tr('30日对账累计', '30-day total')} <strong className="font-mono" style={{ color: 'var(--m-ink)' }}>{formatBytes(stats.total)}</strong>
            </span>
            <span>
              {tr('单日峰值', 'Daily peak')}{' '}
              <strong className="font-mono" style={{ color: 'var(--m-rose)' }}>
                {formatBytes(stats.peakBytes)}
              </strong>
              {stats.peakIdx >= 0 && stats.peakBytes > 0 && (
                <span className="ml-1 opacity-80">({data[stats.peakIdx].date.slice(5)})</span>
              )}
            </span>
            <span>
              {tr('活跃日均', 'Active-day average')}{' '}
              <strong className="font-mono" style={{ color: 'var(--m-ink)' }}>
                {formatBytes(stats.avgActive)}
              </strong>
              {stats.activeDays > 0 && <span className="ml-1 opacity-75">({stats.activeDays} {tr('天)', 'days)')}</span>}
            </span>
          </div>
        </div>

        <div className="flex items-center gap-1.5 text-[11px]">
          <button
            type="button"
            onClick={() => setShowBars((v) => !v)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full m-subtle cursor-pointer transition-opacity ${
              showBars ? 'opacity-100 font-medium' : 'opacity-45 line-through'
            }`}
          >
            <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-rose)' }} />
            {tr('日流量', 'Daily traffic')}
          </button>
          <button
            type="button"
            onClick={() => setShowAvg((v) => !v)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full m-subtle cursor-pointer transition-opacity ${
              showAvg ? 'opacity-100 font-medium' : 'opacity-45 line-through'
            }`}
          >
            <span className="w-3 border-t-2 border-dashed inline-block" style={{ borderColor: 'var(--m-cocoa)' }} />
            {tr('7 日均线', '7-day average')}
          </button>
        </div>
      </div>

      {/* Interactive SVG Chart + Skin-Adaptive Floating Tooltip */}
      <div className="relative select-none">
        <svg
          viewBox={`0 0 ${w} ${h}`}
          style={{ height: h }}
          className="w-full block overflow-visible cursor-crosshair"
          onMouseMove={handleSvgPointer}
          onMouseLeave={() => setHoverIdx(null)}
          onClick={handleSvgClick}
        >
          {/* Y-axis ticks & dashed horizontal gridlines */}
          <ChartYAxisGrid width={w} padL={padL} padR={padR} padT={padT} plotH={plotH} maxVal={maxVal} formatTick={formatBytes} />

          {/* Hover / Pinned column band & vertical crosshair */}
          {activeIdx !== null && (
            <g pointerEvents="none">
              <rect
                x={padL + activeIdx * step}
                y={padT}
                width={step}
                height={plotH}
                rx="4"
                fill="var(--m-rose)"
                opacity="0.09"
              />
              <line
                x1={xOf(activeIdx)}
                x2={xOf(activeIdx)}
                y1={padT}
                y2={padT + plotH}
                stroke="var(--m-rose)"
                strokeWidth="1"
                strokeDasharray="3 3"
                opacity="0.55"
              />
            </g>
          )}

          {/* Bars */}
          {showBars &&
            data.map((d, i) => {
              const bh = d.bytes > 0 ? Math.max(3, (d.bytes / maxVal) * plotH) : 1.5
              const x = xOf(i) - barW / 2
              const y = padT + plotH - bh
              const isActive = activeIdx === i
              const isPeak = i === stats.peakIdx && stats.peakBytes > 0
              const barOpacity = activeIdx === null ? 0.84 : isActive ? 1 : 0.45
              return (
                <g key={d.date}>
                  <rect
                    x={x}
                    y={y}
                    width={barW}
                    height={bh}
                    rx="3"
                    fill="var(--m-rose)"
                    opacity={barOpacity}
                    style={{ transition: 'opacity 120ms ease' }}
                  />
                  {isPeak && (
                    <circle
                      cx={xOf(i)}
                      cy={Math.max(padT + 3, y - 5)}
                      r="2.5"
                      fill="var(--m-rose)"
                    />
                  )}
                </g>
              )
            })}

          {/* 7-day rolling average dashed line */}
          {showAvg && (
            <path
              d={avgPath}
              fill="none"
              stroke="var(--m-cocoa)"
              strokeWidth="2"
              strokeDasharray="4 3"
              pointerEvents="none"
            />
          )}

          {/* Active dot on 7-day average line */}
          {showAvg && activeIdx !== null && activePoint && (
            <circle
              cx={xOf(activeIdx)}
              cy={yOf(activePoint.avg7_bytes)}
              r="3.8"
              fill="var(--m-card)"
              stroke="var(--m-cocoa)"
              strokeWidth="2"
              pointerEvents="none"
            />
          )}

          {/* Active top dot on bar */}
          {showBars && activeIdx !== null && activePoint && (
            <circle
              cx={xOf(activeIdx)}
              cy={yOf(activePoint.bytes)}
              r="3.8"
              fill="var(--m-card)"
              stroke="var(--m-rose)"
              strokeWidth="2"
              pointerEvents="none"
            />
          )}

          {/* X-axis dates */}
          {data.map((d, i) =>
            xTickIndices.has(i) ? (
              <text
                key={d.date}
                x={xOf(i)}
                y={h - 6}
                textAnchor={i === 0 ? 'start' : i === data.length - 1 ? 'end' : 'middle'}
                fontSize="9.5"
                className="font-mono"
                fill="var(--m-muted)"
              >
                {d.date.slice(5)}
              </text>
            ) : null,
          )}
        </svg>

        {/* Rich Floating Tooltip Card */}
        {activePoint && (
          <div
            data-chart-tooltip="daily-30d"
            className="absolute top-1.5 z-30 w-56 rounded-xl p-3 text-[11px] shadow-lg border m-border pointer-events-none"
            style={{
              background: 'var(--m-card)',
              color: 'var(--m-ink)',
              left: alignRight ? undefined : `calc(${Math.min(72, Math.max(8, tooltipLeftPct))}% + 10px)`,
              right: alignRight ? `calc(${Math.min(72, Math.max(4, 100 - tooltipLeftPct))}% + 10px)` : undefined,
            }}
          >
            <div className="flex items-center justify-between gap-2 pb-1.5 mb-1.5 border-b m-border">
              <span className="font-semibold font-mono">{formatDateWithWeekday(activePoint.date)}</span>
              {pinnedDate === activePoint.date && (
                <span className="inline-flex items-center gap-0.5 text-[10px] px-1.5 py-0.5 rounded-full m-rose-pill">
                  <Pin className="w-2.5 h-2.5" />
                  {tr('已固定', 'Pinned')}
                </span>
              )}
            </div>
            <div className="space-y-1">
              <div className="flex items-center justify-between gap-2">
                <span className="m-muted inline-flex items-center gap-1.5">
                  <span className="w-2 h-2 rounded-sm" style={{ background: 'var(--m-rose)' }} />
                  {tr('当日总流量', 'Daily total')}
                </span>
                <span className="font-mono font-bold">{formatBytes(activePoint.bytes)}</span>
              </div>
              <div className="flex items-center justify-between gap-2">
                <span className="m-muted inline-flex items-center gap-1.5">
                  <span className="w-2.5 border-t-2 border-dashed" style={{ borderColor: 'var(--m-cocoa)' }} />
                  {tr('7 日均线', '7-day average')}
                </span>
                <span className="font-mono font-medium">
                  {formatBytes(activePoint.avg7_bytes)}
                  {activePoint.avg7_bytes > 0 && activePoint.bytes > 0 && (
                    <span
                      className="ml-1 text-[10px]"
                      style={{
                        color: activePoint.bytes >= activePoint.avg7_bytes ? 'var(--m-rose)' : 'var(--m-teal)',
                      }}
                    >
                      ({activePoint.bytes >= activePoint.avg7_bytes ? '+' : ''}
                      {Math.round(((activePoint.bytes - activePoint.avg7_bytes) / activePoint.avg7_bytes) * 100)}%)
                    </span>
                  )}
                </span>
              </div>
              {((activePoint.tx_bytes || 0) > 0 || (activePoint.rx_bytes || 0) > 0) && (
                <div className="flex items-center justify-between gap-2 pt-1 mt-1 border-t m-border text-[10.5px]">
                  <span className="m-muted">{tr('上行 / 下行', 'Upload / download')}</span>
                  <span className="font-mono">
                    ↑ {formatBytes(activePoint.tx_bytes)} · ↓ {formatBytes(activePoint.rx_bytes)}
                  </span>
                </div>
              )}
              {((activePoint.proxy_bytes || 0) > 0 || (activePoint.chain_bytes || 0) > 0 || (activePoint.other_bytes || 0) > 0) && (
                <div className="space-y-0.5 pt-1 mt-1 border-t m-border text-[10.5px]">
                  <div className="flex items-center justify-between gap-2">
                    <span style={{ color: 'var(--m-rose)' }}>{tr('代理业务', 'Proxy traffic')}</span>
                    <span className="font-mono">{formatBytes(activePoint.proxy_bytes || 0)}</span>
                  </div>
                  {(activePoint.chain_bytes || 0) > 0 && (
                    <div className="flex items-center justify-between gap-2">
                      <span style={{ color: 'var(--m-violet)' }}>{tr('中转转发', 'Relay traffic')}</span>
                      <span className="font-mono">{formatBytes(activePoint.chain_bytes || 0)}</span>
                    </div>
                  )}
                  <div className="flex items-center justify-between gap-2">
                    <span style={{ color: 'var(--m-teal)' }}>{tr('未归类', 'Unclassified')}</span>
                    <span className="font-mono">
                      {formatBytes(
                        activePoint.other_bytes !== undefined
                          ? activePoint.other_bytes
                          : Math.max(0, activePoint.bytes - (activePoint.proxy_bytes || 0) - (activePoint.chain_bytes || 0)),
                      )}
                    </span>
                  </div>
                </div>
              )}
              {(activePoint.peak_speed_bps || 0) > 0 && (
                <div className="flex items-center justify-between gap-2 pt-1 mt-1 border-t m-border text-[10.5px]">
                  <span className="m-muted">{tr('当日峰值速率', 'Daily peak speed')}</span>
                  <span className="font-mono">{formatSpeed(activePoint.peak_speed_bps)}</span>
                </div>
              )}
            </div>
            <div className="text-[10px] m-muted mt-1.5 pt-1 border-t m-border opacity-80">
              {pinnedDate === activePoint.date ? tr('再次点击或点空白处取消固定', 'Click again or outside to unpin') : tr('悬停预览 · 点击柱条常驻详情', 'Hover to preview · Click a bar to pin details')}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}

/* ==================== 2. 实时速率脉冲（交互式双曲线面积图 + 时间轴） ==================== */

export const LiveSpeedAreaChart: React.FC<{
  points: LiveSpeedPoint[]
  peakSpeedBps?: number
  compact?: boolean
}> = ({ points, peakSpeedBps, compact }) => {
  const uid = useId().replace(/:/g, '')
  const containerRef = useRef<HTMLDivElement | null>(null)
  const measuredW = useContainerWidth(containerRef, 480)
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const [pinnedTs, setPinnedTs] = useState<number | null>(null)
  const [showDown, setShowDown] = useState(true)
  const [showUp, setShowUp] = useState(true)

  useEffect(() => {
    if (pinnedTs === null) return
    const onDocDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setPinnedTs(null)
      }
    }
    document.addEventListener('mousedown', onDocDown)
    return () => document.removeEventListener('mousedown', onDocDown)
  }, [pinnedTs])

  const list = useMemo<LiveSpeedPoint[]>(() => {
    if (points.length >= 2) return points
    if (points.length === 1) return [points[0], points[0]]
    return [
      { ts: 0, up_bps: 0, down_bps: 0 },
      { ts: 0, up_bps: 0, down_bps: 0 },
    ]
  }, [points])

  const summary = useMemo(() => {
    let peakIdx = 0
    let peakTotal = 0
    let sumTotal = 0
    for (let i = 0; i < list.length; i++) {
      const tot = (list[i].up_bps || 0) + (list[i].down_bps || 0)
      sumTotal += tot
      if (tot >= peakTotal) {
        peakTotal = tot
        peakIdx = i
      }
    }
    const latest = list[list.length - 1]
    const avgTotal = list.length > 0 ? sumTotal / list.length : 0
    const effectivePeak = Math.max(peakSpeedBps || 0, peakTotal)
    return {
      latestUp: latest?.up_bps || 0,
      latestDown: latest?.down_bps || 0,
      latestTotal: (latest?.up_bps || 0) + (latest?.down_bps || 0),
      avgTotal,
      peakTotal: effectivePeak,
      peakIdx,
      peakTs: list[peakIdx]?.ts,
      spanLabel: formatSpanLabel(list[0]?.ts, latest?.ts),
    }
  }, [list, peakSpeedBps])

  const pinnedIdx = useMemo(() => {
    if (pinnedTs === null) return null
    const idx = list.findIndex((p) => p.ts === pinnedTs)
    return idx >= 0 ? idx : null
  }, [list, pinnedTs])

  const activeIdx = pinnedIdx !== null ? pinnedIdx : hoverIdx
  const activePoint = activeIdx !== null ? list[activeIdx] : null

  // Compact mini sparkline mode (used inside Servers sub-tab cards)
  if (compact) {
    const h = 68
    const w = 360
    const maxVal = niceUpperBoundBinary(
      Math.max(1024, ...list.map((p) => Math.max(p.up_bps || 0, p.down_bps || 0))),
      1024,
    )
    const xOf = (i: number) => (i / Math.max(1, list.length - 1)) * w
    const yOf = (v: number) => h - 6 - (Math.min(maxVal, Math.max(0, v)) / maxVal) * (h - 14)
    const toPath = (key: 'up_bps' | 'down_bps') =>
      list.map((p, i) => `${i === 0 ? 'M' : 'L'}${xOf(i).toFixed(1)},${yOf(p[key] || 0).toFixed(1)}`).join(' ')
    const downLine = toPath('down_bps')
    const upLine = toPath('up_bps')

    return (
      <div ref={containerRef} className="relative select-none">
        <svg
          viewBox={`0 0 ${w} ${h}`}
          className="w-full h-16 cursor-crosshair"
          onMouseMove={(e) => {
            const rect = e.currentTarget.getBoundingClientRect()
            if (rect.width <= 0) return
            const ratio = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width))
            setHoverIdx(Math.round(ratio * (list.length - 1)))
          }}
          onMouseLeave={() => setHoverIdx(null)}
        >
          <path d={`${downLine} L${w},${h} L0,${h} Z`} fill="var(--m-teal)" opacity="0.14" />
          <path d={downLine} fill="none" stroke="var(--m-teal)" strokeWidth="1.8" />
          <path d={`${upLine} L${w},${h} L0,${h} Z`} fill="var(--m-rose)" opacity="0.12" />
          <path d={upLine} fill="none" stroke="var(--m-rose)" strokeWidth="1.6" />
          {hoverIdx !== null && list[hoverIdx] && (
            <g pointerEvents="none">
              <line
                x1={xOf(hoverIdx)}
                x2={xOf(hoverIdx)}
                y1={4}
                y2={h - 4}
                stroke="var(--m-muted)"
                strokeWidth="1"
                strokeDasharray="2 2"
              />
              <circle cx={xOf(hoverIdx)} cy={yOf(list[hoverIdx].down_bps || 0)} r="3" fill="var(--m-teal)" />
              <circle cx={xOf(hoverIdx)} cy={yOf(list[hoverIdx].up_bps || 0)} r="3" fill="var(--m-rose)" />
            </g>
          )}
        </svg>
        {hoverIdx !== null && list[hoverIdx] && (
          <div
            className="absolute -top-7 right-0 z-20 px-2 py-0.5 rounded-lg text-[10px] font-mono shadow border m-border pointer-events-none whitespace-nowrap"
            style={{ background: 'var(--m-card)', color: 'var(--m-ink)' }}
          >
            {list[hoverIdx].ts ? `${formatClock(list[hoverIdx].ts)} · ` : ''}
            ↓{formatSpeed(list[hoverIdx].down_bps)} ↑{formatSpeed(list[hoverIdx].up_bps)}
          </div>
        )}
      </div>
    )
  }

  // Full dashboard interactive pulse chart
  const w = measuredW
  const h = 192
  const padL = 62
  const padR = 10
  const padT = 16
  const padB = 26
  const plotW = Math.max(120, w - padL - padR)
  const plotH = h - padT - padB

  const rawMax = Math.max(
    1024,
    ...list.map((p) => Math.max(showUp ? p.up_bps || 0 : 0, showDown ? p.down_bps || 0 : 0)),
  )
  const maxVal = niceUpperBoundBinary(rawMax, 1024)

  const xOf = (i: number) => padL + (i / Math.max(1, list.length - 1)) * plotW
  const yOf = (val: number) => padT + plotH - (Math.min(maxVal, Math.max(0, val)) / maxVal) * plotH

  const toPath = (key: 'up_bps' | 'down_bps') =>
    list.map((p, i) => `${i === 0 ? 'M' : 'L'}${xOf(i).toFixed(1)},${yOf(p[key] || 0).toFixed(1)}`).join(' ')

  const downLine = toPath('down_bps')
  const upLine = toPath('up_bps')
  const baseY = padT + plotH

  const xTickIndices = new Set<number>([0, list.length - 1])
  if (list.length >= 9) {
    xTickIndices.add(Math.round((list.length - 1) / 3))
    xTickIndices.add(Math.round(((list.length - 1) * 2) / 3))
  } else if (list.length >= 3) {
    xTickIndices.add(Math.floor((list.length - 1) / 2))
  }

  const handleSvgPointer = (e: React.MouseEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect()
    if (rect.width <= 0) return
    const relX = ((e.clientX - rect.left) / rect.width) * w
    const ratio = Math.min(1, Math.max(0, (relX - padL) / plotW))
    setHoverIdx(Math.round(ratio * (list.length - 1)))
  }

  const handleSvgClick = () => {
    if (hoverIdx === null || !list[hoverIdx]) return
    const ts = list[hoverIdx].ts ?? hoverIdx
    setPinnedTs((prev) => (prev === ts ? null : ts))
  }

  const tooltipLeftPct = activeIdx !== null ? (xOf(activeIdx) / w) * 100 : 50
  const alignRight = tooltipLeftPct > 56

  return (
    <div ref={containerRef} className="space-y-3" data-chart="live-speed-pulse">
      {/* Header row with title, live/avg/peak summary chips & clickable series toggles */}
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div>
          <div className="text-sm font-semibold flex items-center gap-2">
            <span>{tr('实时速率脉冲', 'Live throughput')}</span>
            <span className="text-[10px] font-normal px-2 py-0.5 rounded-full m-subtle m-muted">
              {summary.spanLabel} · {points.length} {tr('点', 'points')}
            </span>
          </div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] m-muted mt-1">
            <span>
              {tr('当前', 'Current')}{' '}
              <strong className="font-mono" style={{ color: 'var(--m-ink)' }}>
                {formatSpeed(summary.latestTotal)}
              </strong>
            </span>
            <span>
              {tr('均速', 'Average')}{' '}
              <strong className="font-mono" style={{ color: 'var(--m-ink)' }}>
                {formatSpeed(summary.avgTotal)}
              </strong>
            </span>
            <span>
              {tr('总峰值', 'Peak')}{' '}
              <strong className="font-mono" style={{ color: 'var(--m-rose)' }}>
                {formatSpeed(summary.peakTotal)}
              </strong>
              {summary.peakTs ? <span className="ml-1 opacity-80">({formatClock(summary.peakTs)})</span> : null}
            </span>
          </div>
        </div>

        <div className="flex items-center gap-1.5 text-[11px]">
          <button
            type="button"
            onClick={() => setShowDown((v) => !v)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full m-subtle cursor-pointer transition-opacity ${
              showDown ? 'opacity-100 font-medium' : 'opacity-45 line-through'
            }`}
            style={{ color: 'var(--m-teal)' }}
          >
            <span className="w-2 h-2 rounded-full inline-block" style={{ background: 'var(--m-teal)' }} />
            {tr('下行', 'Download')}
          </button>
          <button
            type="button"
            onClick={() => setShowUp((v) => !v)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full m-subtle cursor-pointer transition-opacity ${
              showUp ? 'opacity-100 font-medium' : 'opacity-45 line-through'
            }`}
            style={{ color: 'var(--m-rose)' }}
          >
            <span className="w-2 h-2 rounded-full inline-block" style={{ background: 'var(--m-rose)' }} />
            {tr('上行', 'Upload')}
          </button>
        </div>
      </div>

      {/* Interactive SVG Pulse Chart + Floating Tooltip */}
      <div className="relative select-none">
        <svg
          viewBox={`0 0 ${w} ${h}`}
          style={{ height: h }}
          className="w-full block overflow-visible cursor-crosshair"
          onMouseMove={handleSvgPointer}
          onMouseLeave={() => setHoverIdx(null)}
          onClick={handleSvgClick}
        >
          <defs>
            <linearGradient id={`down-grad-${uid}`} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--m-teal)" stopOpacity="0.28" />
              <stop offset="100%" stopColor="var(--m-teal)" stopOpacity="0.02" />
            </linearGradient>
            <linearGradient id={`up-grad-${uid}`} x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--m-rose)" stopOpacity="0.25" />
              <stop offset="100%" stopColor="var(--m-rose)" stopOpacity="0.02" />
            </linearGradient>
          </defs>

          {/* Y-axis ticks & dashed horizontal gridlines */}
          <ChartYAxisGrid width={w} padL={padL} padR={padR} padT={padT} plotH={plotH} maxVal={maxVal} formatTick={formatSpeed} />

          {/* Area + Line Series */}
          {showDown && (
            <>
              <path d={`${downLine} L${xOf(list.length - 1).toFixed(1)},${baseY} L${padL},${baseY} Z`} fill={`url(#down-grad-${uid})`} />
              <path d={downLine} fill="none" stroke="var(--m-teal)" strokeWidth="2" strokeLinejoin="round" />
            </>
          )}
          {showUp && (
            <>
              <path d={`${upLine} L${xOf(list.length - 1).toFixed(1)},${baseY} L${padL},${baseY} Z`} fill={`url(#up-grad-${uid})`} />
              <path d={upLine} fill="none" stroke="var(--m-rose)" strokeWidth="1.9" strokeLinejoin="round" />
            </>
          )}

          {/* Peak highlight marker */}
          {summary.peakTotal > 0 && activeIdx === null && (
            <circle
              cx={xOf(summary.peakIdx)}
              cy={yOf(
                Math.max(
                  showUp ? list[summary.peakIdx]?.up_bps || 0 : 0,
                  showDown ? list[summary.peakIdx]?.down_bps || 0 : 0,
                ),
              )}
              r="3"
              fill="var(--m-card)"
              stroke="var(--m-rose)"
              strokeWidth="1.8"
              pointerEvents="none"
            />
          )}

          {/* Active Crosshair + Dual Point Markers */}
          {activeIdx !== null && activePoint && (
            <g pointerEvents="none">
              <line
                x1={xOf(activeIdx)}
                x2={xOf(activeIdx)}
                y1={padT}
                y2={baseY}
                stroke="var(--m-cocoa)"
                strokeWidth="1.2"
                strokeDasharray="3 3"
                opacity="0.65"
              />
              {showDown && (
                <circle
                  cx={xOf(activeIdx)}
                  cy={yOf(activePoint.down_bps || 0)}
                  r="4.2"
                  fill="var(--m-card)"
                  stroke="var(--m-teal)"
                  strokeWidth="2.2"
                />
              )}
              {showUp && (
                <circle
                  cx={xOf(activeIdx)}
                  cy={yOf(activePoint.up_bps || 0)}
                  r="4.2"
                  fill="var(--m-card)"
                  stroke="var(--m-rose)"
                  strokeWidth="2.2"
                />
              )}
            </g>
          )}

          {/* X-axis real clock timestamps */}
          {list.map((p, i) =>
            xTickIndices.has(i) ? (
              <text
                key={`${i}-${p.ts || 0}`}
                x={xOf(i)}
                y={h - 6}
                textAnchor={i === 0 ? 'start' : i === list.length - 1 ? 'end' : 'middle'}
                fontSize="9.5"
                className="font-mono"
                fill="var(--m-muted)"
              >
                {p.ts ? formatClock(p.ts) : i === list.length - 1 ? tr('现在', 'Now') : `#${i + 1}`}
              </text>
            ) : null,
          )}
        </svg>

        {/* Rich Floating Tooltip Card */}
        {activePoint && activeIdx !== null && (
          <div
            data-chart-tooltip="live-speed-pulse"
            className="absolute top-1.5 z-30 w-52 rounded-xl p-3 text-[11px] shadow-lg border m-border pointer-events-none"
            style={{
              background: 'var(--m-card)',
              color: 'var(--m-ink)',
              left: alignRight ? undefined : `calc(${Math.min(68, Math.max(10, tooltipLeftPct))}% + 10px)`,
              right: alignRight ? `calc(${Math.min(68, Math.max(4, 100 - tooltipLeftPct))}% + 10px)` : undefined,
            }}
          >
            <div className="flex items-center justify-between gap-2 pb-1.5 mb-1.5 border-b m-border">
              <span className="font-semibold font-mono">
                {activePoint.ts ? formatClock(activePoint.ts) : tr('采样点 #{0}', 'Sample #{0}', activeIdx + 1)}
              </span>
              {pinnedTs !== null && (activePoint.ts ?? activeIdx) === pinnedTs && (
                <span className="inline-flex items-center gap-0.5 text-[10px] px-1.5 py-0.5 rounded-full m-rose-pill">
                  <Pin className="w-2.5 h-2.5" />
                  {tr('已固定', 'Pinned')}
                </span>
              )}
            </div>
            <div className="space-y-1">
              <div className="flex items-center justify-between gap-2">
                <span className="m-muted">{tr('总吞吐速率', 'Total throughput')}</span>
                <span className="font-mono font-bold">
                  {formatSpeed((activePoint.up_bps || 0) + (activePoint.down_bps || 0))}
                </span>
              </div>
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5" style={{ color: 'var(--m-teal)' }}>
                  <span className="w-2 h-2 rounded-full" style={{ background: 'var(--m-teal)' }} />
                  {tr('下行 (入站)', 'Download (inbound)')}
                </span>
                <span className="font-mono font-semibold">{formatSpeed(activePoint.down_bps)}</span>
              </div>
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5" style={{ color: 'var(--m-rose)' }}>
                  <span className="w-2 h-2 rounded-full" style={{ background: 'var(--m-rose)' }} />
                  {tr('上行 (出站)', 'Upload (outbound)')}
                </span>
                <span className="font-mono font-semibold">{formatSpeed(activePoint.up_bps)}</span>
              </div>
              {summary.peakTotal > 0 && (
                <div className="flex items-center justify-between gap-2 pt-1 mt-1 border-t m-border text-[10.5px] m-muted">
                  <span>{tr('占窗口峰值', 'Share of peak')}</span>
                  <span className="font-mono">
                    {Math.min(
                      100,
                      Math.round((((activePoint.up_bps || 0) + (activePoint.down_bps || 0)) / summary.peakTotal) * 100),
                    )}
                    %
                  </span>
                </div>
              )}
            </div>
            <div className="text-[10px] m-muted mt-1.5 pt-1 border-t m-border opacity-80">
              {pinnedTs !== null ? tr('再次点击或点空白处取消固定', 'Click again or outside to unpin') : tr('悬停追踪时刻 · 点击固定数值', 'Hover to inspect · Click to pin')}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}

/* ==================== 3. 三层流量对账交互式堆叠柱图 (TrafficDetailPage) ==================== */

export const StackedBarChart: React.FC<{ data: StackedDailyPoint[] }> = ({ data }) => {
  const containerRef = useRef<HTMLDivElement | null>(null)
  const measuredW = useContainerWidth(containerRef, 640)
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const [pinnedDate, setPinnedDate] = useState<string | null>(null)

  useEffect(() => {
    if (!pinnedDate) return
    const onDocDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setPinnedDate(null)
      }
    }
    document.addEventListener('mousedown', onDocDown)
    return () => document.removeEventListener('mousedown', onDocDown)
  }, [pinnedDate])

  if (!data.length) {
    return (
      <div ref={containerRef} className="h-44 flex items-center justify-center text-xs m-muted">
        {tr('所选区间暂无流量数据', 'No traffic data for the selected period')}
      </div>
    )
  }

  const rawMax = Math.max(1, ...data.map((d) => d.proxy_bytes + d.chain_bytes + d.other_bytes))
  const maxVal = niceUpperBoundBinary(rawMax, 1024)
  const w = measuredW
  const h = 192
  const padL = 54
  const padR = 10
  const padT = 14
  const padB = 26
  const plotW = Math.max(120, w - padL - padR)
  const plotH = h - padT - padB
  const step = plotW / data.length
  const barW = Math.max(5, Math.min(20, step * 0.58))
  const xOf = (i: number) => padL + i * step + step / 2

  const pinnedIdx = pinnedDate ? data.findIndex((d) => d.date === pinnedDate) : -1
  const activeIdx = pinnedIdx >= 0 ? pinnedIdx : hoverIdx
  const activePoint = activeIdx !== null ? data[activeIdx] : null

  const xTickIndices = new Set<number>([0, data.length - 1])
  const tickStep = Math.max(1, Math.floor(data.length / 5))
  for (let i = tickStep; i < data.length - 2; i += tickStep) xTickIndices.add(i)

  const tooltipLeftPct = activeIdx !== null ? (xOf(activeIdx) / w) * 100 : 50
  const alignRight = tooltipLeftPct > 60

  return (
    <div ref={containerRef} className="relative select-none" data-chart="detail-stacked">
      <svg
        viewBox={`0 0 ${w} ${h}`}
        style={{ height: h }}
        className="w-full block overflow-visible cursor-crosshair"
        onMouseMove={(e) => {
          const rect = e.currentTarget.getBoundingClientRect()
          if (rect.width <= 0) return
          const relX = ((e.clientX - rect.left) / rect.width) * w
          const idx = Math.floor((relX - padL) / step)
          setHoverIdx(Math.min(data.length - 1, Math.max(0, idx)))
        }}
        onMouseLeave={() => setHoverIdx(null)}
        onClick={() => {
          if (hoverIdx === null || !data[hoverIdx]) return
          const d = data[hoverIdx].date
          setPinnedDate((prev) => (prev === d ? null : d))
        }}
      >
        <ChartYAxisGrid width={w} padL={padL} padR={padR} padT={padT} plotH={plotH} maxVal={maxVal} formatTick={formatBytes} />

        {activeIdx !== null && (
          <rect
            x={padL + activeIdx * step}
            y={padT}
            width={step}
            height={plotH}
            rx="4"
            fill="var(--m-rose)"
            opacity="0.08"
            pointerEvents="none"
          />
        )}

        {data.map((d, i) => {
          const x = xOf(i) - barW / 2
          const hProxy = (d.proxy_bytes / maxVal) * plotH
          const hChain = (d.chain_bytes / maxVal) * plotH
          const hOther = (d.other_bytes / maxVal) * plotH
          const yProxy = padT + plotH - hProxy
          const yChain = yProxy - hChain
          const yOther = yChain - hOther
          const opacity = activeIdx === null || activeIdx === i ? 0.92 : 0.45
          return (
            <g key={d.date} opacity={opacity} style={{ transition: 'opacity 120ms ease' }}>
              {hProxy > 0 && <rect x={x} y={yProxy} width={barW} height={hProxy} rx="2" fill="var(--m-rose)" />}
              {hChain > 0 && <rect x={x} y={yChain} width={barW} height={hChain} rx="2" fill="var(--m-violet)" />}
              {hOther > 0 && <rect x={x} y={yOther} width={barW} height={hOther} rx="2" fill="var(--m-teal)" />}
              {xTickIndices.has(i) && (
                <text
                  x={xOf(i)}
                  y={h - 6}
                  textAnchor={i === 0 ? 'start' : i === data.length - 1 ? 'end' : 'middle'}
                  fontSize="9.5"
                  className="font-mono"
                  fill="var(--m-muted)"
                >
                  {d.date.slice(5)}
                </text>
              )}
            </g>
          )
        })}
      </svg>

      {activePoint && (
        <div
          className="absolute top-1.5 z-30 w-52 rounded-xl p-3 text-[11px] shadow-lg border m-border pointer-events-none"
          style={{
            background: 'var(--m-card)',
            color: 'var(--m-ink)',
            left: alignRight ? undefined : `calc(${Math.min(70, Math.max(8, tooltipLeftPct))}% + 10px)`,
            right: alignRight ? `calc(${Math.min(70, Math.max(4, 100 - tooltipLeftPct))}% + 10px)` : undefined,
          }}
        >
          <div className="font-semibold font-mono pb-1.5 mb-1.5 border-b m-border">
            {formatDateWithWeekday(activePoint.date)}
          </div>
          <div className="space-y-1">
            <div className="flex justify-between">
              <span className="m-muted">{tr('对账总流量', 'Total traffic')}</span>
              <span className="font-mono font-bold">
                {formatBytes(activePoint.proxy_bytes + activePoint.chain_bytes + activePoint.other_bytes)}
              </span>
            </div>
            <div className="flex justify-between">
              <span style={{ color: 'var(--m-rose)' }}>{tr('代理用户流量', 'Proxy user traffic')}</span>
              <span className="font-mono">{formatBytes(activePoint.proxy_bytes)}</span>
            </div>
            <div className="flex justify-between">
              <span style={{ color: 'var(--m-violet)' }}>{tr('中转链式流量', 'Relay chain traffic')}</span>
              <span className="font-mono">{formatBytes(activePoint.chain_bytes)}</span>
            </div>
            <div className="flex justify-between">
              <span style={{ color: 'var(--m-teal)' }}>{tr('未归类流量', 'Unclassified traffic')}</span>
              <span className="font-mono">{formatBytes(activePoint.other_bytes)}</span>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
