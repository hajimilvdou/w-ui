import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity,
  ArrowDownUp,
  CircleGauge,
  Globe,
  Languages,
  LayoutGrid,
  Lock,
  Megaphone,
  Moon,
  Rows2,
  Search,
  Server,
  Sun,
  Table2,
  X,
} from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { formatBytes, formatSpeed } from '@shared/format'
import { SkinPicker, SkinSvgFilters } from '@shared/SkinPicker'
import { SkinMeterBar, StatusTooltipHost, statusTooltipBus } from '@shared/StatusBlocks'
import {
  applyDocumentSkin,
  clearStoredSkinOverride,
  loadStoredSkin,
  normalizeSkinID,
  saveStoredSkin,
  SkinID,
  usePolarSpotlight,
} from '@shared/themes'
import { getMessages } from './i18n'
import { CompactTableView, RingGaugeView } from './ProbeViews'
import {
  ProbeLang,
  ProbeNode,
  ProbeSnapshot,
  ProbeSortKey,
  ProbeStatusFilter,
  ProbeViewMode,
} from './types'
import { WorldMapView } from './WorldMapView'
import { parseProbeNodeHash } from './probeHelpers'
import { ProbeNodeCard } from './ProbeNodeCard'
import { ProbeDetailView } from './ProbeDetailView'
import { createProbeFeedGuard } from './probeFeedGuard'

const VALID_VIEWS: ProbeViewMode[] = ['grid', 'wide', 'ring', 'table', 'map']

function normalizeView(v?: string): ProbeViewMode {
  if (v && (VALID_VIEWS as string[]).includes(v)) return v as ProbeViewMode
  return 'grid'
}

function normalizeLang(v?: string): ProbeLang {
  return v === 'en' ? 'en' : 'zh'
}

export const ProbeApp: React.FC = () => {
  const initialPref = useMemo(() => loadStoredSkin('probe', 'classic', true), [])
  const [skin, setSkin] = useState<SkinID>(initialPref.theme)
  const [dark, setDark] = useState<boolean>(initialPref.night)
  const [customized, setCustomized] = useState<boolean>(initialPref.customized)
  const [snap, setSnap] = useState<ProbeSnapshot | null>(null)

  // Visitor language & default view preference (follows admin defaults unless manually toggled)
  const [lang, setLang] = useState<ProbeLang>(() => {
    try {
      const saved = localStorage.getItem('probe_lang_override')
      if (saved === 'en' || saved === 'zh') return saved
    } catch {
      // ignore storage errors
    }
    return 'zh'
  })
  const [langCustomized, setLangCustomized] = useState<boolean>(() => {
    try {
      return !!localStorage.getItem('probe_lang_override')
    } catch {
      return false
    }
  })

  const [viewMode, setViewMode] = useState<ProbeViewMode>('grid')
  const [viewCustomized, setViewCustomized] = useState(false)

  // Filters & sorting
  const [group, setGroup] = useState('ALL')
  const [region, setRegion] = useState('ALL')
  const [statusFilter, setStatusFilter] = useState<ProbeStatusFilter>('all')
  const [searchQuery, setSearchQuery] = useState('')
  const [sortBy, setSortBy] = useState<ProbeSortKey>('default')
  const [sortCustomized, setSortCustomized] = useState(false)
  const [detailNodeId, setDetailNodeId] = useState<number | null>(() => parseProbeNodeHash())

  const openNodeDetail = useCallback((id: number | null) => {
    setDetailNodeId(id)
    try {
      const targetHash = id !== null ? `#node-${id}` : ''
      if (window.location.hash !== targetHash) {
        const base = `${window.location.pathname}${window.location.search}`
        window.history.pushState(null, '', targetHash ? `${base}${targetHash}` : base)
      }
    } catch {
      // ignore history errors
    }
  }, [])

  useEffect(() => {
    const syncHash = () => setDetailNodeId(parseProbeNodeHash())
    window.addEventListener('hashchange', syncHash)
    window.addEventListener('popstate', syncHash)
    return () => {
      window.removeEventListener('hashchange', syncHash)
      window.removeEventListener('popstate', syncHash)
    }
  }, [])
  const [dismissedAnn, setDismissedAnn] = useState<string>(() => {
    try {
      return sessionStorage.getItem('probe_dismissed_ann') || ''
    } catch {
      return ''
    }
  })

  // Optional probe password gate state
  const [authLocked, setAuthLocked] = useState(false)
  const [lockTitle, setLockTitle] = useState('Server Monitor')
  const [lockPassword, setLockPassword] = useState('')
  const [lockError, setLockError] = useState(false)
  const [unlocking, setUnlocking] = useState(false)
  const [authGeneration, setAuthGeneration] = useState(0)

  const customizedRef = useRef(customized)
  customizedRef.current = customized
  const langCustomizedRef = useRef(langCustomized)
  langCustomizedRef.current = langCustomized

  const groupNavRef = useRef<HTMLDivElement | null>(null)
  const [gooeyRect, setGooeyRect] = useState<{ left: number; width: number }>({ left: 4, width: 0 })

  const msg = useMemo(() => getMessages(lang), [lang])

  usePolarSpotlight(skin === 'polar-glass')

  useEffect(() => {
    applyDocumentSkin(skin, dark)
  }, [skin, dark])

  // Apply custom favicon_url when configured in admin probe settings.
  useEffect(() => {
    const url = snap?.favicon_url?.trim()
    if (!url) return
    let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (!link) {
      link = document.createElement('link')
      link.rel = 'icon'
      document.head.appendChild(link)
    }
    link.href = url
  }, [snap?.favicon_url])

  // Sync admin-selected built-in theme, default view, default sort, and default language unless overridden by visitor.
  useEffect(() => {
    if (!snap) return
    if (!customized) {
      if (snap.builtin_theme) setSkin(normalizeSkinID(snap.builtin_theme))
      if (typeof snap.builtin_night === 'boolean') setDark(snap.builtin_night)
    }
    if (!viewCustomized && snap.default_view) {
      setViewMode(normalizeView(snap.default_view))
    }
    if (!langCustomized && snap.default_lang) {
      setLang(normalizeLang(snap.default_lang))
    }
    if (!sortCustomized && snap.default_sort) {
      const validSorts: ProbeSortKey[] = ['default', 'cpu', 'mem', 'speed', 'traffic']
      if ((validSorts as string[]).includes(snap.default_sort)) {
        setSortBy(snap.default_sort as ProbeSortKey)
      }
    }
  }, [
    snap?.builtin_theme,
    snap?.builtin_night,
    snap?.default_view,
    snap?.default_lang,
    snap?.default_sort,
    customized,
    viewCustomized,
    langCustomized,
    sortCustomized,
  ])

  const onSelectSkin = (id: SkinID) => {
    setSkin(id)
    setCustomized(true)
    customizedRef.current = true
    saveStoredSkin('probe', id, dark, true)
  }

  const onToggleNight = () => {
    const next = !dark
    setDark(next)
    setCustomized(true)
    customizedRef.current = true
    saveStoredSkin('probe', skin, next, true)
  }

  const onResetDefault = () => {
    clearStoredSkinOverride('probe')
    setCustomized(false)
    customizedRef.current = false
    if (snap?.builtin_theme) setSkin(normalizeSkinID(snap.builtin_theme))
    else setSkin('classic')
    if (typeof snap?.builtin_night === 'boolean') setDark(snap.builtin_night)
    else setDark(true)
  }

  const onToggleLang = () => {
    const next: ProbeLang = lang === 'zh' ? 'en' : 'zh'
    setLang(next)
    setLangCustomized(true)
    langCustomizedRef.current = true
    try {
      localStorage.setItem('probe_lang_override', next)
    } catch {
      // ignore
    }
  }

  const onSelectView = (m: ProbeViewMode) => {
    setViewMode(m)
    setViewCustomized(true)
  }

  const cycleSort = () => {
    const order: ProbeSortKey[] = ['default', 'cpu', 'mem', 'speed', 'traffic']
    const idx = order.indexOf(sortBy)
    setSortBy(order[(idx + 1) % order.length])
    setSortCustomized(true)
  }

  const sortLabel = useMemo(() => {
    switch (sortBy) {
      case 'cpu':
        return msg.sortCpu
      case 'mem':
        return msg.sortMem
      case 'speed':
        return msg.sortSpeed
      case 'traffic':
        return msg.sortTraffic
      default:
        return msg.sortDefault
    }
  }, [sortBy, msg])

  // Initial auth check + snapshot load + WebSocket live feed
  useEffect(() => {
    const guard = createProbeFeedGuard()
    const authCheckAbort = new AbortController()
    let locked = false
    let ws: WebSocket | null = null
    let timer: number | undefined

    const stopWS = () => {
      if (timer) {
        window.clearTimeout(timer)
        timer = undefined
      }
      if (ws) {
        const prev = ws
        ws = null
        prev.onclose = null
        prev.close()
      }
    }

    const connectWS = () => {
      if (!guard.isActive() || locked || ws) return
      const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
      const sock = new WebSocket(`${proto}//${window.location.host}/ws/probe`)
      ws = sock
      sock.onmessage = (ev) => {
        try {
          const data: ProbeSnapshot = JSON.parse(ev.data)
          if (guard.markWebSocketSnapshot()) {
            locked = false
            setAuthLocked(false)
            setSnap(data)
            if (data.site_title) document.title = data.site_title
          }
        } catch {
          // ignore malformed frame
        }
      }
      sock.onclose = async () => {
        if (ws === sock) ws = null
        if (!guard.isActive() || locked) return
        // Verify whether the close was caused by password lock / 401 to avoid reconnect storms
        try {
          const stRes = await fetch('/api/probe/auth-status', {
            cache: 'no-store',
            signal: authCheckAbort.signal,
          })
          if (stRes.ok && guard.canApplyAuthStatus(authCheckAbort.signal)) {
            const st = await stRes.json()
            if (!guard.canApplyAuthStatus(authCheckAbort.signal)) return
            if (st.auth_required && !st.authed) {
              locked = true
              setAuthLocked(true)
              stopWS()
              return
            }
          }
        } catch {
          // transient offline, fall through to reconnect timer
        }
        if (guard.isActive() && !locked && !ws && !timer) {
          timer = window.setTimeout(() => {
            timer = undefined
            connectWS()
          }, 3500)
        }
      }
    }

    const loadInitial = async () => {
      const token = guard.beginHttpFetch()
      if (!token) return false
      try {
        const stRes = await fetch('/api/probe/auth-status', {
          cache: 'no-store',
          signal: token.signal,
        })
        if (stRes.ok && guard.canApplyAuthStatus(token.signal)) {
          const st = await stRes.json()
          if (!guard.canApplyAuthStatus(token.signal)) return false
          if (st.site_title) {
            setLockTitle(st.site_title)
            document.title = st.site_title
          }
          if (!customizedRef.current) {
            if (st.builtin_theme) setSkin(normalizeSkinID(st.builtin_theme))
            if (typeof st.builtin_night === 'boolean') setDark(st.builtin_night)
          }
          if (!langCustomizedRef.current && st.default_lang) setLang(normalizeLang(st.default_lang))
          if (st.auth_required && !st.authed) {
            locked = true
            setAuthLocked(true)
            stopWS()
            return false
          }
        }
        if (!guard.canApplyAuthStatus(token.signal)) return false
        const res = await fetch('/api/probe/snapshot', {
          cache: 'no-store',
          signal: token.signal,
        })
        if (res.status === 401 && guard.canApplyAuthStatus(token.signal)) {
          locked = true
          setAuthLocked(true)
          stopWS()
          return false
        }
        if (res.ok && guard.canApplyHttpSnapshot(token)) {
          const data: ProbeSnapshot = await res.json()
          if (!guard.canApplyHttpSnapshot(token)) return false
          locked = false
          setAuthLocked(false)
          setSnap(data)
          if (data.site_title) document.title = data.site_title
          if (!ws && !timer) connectWS()
          return true
        }
      } catch {
        // retry via poll
      } finally {
        guard.finishHttpFetch(token)
      }
      return false
    }

    loadInitial()
    const poll = window.setInterval(() => {
      if (locked) return
      if (document.visibilityState === 'hidden') return
      if (ws && ws.readyState === WebSocket.OPEN) return
      if (guard.isInflight()) return
      loadInitial()
    }, 15000)

    return () => {
      authCheckAbort.abort()
      guard.dispose()
      window.clearInterval(poll)
      stopWS()
    }
  }, [authGeneration])

  const handleUnauthorized = useCallback(() => setAuthLocked(true), [])

  const submitUnlock = useCallback(
    async (e: React.FormEvent) => {
      e.preventDefault()
      if (!lockPassword.trim()) return
      setUnlocking(true)
      setLockError(false)
      try {
        const res = await fetch('/api/probe/auth', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ password: lockPassword }),
        })
        if (res.ok) {
          setLockPassword('')
          setAuthLocked(false)
          setAuthGeneration((g) => g + 1)
        } else {
          setLockError(true)
        }
      } catch {
        setLockError(true)
      } finally {
        setUnlocking(false)
      }
    },
    [lockPassword],
  )

  const nodes = snap?.nodes || []

  const detailNode = useMemo(
    () => (detailNodeId === null ? null : nodes.find((n) => n.id === detailNodeId) || null),
    [nodes, detailNodeId],
  )

  useEffect(() => {
    statusTooltipBus.dismiss()
  }, [detailNodeId, viewMode])

  useEffect(() => {
    if (detailNodeId === null) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        statusTooltipBus.dismiss()
        openNodeDetail(null)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [detailNodeId])

  const groups = useMemo(() => {
    const s = new Set<string>()
    nodes.forEach((n) => s.add(n.group_name || 'Default'))
    return ['ALL', ...Array.from(s)]
  }, [nodes])

  useEffect(() => {
    if (group !== 'ALL' && nodes.length > 0 && !groups.includes(group)) {
      setGroup('ALL')
    }
  }, [group, groups, nodes.length])

  useEffect(() => {
    if (skin !== 'liquid-latte') return
    const nav = groupNavRef.current
    if (!nav) return
    const activeBtn = nav.querySelector('[data-group-active="true"]') as HTMLElement | null
    if (!activeBtn) return
    setGooeyRect({ left: activeBtn.offsetLeft, width: activeBtn.offsetWidth })
  }, [group, groups, skin, detailNodeId])

  const regionCounts = useMemo(() => {
    const m = new Map<string, number>()
    nodes.forEach((n) => {
      const r = (n.region_code || 'AUTO').toUpperCase()
      m.set(r, (m.get(r) || 0) + 1)
    })
    return Array.from(m.entries())
  }, [nodes])

  useEffect(() => {
    if (region !== 'ALL' && nodes.length > 0 && !regionCounts.some(([code]) => code === region)) {
      setRegion('ALL')
    }
  }, [region, regionCounts, nodes.length])

  const filtered = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    const list = nodes.filter((n) => {
      if (group !== 'ALL' && (n.group_name || 'Default') !== group) return false
      if (region !== 'ALL' && (n.region_code || 'AUTO').toUpperCase() !== region) return false
      if (statusFilter === 'online' && !n.online) return false
      if (statusFilter === 'offline' && n.online) return false
      if (q) {
        const hay = [
          n.alias,
          n.group_name,
          n.region_code,
          n.os || '',
          n.cpu_model || '',
          ...(n.tags || []),
        ]
          .join(' ')
          .toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
    if (sortBy === 'cpu') return [...list].sort((a, b) => b.cpu_percent - a.cpu_percent)
    if (sortBy === 'mem') {
      return [...list].sort(
        (a, b) =>
          (b.mem_total > 0 ? b.mem_used / b.mem_total : 0) - (a.mem_total > 0 ? a.mem_used / a.mem_total : 0),
      )
    }
    if (sortBy === 'speed') return [...list].sort((a, b) => b.net_up_bps + b.net_down_bps - (a.net_up_bps + a.net_down_bps))
    if (sortBy === 'traffic') return [...list].sort((a, b) => b.monthly_used_bytes - a.monthly_used_bytes)
    return list
  }, [nodes, group, region, statusFilter, searchQuery, sortBy])

  const totalSpeed = (snap?.total_up_bps || 0) + (snap?.total_down_bps || 0)
  const showTraffic = snap?.show_traffic !== false
  const totalTransfer = (snap?.total_out_bytes || 0) + (snap?.total_in_bytes || 0)
  const summaryColumns = showTraffic && snap?.billing_visible ? 'lg:grid-cols-4' : showTraffic || snap?.billing_visible ? 'lg:grid-cols-3' : 'lg:grid-cols-2'
  const onlinePct = snap && snap.total_count > 0 ? (snap.online_count / snap.total_count) * 100 : 0
  const offlineCount = Math.max(0, (snap?.total_count ?? 0) - (snap?.online_count ?? 0))
  const classicClass = skin === 'classic' ? (dark ? 'probe-dark' : 'probe-light') : ''

  const showAnnouncement = !!snap?.announcement && snap.announcement !== dismissedAnn

  const dismissAnnouncement = () => {
    if (!snap?.announcement) return
    setDismissedAnn(snap.announcement)
    try {
      sessionStorage.setItem('probe_dismissed_ann', snap.announcement)
    } catch {
      // ignore
    }
  }

  /* ==================== OPTIONAL PASSWORD GATE SCREEN ==================== */
  if (authLocked) {
    return (
      <div
        className={`${classicClass} p-app min-h-screen flex items-center justify-center p-4`}
        data-panel-theme={skin}
        data-night={dark ? 'true' : 'false'}
      >
        <SkinSvgFilters />
        <form onSubmit={submitUnlock} className="p-card w-full max-w-md p-6 sm:p-7 space-y-5 text-xs" data-probe-lock="true">
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-2.5">
              <div
                className="w-9 h-9 rounded-xl flex items-center justify-center p-subtle"
                style={{ color: 'var(--p-accent)' }}
              >
                <Lock size={17} />
              </div>
              <div>
                <h1 className="text-base font-bold m-0">{lockTitle}</h1>
                <div className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
                  {msg.lockTitle}
                </div>
              </div>
            </div>
            <button
              type="button"
              onClick={onToggleNight}
              className="p-btn w-8 h-8 rounded-full flex items-center justify-center cursor-pointer"
            >
              {dark ? <Sun size={14} /> : <Moon size={14} />}
            </button>
          </div>

          <p className="m-0 leading-relaxed" style={{ color: 'var(--p-muted)' }}>
            {msg.lockSubtitle}
          </p>

          <div className="space-y-2.5">
            <input
              type="password"
              value={lockPassword}
              onChange={(e) => setLockPassword(e.target.value)}
              placeholder={msg.lockPlaceholder}
              autoFocus
              className="p-search-input w-full px-3.5 py-2.5 rounded-xl text-sm"
            />
            {lockError && (
              <div className="text-[11.5px] font-medium" style={{ color: 'var(--p-danger)' }}>
                {msg.lockError}
              </div>
            )}
          </div>

          <button
            type="submit"
            disabled={unlocking}
            className="w-full py-2.5 rounded-xl font-semibold text-sm p-pill-active cursor-pointer disabled:opacity-60"
          >
            {msg.lockSubmit}
          </button>
        </form>
      </div>
    )
  }

  return (
    <div
      className={`${classicClass} p-app min-h-screen`}
      data-panel-theme={skin}
      data-night={dark ? 'true' : 'false'}
    >
      <SkinSvgFilters />
      <StatusTooltipHost />
      <div className="max-w-[1600px] mx-auto px-4 sm:px-6 pt-5 pb-24 md:pb-6 space-y-4">
        {/* Header Bar */}
        <header className="p-card skin-header-card px-4 sm:px-5 py-3 flex items-center justify-between gap-3 relative z-30">
          <div className="flex items-center gap-2.5 min-w-0">
            <span
              className="w-2.5 h-2.5 rounded-full shrink-0"
              style={{ backgroundColor: 'var(--p-ok)' }}
              aria-hidden="true"
            />
            <button
              type="button"
              onClick={() => openNodeDetail(null)}
              className="text-left min-w-0 cursor-pointer bg-transparent border-0 p-0"
            >
              <div className="flex items-baseline gap-2.5 min-w-0 flex-wrap">
                <h1 className="text-lg font-bold tracking-tight truncate m-0">{snap?.site_title || 'Server Monitor'}</h1>
                {snap?.subtitle && (
                  <span className="text-xs truncate hidden sm:inline" style={{ color: 'var(--p-muted)' }}>
                    {snap.subtitle}
                  </span>
                )}
              </div>
            </button>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              data-lang-toggle="true"
              onClick={onToggleLang}
              className="p-btn h-8 px-2.5 rounded-full inline-flex items-center gap-1 text-[11.5px] font-medium cursor-pointer"
              title={lang === 'zh' ? 'Switch to English' : '切换为中文'}
            >
              <Languages size={13} />
              <span>{lang === 'zh' ? 'EN' : '中文'}</span>
            </button>
            <SkinPicker
              theme={skin}
              night={dark}
              onSelectTheme={onSelectSkin}
              onToggleNight={onToggleNight}
              variant="probe"
              showResetDefault={customized}
              onResetDefault={onResetDefault}
            />
            <button
              type="button"
              onClick={onToggleNight}
              data-night-toggle="true"
              className="p-btn w-8 h-8 rounded-full flex items-center justify-center cursor-pointer"
              aria-label="Toggle theme brightness"
              title={dark ? 'Light Mode' : 'Dark Mode'}
            >
              {dark ? <Sun size={15} /> : <Moon size={15} />}
            </button>
          </div>
        </header>

        {/* Optional Announcement Banner */}
        {showAnnouncement && (
          <div
            className="p-card px-4 py-2.5 flex items-center justify-between gap-3 text-xs"
            data-probe-announcement="true"
            style={{ borderColor: `color-mix(in srgb, var(--p-accent) 40%, var(--p-border))` }}
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <Megaphone size={14} className="shrink-0" style={{ color: 'var(--p-accent)' }} />
              <span className="truncate font-medium">{snap?.announcement}</span>
            </div>
            <button
              type="button"
              onClick={dismissAnnouncement}
              className="p-1 rounded-lg hover:opacity-80 cursor-pointer shrink-0 bg-transparent border-0"
              style={{ color: 'var(--p-muted)' }}
              aria-label="Dismiss announcement"
            >
              <X size={13} />
            </button>
          </div>
        )}

        {/* ==================== FULL-PAGE NODE DETAIL VIEW ("节点详情大页") ==================== */}
        {detailNode ? (
          <ProbeDetailView
            node={detailNode}
            allNodes={nodes}
            billingVisible={!!snap?.billing_visible}
            showTraffic={showTraffic}
            showExpire={snap?.show_expire !== false}
            showCarriers={snap?.show_carriers !== false}
            showSpecs={snap?.show_specs !== false}
            showIpFlags={snap?.show_ip_flags !== false}
            showRemaining={snap?.show_remaining_value !== false}
            lang={lang}
            msg={msg}
            onUnauthorized={handleUnauthorized}
            onBack={() => openNodeDetail(null)}
            onSelectNode={(id) => openNodeDetail(id)}
          />
        ) : (
          <>
            {/* Top KPI Summary Cards */}
            <section
              className={`grid grid-cols-1 sm:grid-cols-2 ${summaryColumns} gap-3.5 text-xs`}
            >
              <div className="p-card p-4 space-y-2.5">
                <div className="flex items-center justify-between" style={{ color: 'var(--p-muted)' }}>
                  <span>{msg.onlineNodes}</span>
                  <span className="font-mono font-semibold" style={{ color: 'var(--p-ok)' }}>
                    {onlinePct.toFixed(0)}%
                  </span>
                </div>
                <div className="p-kpi-num text-2xl font-bold font-mono">
                  {snap?.online_count ?? 0}{' '}
                  <span className="text-xs font-normal font-sans" style={{ color: 'var(--p-muted)' }}>
                    / {snap?.total_count ?? 0}
                  </span>
                </div>
                <SkinMeterBar
                  pct={onlinePct}
                  color="var(--p-ok)"
                  label={msg.clusterHealth}
                  valueText={`${snap?.online_count ?? 0} / ${snap?.total_count ?? 0}`}
                  detailText={`${onlinePct.toFixed(1)}%`}
                />
              </div>

              <div className="p-card p-4 space-y-1.5">
                <div style={{ color: 'var(--p-muted)' }}>{msg.liveBandwidth}</div>
                <div className="p-kpi-num text-2xl font-bold font-mono" style={{ color: 'var(--p-warn)' }}>
                  {formatSpeed(totalSpeed)}
                </div>
                <div className="flex items-center justify-between font-mono">
                  <span style={{ color: 'var(--p-muted)' }}>
                    ↑ {formatSpeed(snap?.total_up_bps)} · ↓ {formatSpeed(snap?.total_down_bps)}
                  </span>
                  <span style={{ color: 'var(--p-ok)' }}>{totalSpeed > 1024 * 1024 ? msg.busy : msg.idle}</span>
                </div>
              </div>

              {showTraffic && (
                <div className="p-card p-4 space-y-1.5">
                  <div style={{ color: 'var(--p-muted)' }}>{msg.totalTransfer}</div>
                  <div className="p-kpi-num text-2xl font-bold font-mono">{formatBytes(totalTransfer)}</div>
                  <div className="flex items-center justify-between font-mono">
                    <span style={{ color: 'var(--p-muted)' }}>
                      ↑ {formatBytes(snap?.total_out_bytes)} · ↓ {formatBytes(snap?.total_in_bytes)}
                    </span>
                    <span style={{ color: 'var(--p-info)' }}>{msg.normal}</span>
                  </div>
                </div>
              )}

              {snap?.billing_visible && (() => {
                const sym = snap.asset_symbol || '¥'
                const period = snap.asset_period || 'monthly'
                const mVal = snap.total_monthly_asset ?? snap.total_asset_cny ?? 0
                const yVal = snap.total_yearly_asset ?? mVal * 12
                const rVal = snap.total_remaining_value ?? 0
                const primaryVal = period === 'yearly' ? yVal : period === 'remaining' ? rVal : mVal
                const periodLabel =
                  period === 'yearly' ? msg.yearlyConv : period === 'remaining' ? msg.remainingValTotal : msg.monthlyConv
                const subText =
                  period === 'remaining'
                    ? `${msg.monthlyConv} ${sym}${mVal.toFixed(2)}`
                    : snap.show_remaining_value !== false && rVal > 0
                      ? `${msg.remainingValShort} ${sym}${rVal.toFixed(2)}`
                      : msg.liveFx
                return (
                  <div className="p-card p-4 space-y-1.5" data-probe-asset-kpi="true">
                    <div style={{ color: 'var(--p-muted)' }}>{msg.assetOverview}</div>
                    <div className="p-kpi-num text-2xl font-bold font-mono">
                      {sym} {primaryVal.toFixed(2)}
                    </div>
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono truncate" style={{ color: 'var(--p-muted)' }}>
                        {subText}
                      </span>
                      <span className="shrink-0" style={{ color: 'var(--p-ok)' }}>
                        {periodLabel}
                      </span>
                    </div>
                  </div>
                )
              })()}
            </section>

            {/* Primary Controls Row: Group Tabs + 5-View Switcher + Sort */}
            <div className="flex flex-wrap items-center justify-between gap-2.5 text-xs">
              <div
                ref={groupNavRef}
                className={`p-card inline-flex flex-wrap p-1.5 gap-1.5 relative ${skin === 'liquid-latte' ? 'skin-nav-has-gooey' : ''}`}
              >
                {skin === 'liquid-latte' && gooeyRect.width > 0 && (
                  <div className="skin-gooey-layer" aria-hidden="true">
                    <div
                      className="skin-gooey-trail"
                      style={{ transform: `translateX(${gooeyRect.left}px)`, width: `${gooeyRect.width}px` }}
                    />
                    <div
                      className="skin-gooey-pill"
                      style={{ transform: `translateX(${gooeyRect.left}px)`, width: `${gooeyRect.width}px` }}
                    />
                  </div>
                )}
                {groups.map((g) => {
                  const isAct = group === g
                  return (
                    <button
                      key={g}
                      type="button"
                      data-group-active={isAct ? 'true' : undefined}
                      onClick={() => setGroup(g)}
                      className={`relative z-10 px-3.5 py-1 cursor-pointer font-medium p-pill ${
                        isAct ? 'p-pill-active skin-nav-active' : ''
                      }`}
                    >
                      {g === 'ALL' ? msg.all : g}
                    </button>
                  )
                })}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {/* 5-View Selector: Grid / Wide / Ring / Table / Map (desktop; mobile uses PWA Bottom Dock) */}
                <div className="p-card hidden md:inline-flex flex-wrap p-1 gap-1" role="group" aria-label="View mode">
                  {(
                    [
                      { id: 'grid', label: msg.viewGrid, icon: <LayoutGrid size={13} /> },
                      { id: 'wide', label: msg.viewWide, icon: <Rows2 size={13} /> },
                      { id: 'ring', label: msg.viewRing, icon: <CircleGauge size={13} /> },
                      { id: 'table', label: msg.viewTable, icon: <Table2 size={13} /> },
                      { id: 'map', label: msg.viewMap, icon: <Globe size={13} /> },
                    ] as { id: ProbeViewMode; label: string; icon: React.ReactNode }[]
                  ).map((item) => (
                    <button
                      key={item.id}
                      type="button"
                      data-layout-mode={item.id}
                      onClick={() => onSelectView(item.id)}
                      className={`px-2.5 py-1 flex items-center gap-1 cursor-pointer font-medium p-pill ${
                        viewMode === item.id ? 'p-pill-active' : ''
                      }`}
                    >
                      {item.icon}
                      <span>{item.label}</span>
                    </button>
                  ))}
                </div>

                <button
                  type="button"
                  data-sort-toggle="true"
                  onClick={cycleSort}
                  className="p-btn px-3 py-1.5 flex items-center gap-1.5 cursor-pointer font-medium"
                >
                  <ArrowDownUp size={13} />
                  <span>{sortLabel}</span>
                </button>
              </div>
            </div>

            {/* Search + Status Filter + Region Filter Strip */}
            <div className="p-card px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => setRegion('ALL')}
                  className={`px-2.5 py-1 cursor-pointer font-medium border p-pill ${
                    region === 'ALL' ? 'p-pill-active' : ''
                  }`}
                  style={region === 'ALL' ? { borderColor: 'transparent' } : { borderColor: 'var(--p-border)' }}
                >
                  {msg.all} {nodes.length}
                </button>
                {regionCounts.map(([code, cnt]) => {
                  const isAct = region === code
                  return (
                    <button
                      key={code}
                      type="button"
                      onClick={() => setRegion(code)}
                      className={`px-2.5 py-1 cursor-pointer font-medium flex items-center gap-1.5 border p-pill ${
                        isAct ? 'p-pill-active' : ''
                      }`}
                      style={isAct ? { borderColor: 'transparent' } : { borderColor: 'var(--p-border)' }}
                    >
                      <RegionFlag code={code} />
                      <span>{code}</span>
                      <span className="opacity-75">{cnt}</span>
                    </button>
                  )
                })}
              </div>

              <div className="flex flex-wrap items-center gap-2 ml-auto">
                {/* Online / Offline Quick Filter */}
                <div className="inline-flex p-0.5 rounded-full p-subtle border" style={{ borderColor: 'var(--p-border)' }}>
                  {(
                    [
                      { id: 'all', label: msg.all },
                      { id: 'online', label: `${msg.online} ${snap?.online_count ?? 0}` },
                      { id: 'offline', label: `${msg.offline} ${offlineCount}` },
                    ] as { id: ProbeStatusFilter; label: string }[]
                  ).map((sf) => (
                    <button
                      key={sf.id}
                      type="button"
                      data-status-filter={sf.id}
                      onClick={() => setStatusFilter(sf.id)}
                      className={`px-2.5 py-0.5 cursor-pointer font-medium p-pill text-[11px] ${
                        statusFilter === sf.id ? 'p-pill-active' : ''
                      }`}
                    >
                      {sf.label}
                    </button>
                  ))}
                </div>

                {/* Live Search Input */}
                <div className="relative flex items-center">
                  <Search size={13} className="absolute left-2.5 pointer-events-none" style={{ color: 'var(--p-muted)' }} />
                  <input
                    type="text"
                    data-probe-search="true"
                    value={searchQuery}
                    onChange={(e) => setSearchQuery(e.target.value)}
                    placeholder={msg.searchPlaceholder}
                    className="p-search-input pl-7 pr-6 py-1 rounded-full text-xs w-48 sm:w-56"
                  />
                  {searchQuery && (
                    <button
                      type="button"
                      onClick={() => setSearchQuery('')}
                      className="absolute right-2 bg-transparent border-0 p-0 cursor-pointer"
                      style={{ color: 'var(--p-muted)' }}
                      aria-label="Clear search"
                    >
                      <X size={12} />
                    </button>
                  )}
                </div>
              </div>
            </div>

            {/* Active View Body */}
            {filtered.length === 0 ? (
              <div className="p-card p-12 text-center text-xs space-y-2" style={{ color: 'var(--p-muted)' }}>
                <Server size={24} className="mx-auto opacity-50" />
                <div>{msg.noNodes}</div>
              </div>
            ) : viewMode === 'map' ? (
              <WorldMapView nodes={filtered} showTraffic={showTraffic} lang={lang} msg={msg} onSelectNode={(id) => openNodeDetail(id)} />
            ) : viewMode === 'table' ? (
              <CompactTableView
                nodes={filtered}
                billingVisible={!!snap?.billing_visible}
                showTraffic={showTraffic}
                showExpire={snap?.show_expire !== false}
                showRemaining={snap?.show_remaining_value !== false}
                showSpecs={snap?.show_specs !== false}
                showIpFlags={snap?.show_ip_flags !== false}
                msg={msg}
                onSelectNode={(id) => openNodeDetail(id)}
              />
            ) : viewMode === 'ring' ? (
              <RingGaugeView
                nodes={filtered}
                billingVisible={!!snap?.billing_visible}
                showTraffic={showTraffic}
                showExpire={snap?.show_expire !== false}
                showRemaining={snap?.show_remaining_value !== false}
                showSpecs={snap?.show_specs !== false}
                showIpFlags={snap?.show_ip_flags !== false}
                msg={msg}
                onSelectNode={(id) => openNodeDetail(id)}
              />
            ) : (
              /* Grid / Wide Cards View */
              <section
                data-probe-view={viewMode}
                className={`grid gap-3.5 text-xs ${
                  viewMode === 'wide' ? 'grid-cols-1 lg:grid-cols-2' : 'grid-cols-1 md:grid-cols-2 xl:grid-cols-4'
                }`}
              >
                {filtered.map((n) => (
                  <ProbeNodeCard
                    key={n.id}
                    node={n}
                    isWide={viewMode === 'wide'}
                    billingVisible={!!snap?.billing_visible}
                    showTraffic={showTraffic}
                    showExpire={snap?.show_expire !== false}
                    showCarriers={snap?.show_carriers !== false}
                    showSpecs={snap?.show_specs !== false}
                    showIpFlags={snap?.show_ip_flags !== false}
                    showRemaining={snap?.show_remaining_value !== false}
                    lang={lang}
                    msg={msg}
                    onSelectNode={openNodeDetail}
                  />
                ))}
              </section>
            )}
          </>
        )}

        {/* Optional Custom Site Footer */}
        {snap?.footer_text && (
          <footer
            data-probe-footer="true"
            className="text-center text-[11.5px] pt-2 pb-1 opacity-80"
            style={{ color: 'var(--p-muted)' }}
          >
            {snap.footer_text}
          </footer>
        )}
      </div>

      {/* PWA Mobile Bottom Quick-Switch Dock */}
      {!detailNode && (
        <nav
          data-mobile-dock="true"
          aria-label="Mobile view switcher"
          className="md:hidden fixed bottom-3 left-3 right-3 z-40 p-card skin-header-card px-2 py-1.5 flex items-center justify-around gap-1 text-[11px] shadow-lg"
        >
          {(
            [
              { id: 'grid', label: msg.viewGrid, icon: <LayoutGrid size={14} /> },
              { id: 'ring', label: msg.viewRing, icon: <CircleGauge size={14} /> },
              { id: 'table', label: msg.viewTable, icon: <Table2 size={14} /> },
              { id: 'map', label: msg.viewMap, icon: <Globe size={14} /> },
            ] as { id: ProbeViewMode; label: string; icon: React.ReactNode }[]
          ).map((item) => {
            const active = viewMode === item.id || (item.id === 'grid' && viewMode === 'wide')
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => onSelectView(item.id)}
                className={`flex-1 py-1.5 px-2 rounded-full flex items-center justify-center gap-1.5 font-medium cursor-pointer p-pill ${
                  active ? 'p-pill-active' : ''
                }`}
              >
                {item.icon}
                <span>{item.label}</span>
              </button>
            )
          })}
        </nav>
      )}
    </div>
  )
}

