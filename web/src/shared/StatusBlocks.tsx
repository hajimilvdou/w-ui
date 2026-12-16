import { tr } from './language.ts'
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Pin, X } from 'lucide-react'

export interface StatusTooltipPayload {
  title: string
  badge?: string
  badgeColor?: string
  value: string
  valueColor?: string
  detail?: string
  metaLeft?: string
  metaRight?: string
  swatchColor?: string
}

interface ActiveTooltip {
  key: string
  pinned: boolean
  anchorEl: HTMLElement
  data: StatusTooltipPayload
}

type Listener = (state: ActiveTooltip | null) => void

// Lightweight singleton tooltip controller:
// - Zero React re-renders inside 28-cell bars during mouse hover (CSS :hover handles dot highlight at 120fps)
// - Single persistent GPU-composited tooltip host (translate3d) that glides smoothly without unmount/remount jank
// - Click any dot to pin its popup permanently until clicking another dot, pressing Esc, or clicking elsewhere
class StatusTooltipController {
  private current: ActiveTooltip | null = null
  private listeners = new Set<Listener>()
  private hideTimer: number | null = null

  subscribe(fn: Listener): () => void {
    this.listeners.add(fn)
    fn(this.current)
    return () => {
      this.listeners.delete(fn)
    }
  }

  private emit() {
    for (const fn of this.listeners) {
      fn(this.current)
    }
  }

  private clearHideTimer() {
    if (this.hideTimer !== null) {
      window.clearTimeout(this.hideTimer)
      this.hideTimer = null
    }
  }

  getPinnedKey(): string | null {
    return this.current?.pinned ? this.current.key : null
  }

  hoverShow(key: string, anchorEl: HTMLElement, data: StatusTooltipPayload) {
    this.clearHideTimer()
    // Never hijack a click-pinned tooltip when the user merely moves the mouse across other dots.
    if (this.current?.pinned) return
    this.current = { key, pinned: false, anchorEl, data }
    this.emit()
  }

  hoverHide(prefix?: string) {
    if (this.current?.pinned) return
    if (prefix && this.current && !this.current.key.startsWith(prefix)) return
    this.clearHideTimer()
    this.hideTimer = window.setTimeout(() => {
      this.hideTimer = null
      if (this.current && !this.current.pinned) {
        this.current = null
        this.emit()
      }
    }, 45)
  }

  togglePin(key: string, anchorEl: HTMLElement, data: StatusTooltipPayload) {
    this.clearHideTimer()
    // Clicking the already-pinned dot toggles it closed; clicking a different dot switches the pinned popup to the new dot.
    if (this.current?.pinned && this.current.key === key) {
      this.current = null
      this.emit()
      return
    }
    this.current = { key, pinned: true, anchorEl, data }
    this.emit()
  }

  refreshIfActive(key: string, data: StatusTooltipPayload) {
    if (!this.current || this.current.key !== key) return
    this.current = { ...this.current, data }
    this.emit()
  }

  dismiss() {
    this.clearHideTimer()
    if (this.current !== null) {
      this.current = null
      this.emit()
    }
  }
}

export const statusTooltipBus = new StatusTooltipController()

function formatClock(unixSec: number): string {
  if (!unixSec || unixSec <= 0) return '—'
  const d = new Date(unixSec * 1000)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  return `${hh}:${mm}:${ss}`
}

function formatRelativeAge(unixSec: number, lang: 'zh' | 'en' = 'zh'): string {
  if (!unixSec || unixSec <= 0) return ''
  const diff = Math.max(0, Math.round(Date.now() / 1000 - unixSec))
  if (lang === 'en') {
    if (diff < 10) return 'just now'
    if (diff < 60) return `${diff}s ago`
    if (diff < 3600) return `${Math.floor(diff / 60)}m ago`
    return `${Math.floor(diff / 3600)}h ago`
  }
  if (diff < 10) return tr('刚刚', 'Just now')
  if (diff < 60) return tr('{0} 秒前', '{0} seconds ago', diff)
  if (diff < 3600) return tr('{0} 分钟前', '{0} minutes ago', Math.floor(diff / 60))
  return tr('{0} 小时前', '{0} hours ago', Math.floor(diff / 3600))
}

// Track pinned key locally only when a bar contains the pinned key (zero re-renders on hover!)
function usePinnedKeyForScope(scopePrefix: string): string | null {
  const [pinnedKey, setPinnedKey] = useState<string | null>(() => {
    const k = statusTooltipBus.getPinnedKey()
    return k && k.startsWith(scopePrefix) ? k : null
  })

  useEffect(() => {
    return statusTooltipBus.subscribe((st) => {
      const next = st?.pinned && st.key.startsWith(scopePrefix) ? st.key : null
      setPinnedKey((prev) => (prev === next ? prev : next))
    })
  }, [scopePrefix])

  return pinnedKey
}

let mountedHosts = 0

/**
 * Single persistent GPU-composited floating tooltip host.
 * Mount once near app root (ProbeApp / AdminApp / UserApp).
 */
export const StatusTooltipHost: React.FC = () => {
  const [active, setActive] = useState<ActiveTooltip | null>(null)
  const [isOwner, setIsOwner] = useState(false)
  const tipRef = useRef<HTMLDivElement | null>(null)
  const wasVisibleRef = useRef(false)
  const rafScrollRef = useRef<number | null>(null)

  useEffect(() => {
    mountedHosts += 1
    const owner = mountedHosts === 1
    setIsOwner(owner)
    const unsub = owner ? statusTooltipBus.subscribe(setActive) : () => {}
    return () => {
      unsub()
      mountedHosts = Math.max(0, mountedHosts - 1)
    }
  }, [])

  const syncPosition = useCallback((el: HTMLElement | null, glide: boolean) => {
    const tip = tipRef.current
    if (!tip || !el || !el.isConnected) return false
    const rect = el.getBoundingClientRect()
    // If anchor scrolled completely out of viewport, report invisible so pinned tooltip auto-dismisses cleanly.
    if (rect.width === 0 && rect.height === 0) return false
    if (rect.bottom < 0 || rect.top > window.innerHeight || rect.right < 0 || rect.left > window.innerWidth) {
      return false
    }

    const tipW = tip.offsetWidth || 216
    const tipH = tip.offsetHeight || 96
    const vw = window.innerWidth
    const vh = window.innerHeight
    const pad = 10

    let x = rect.left + rect.width / 2 - tipW / 2
    if (x < pad) x = pad
    if (x + tipW > vw - pad) x = Math.max(pad, vw - tipW - pad)

    let y = rect.top - tipH - 10
    if (y < pad) {
      y = Math.min(vh - tipH - pad, rect.bottom + 10)
    }

    tip.dataset.gliding = glide ? 'true' : 'false'
    tip.style.transform = `translate3d(${Math.round(x)}px, ${Math.round(y)}px, 0)`
    return true
  }, [])

  useLayoutEffect(() => {
    if (!active) {
      wasVisibleRef.current = false
      return
    }
    const ok = syncPosition(active.anchorEl, wasVisibleRef.current)
    if (!ok) {
      statusTooltipBus.dismiss()
      wasVisibleRef.current = false
      return
    }
    wasVisibleRef.current = true
  }, [active, syncPosition])

  // Outside-click, Escape, and scroll handling
  useEffect(() => {
    if (!active) return

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') statusTooltipBus.dismiss()
    }

    const onScrollOrResize = () => {
      if (!active.pinned) {
        statusTooltipBus.dismiss()
        return
      }
      if (rafScrollRef.current !== null) return
      rafScrollRef.current = window.requestAnimationFrame(() => {
        rafScrollRef.current = null
        if (!syncPosition(active.anchorEl, false)) {
          statusTooltipBus.dismiss()
        }
      })
    }

    const onPointerDown = (e: PointerEvent) => {
      if (!active.pinned) return
      const target = e.target as HTMLElement | null
      if (!target) return
      if (target.closest('[data-status-tooltip="true"]')) return
      if (target.closest('[data-status-interactive="true"]')) return
      statusTooltipBus.dismiss()
    }

    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('scroll', onScrollOrResize, { passive: true, capture: true })
    window.addEventListener('resize', onScrollOrResize, { passive: true })
    document.addEventListener('pointerdown', onPointerDown, true)

    return () => {
      if (rafScrollRef.current !== null) {
        window.cancelAnimationFrame(rafScrollRef.current)
        rafScrollRef.current = null
      }
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('scroll', onScrollOrResize, true)
      window.removeEventListener('resize', onScrollOrResize)
      document.removeEventListener('pointerdown', onPointerDown, true)
    }
  }, [active, syncPosition])

  if (!isOwner || !active || typeof document === 'undefined') return null

  const { data, pinned } = active

  return createPortal(
    <div
      ref={tipRef}
      role="tooltip"
      data-status-tooltip="true"
      data-pinned={pinned ? 'true' : 'false'}
      data-gliding="false"
      className="status-tooltip"
    >
      <div className="flex items-center justify-between gap-2 mb-1">
        <span className="inline-flex items-center gap-1.5 font-semibold truncate min-w-0">
          {data.swatchColor && (
            <span
              className="w-2 h-2 rounded-full shrink-0"
              style={{ backgroundColor: data.swatchColor }}
            />
          )}
          <span className="truncate">{data.title}</span>
        </span>
        <div className="inline-flex items-center gap-1 shrink-0">
          {data.badge && (
            <span
              className="text-[10px] font-semibold px-1.5 py-0.5 rounded-full shrink-0"
              style={{
                backgroundColor: `color-mix(in srgb, ${data.badgeColor || 'var(--p-accent, var(--m-cocoa))'} 16%, transparent)`,
                color: data.badgeColor || 'var(--p-text, var(--m-text))',
              }}
            >
              {data.badge}
            </span>
          )}
          {pinned && (
            <button
              type="button"
              data-tooltip-close="true"
              onClick={(e) => {
                e.stopPropagation()
                statusTooltipBus.dismiss()
              }}
              aria-label="Close"
              title="Close"
              className="w-4 h-4 rounded-full inline-flex items-center justify-center cursor-pointer opacity-70 hover:opacity-100"
              style={{
                backgroundColor: 'var(--p-subtle, var(--m-subtle))',
                color: 'var(--p-text, var(--m-text))',
              }}
            >
              <X size={10} />
            </button>
          )}
        </div>
      </div>

      <div
        className="text-[13px] font-bold font-mono tracking-tight"
        style={{ color: data.valueColor || 'var(--p-text, var(--m-text))' }}
      >
        {data.value}
      </div>

      {data.detail && (
        <div
          className="text-[10.5px] mt-0.5 truncate"
          style={{ color: 'var(--p-muted, var(--m-muted))' }}
        >
          {data.detail}
        </div>
      )}

      {(data.metaLeft || data.metaRight || pinned) && (
        <div
          className="flex items-center justify-between gap-2.5 mt-1.5 pt-1 border-t text-[10px] font-mono"
          style={{
            borderColor: 'var(--p-border, var(--m-border))',
            color: 'var(--p-muted, var(--m-muted))',
          }}
        >
          <span className="truncate inline-flex items-center gap-1">
            {pinned && <Pin size={9} className="shrink-0" style={{ color: 'var(--p-accent, var(--m-rose))' }} />}
            <span className="truncate">{data.metaLeft}</span>
          </span>
          <span className="shrink-0">{data.metaRight}</span>
        </div>
      )}
    </div>,
    document.body,
  )
}

export interface SegBarProps {
  pct: number
  color: string
  count?: number
  size?: 'sm' | 'lg'
  label: string
  valueText: string
  detailText?: string
  remainingMode?: boolean
  lang?: 'zh' | 'en'
}

export const SegBar: React.FC<SegBarProps> = React.memo(
  ({
    pct,
    color,
    count = 16,
    size = 'sm',
    label,
    valueText,
    detailText,
    remainingMode = false,
    lang = 'zh',
  }) => {
    const scope = `seg:${useId()}:`
    const clamped = Math.max(0, Math.min(100, Number.isFinite(pct) ? pct : 0))
    const filledCount = clamped <= 0 ? 0 : Math.max(1, Math.round((clamped / 100) * count))
    const pinnedKey = usePinnedKeyForScope(scope)

    const buildPayload = useCallback(
      (idx: number): StatusTooltipPayload => {
        const isFilled = idx < filledCount
        const step = 100 / count
        const startPct = (idx * step).toFixed(1)
        const endPct = ((idx + 1) * step).toFixed(1)
        const slotStatus =
          lang === 'en'
            ? remainingMode
              ? isFilled
                ? 'Remaining'
                : 'Used'
              : isFilled
                ? 'Active'
                : 'Free'
            : remainingMode
              ? isFilled
                ? tr('剩余可用', 'Available')
                : tr('已消耗', 'Used')
              : isFilled
                ? tr('已占用', 'In use')
                : tr('空闲余量', 'Free')
        return {
          title: label,
          badge: slotStatus,
          badgeColor: isFilled ? color : 'var(--p-muted, var(--m-muted))',
          value: valueText,
          valueColor: color,
          detail: detailText,
          metaLeft: lang === 'en' ? `Slot #${idx + 1} / ${count}` : tr('刻度格 #{0} / {1}', 'Segment #{0} / {1}', idx + 1, count),
          metaRight: `${startPct}%–${endPct}%`,
          swatchColor: isFilled ? color : 'var(--p-empty, var(--m-subtle-2))',
        }
      },
      [count, filledCount, label, valueText, detailText, color, remainingMode, lang],
    )

    // Keep pinned tooltip values fresh during live 2s WebSocket updates.
    useEffect(() => {
      if (!pinnedKey) return
      const idx = Number(pinnedKey.slice(scope.length))
      if (Number.isInteger(idx) && idx >= 0 && idx < count) {
        statusTooltipBus.refreshIfActive(pinnedKey, buildPayload(idx))
      }
    }, [pinnedKey, scope, count, buildPayload])

    return (
      <div
        className="status-seg-track"
        data-size={size}
        data-bar-type="seg"
        style={{ gridTemplateColumns: `repeat(${count}, minmax(0, 1fr))` }}
        onMouseLeave={() => statusTooltipBus.hoverHide(scope)}
      >
        {Array.from({ length: count }, (_, i) => {
          const isFilled = i < filledCount
          const cellKey = `${scope}${i}`
          const isPinned = pinnedKey === cellKey
          const cellColor = isFilled ? color : 'var(--p-empty, var(--m-subtle-2))'
          return (
            <span
              key={i}
              role="button"
              tabIndex={0}
              aria-label={lang === 'en' ? `${label} ${valueText} slot ${i + 1}` : tr('{0} {1} 第 {2} 格', '{0} {1} · Segment {2}', label, valueText, i + 1)}
              className="status-cell"
              data-status-cell="seg"
              data-status-interactive="true"
              data-cell-index={i}
              data-filled={isFilled ? 'true' : 'false'}
              data-pinned={isPinned ? 'true' : 'false'}
              style={{ ['--cell-color' as any]: cellColor }}
              onMouseEnter={(e) => statusTooltipBus.hoverShow(cellKey, e.currentTarget, buildPayload(i))}
              onFocus={(e) => statusTooltipBus.hoverShow(cellKey, e.currentTarget, buildPayload(i))}
              onBlur={() => statusTooltipBus.hoverHide(scope)}
              onClick={(e) => {
                e.stopPropagation()
                statusTooltipBus.togglePin(cellKey, e.currentTarget, buildPayload(i))
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault()
                  e.stopPropagation()
                  statusTooltipBus.togglePin(cellKey, e.currentTarget, buildPayload(i))
                }
              }}
            />
          )
        })}
      </div>
    )
  },
  (prev, next) =>
    prev.color === next.color &&
    prev.count === next.count &&
    prev.size === next.size &&
    prev.label === next.label &&
    prev.valueText === next.valueText &&
    prev.detailText === next.detailText &&
    prev.remainingMode === next.remainingMode &&
    prev.lang === next.lang &&
    Math.round(prev.pct * 10) === Math.round(next.pct * 10),
)

export interface LatencyBarsProps {
  name: string
  history: number[]
  historyTs?: number[]
  intervalSec?: number
  lossRate?: number
  size?: 'sm' | 'lg'
  slots?: number
  lang?: 'zh' | 'en'
}

function classifyLatency(
  v: number,
  lang: 'zh' | 'en' = 'zh',
): {
  color: string
  badge: string
  level: 'empty' | 'danger' | 'hot' | 'warn' | 'ok'
} {
  if (v === -2 || !Number.isFinite(v)) {
    return { color: 'var(--p-empty, var(--m-subtle-2))', badge: lang === 'en' ? 'No Data' : tr('暂无采样', 'No samples yet'), level: 'empty' }
  }
  if (v < 0) {
    return { color: 'var(--p-danger, var(--m-danger))', badge: lang === 'en' ? 'Timeout' : tr('超时丢包', 'Timeout or packet loss'), level: 'danger' }
  }
  if (v >= 260) {
    return { color: 'var(--p-hot, var(--m-rose))', badge: lang === 'en' ? 'High' : tr('拥堵偏高', 'High congestion'), level: 'hot' }
  }
  if (v >= 150) {
    return { color: 'var(--p-warn, var(--m-amber))', badge: lang === 'en' ? 'Elevated' : tr('轻微波动', 'Slight fluctuation'), level: 'warn' }
  }
  if (v < 90) {
    return { color: 'var(--p-ok, var(--m-teal))', badge: lang === 'en' ? 'Excellent' : tr('极佳低延迟', 'Very low latency'), level: 'ok' }
  }
  return { color: 'var(--p-ok, var(--m-teal))', badge: lang === 'en' ? 'Good' : tr('稳定良好', 'Stable'), level: 'ok' }
}

function arraysEqualNum(a?: number[], b?: number[]): boolean {
  if (a === b) return true
  if (!a || !b || a.length !== b.length) return false
  for (let i = a.length - 1; i >= 0; i--) {
    if (a[i] !== b[i]) return false
  }
  return true
}

export const LatencyBars: React.FC<LatencyBarsProps> = React.memo(
  ({
    name,
    history,
    historyTs,
    intervalSec = 30,
    lossRate = 0,
    size = 'sm',
    slots = 28,
    lang = 'zh',
  }) => {
    const scope = `lat:${useId()}:`
    const stepSec = intervalSec > 0 ? intervalSec : 30
    const trimmedMs = history.length >= slots ? history.slice(-slots) : history
    const trimmedTs =
      historyTs && historyTs.length >= trimmedMs.length
        ? historyTs.slice(-trimmedMs.length)
        : []
    const padLen = Math.max(0, slots - trimmedMs.length)
    const paddedMs: number[] = [...Array(padLen).fill(-2), ...trimmedMs]
    const paddedTs: number[] = [...Array(padLen).fill(0), ...trimmedTs]

    // Outlier-resistant perceptual scaling for large Detail View bars
    const validVals = trimmedMs.filter((v) => v >= 0).sort((a, b) => a - b)
    const p90 = validVals.length > 0 ? validVals[Math.min(validVals.length - 1, Math.floor(validVals.length * 0.9))] : 200
    const scaleCeiling = Math.min(360, Math.max(180, p90 * 1.15))

    const pinnedKey = usePinnedKeyForScope(scope)

    const buildPayload = useCallback(
      (idx: number): StatusTooltipPayload => {
        const v = paddedMs[idx]
        let ts = paddedTs[idx]
        if ((!ts || ts <= 0) && v !== -2) {
          const stepsFromEnd = slots - 1 - idx
          ts = Math.floor(Date.now() / 1000) - stepsFromEnd * stepSec
        }
        const cls = classifyLatency(v, lang)
        const valText =
          v === -2
            ? lang === 'en'
              ? 'Awaiting sample'
              : tr('等待采样数据', 'Waiting for samples')
            : v < 0
              ? lang === 'en'
                ? 'Timeout / Loss (-1)'
                : tr('超时 / 丢包 (-1)', 'Timeout / packet loss (-1)')
              : `${v.toFixed(1)} ms`
        const timeDetail =
          ts > 0
            ? lang === 'en'
              ? `Sampled ${formatClock(ts)} (${formatRelativeAge(ts, 'en')})`
              : tr('检测时间 {0} ({1})', 'Checked {0} ({1})', formatClock(ts), formatRelativeAge(ts, 'zh'))
            : lang === 'en'
              ? 'No probe sample in this slot yet'
              : tr('该时间窗口尚未产生探针采样', 'No probe samples for this time range')

        return {
          title: name,
          badge: cls.badge,
          badgeColor: cls.level === 'empty' ? 'var(--p-muted, var(--m-muted))' : cls.color,
          value: valText,
          valueColor: cls.level === 'empty' ? 'var(--p-muted, var(--m-muted))' : cls.color,
          detail: timeDetail,
          metaLeft: lang === 'en' ? `Sample #${idx + 1} / ${slots}` : tr('采样点 #{0} / {1}', 'Sample #{0} / {1}', idx + 1, slots),
          metaRight: lang === 'en' ? `Loss ${lossRate.toFixed(1)}%` : tr('丢包率 {0}%', 'Packet loss {0}%', lossRate.toFixed(1)),
          swatchColor: cls.color,
        }
      },
      [paddedMs, paddedTs, slots, stepSec, name, lossRate, lang],
    )

    useEffect(() => {
      if (!pinnedKey) return
      const idx = Number(pinnedKey.slice(scope.length))
      if (Number.isInteger(idx) && idx >= 0 && idx < slots) {
        statusTooltipBus.refreshIfActive(pinnedKey, buildPayload(idx))
      }
    }, [pinnedKey, scope, slots, buildPayload])

    return (
      <div
        className="status-lat-track"
        data-size={size}
        data-bar-type="latency"
        style={{
          gridTemplateColumns: `repeat(${slots}, minmax(0, 1fr))`,
          height: size === 'lg' ? '44px' : undefined,
        }}
        onMouseLeave={() => statusTooltipBus.hoverHide(scope)}
      >
        {paddedMs.map((v, idx) => {
          const cls = classifyLatency(v, lang)
          const isFilled = v !== -2
          const cellKey = `${scope}${idx}`
          const isPinned = pinnedKey === cellKey
          let barH = '24px'
          if (size === 'lg') {
            if (v === -2) barH = '8px'
            else if (v < 0) barH = '34px'
            else {
              const frac = Math.min(1, Math.sqrt(Math.max(0, v) / scaleCeiling))
              barH = `${Math.round(10 + frac * 24)}px`
            }
          }
          return (
            <span
              key={idx}
              role="button"
              tabIndex={0}
              aria-label={
                lang === 'en'
                  ? `${name} sample ${idx + 1}: ${v === -2 ? 'no data' : v < 0 ? 'timeout' : `${v.toFixed(1)} ms`}`
                  : tr('{0} 采样 {1}: {2}', '{0} sample {1}: {2}', name, idx + 1, v === -2 ? tr('无数据', 'No data') : v < 0 ? tr('丢包', 'Packet loss') : `${v.toFixed(1)} ms`)
              }
              className="status-cell"
              data-status-cell="latency"
              data-status-interactive="true"
              data-cell-index={idx}
              data-filled={isFilled ? 'true' : 'false'}
              data-lat-level={cls.level}
              data-pinned={isPinned ? 'true' : 'false'}
              style={{
                ['--cell-color' as any]: cls.color,
                ['--cell-h' as any]: barH,
              }}
              onMouseEnter={(e) => statusTooltipBus.hoverShow(cellKey, e.currentTarget, buildPayload(idx))}
              onFocus={(e) => statusTooltipBus.hoverShow(cellKey, e.currentTarget, buildPayload(idx))}
              onBlur={() => statusTooltipBus.hoverHide(scope)}
              onClick={(e) => {
                e.stopPropagation()
                statusTooltipBus.togglePin(cellKey, e.currentTarget, buildPayload(idx))
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault()
                  e.stopPropagation()
                  statusTooltipBus.togglePin(cellKey, e.currentTarget, buildPayload(idx))
                }
              }}
            />
          )
        })}
      </div>
    )
  },
  (prev, next) =>
    prev.name === next.name &&
    prev.size === next.size &&
    prev.slots === next.slots &&
    prev.intervalSec === next.intervalSec &&
    prev.lossRate === next.lossRate &&
    prev.lang === next.lang &&
    arraysEqualNum(prev.history, next.history) &&
    arraysEqualNum(prev.historyTs, next.historyTs),
)

export interface SkinMeterBarProps {
  pct: number
  color: string
  label: string
  valueText: string
  detailText?: string
  size?: 'sm' | 'lg'
  markerPct?: number
  markerTitle?: string
}

export const SkinMeterBar: React.FC<SkinMeterBarProps> = React.memo(
  ({
    pct,
    color,
    label,
    valueText,
    detailText,
    size = 'sm',
    markerPct,
    markerTitle,
  }) => {
    const key = `meter:${useId()}`
    const clamped = Math.max(0, Math.min(100, Number.isFinite(pct) ? pct : 0))
    const pinnedKey = usePinnedKeyForScope(key)
    const isPinned = pinnedKey === key

    const buildPayload = useCallback(
      (): StatusTooltipPayload => ({
        title: label,
        badge: `${clamped.toFixed(1)}%`,
        badgeColor: color,
        value: valueText,
        valueColor: color,
        detail: detailText,
        metaLeft: markerTitle,
        swatchColor: color,
      }),
      [label, clamped, color, valueText, detailText, markerTitle],
    )

    useEffect(() => {
      if (isPinned) {
        statusTooltipBus.refreshIfActive(key, buildPayload())
      }
    }, [isPinned, key, buildPayload])

    return (
      <div
        role="button"
        tabIndex={0}
        className="skin-meter-track cursor-pointer"
        data-size={size}
        data-skin-meter="true"
        data-status-interactive="true"
        data-pinned={isPinned ? 'true' : 'false'}
        onMouseEnter={(e) => statusTooltipBus.hoverShow(key, e.currentTarget, buildPayload())}
        onMouseLeave={() => statusTooltipBus.hoverHide(key)}
        onFocus={(e) => statusTooltipBus.hoverShow(key, e.currentTarget, buildPayload())}
        onBlur={() => statusTooltipBus.hoverHide(key)}
        onClick={(e) => {
          e.stopPropagation()
          statusTooltipBus.togglePin(key, e.currentTarget, buildPayload())
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            e.stopPropagation()
            statusTooltipBus.togglePin(key, e.currentTarget, buildPayload())
          }
        }}
      >
        <div
          className="skin-meter-fill"
          style={{
            width: `${clamped}%`,
            backgroundColor: color,
          }}
        />
        {typeof markerPct === 'number' && markerPct > 0 && markerPct < 100 && (
          <div
            className="absolute top-0 bottom-0 w-0.5 pointer-events-none"
            style={{
              left: `${markerPct}%`,
              background: 'var(--m-text, var(--p-text))',
              opacity: 0.72,
            }}
          />
        )}
      </div>
    )
  },
)
