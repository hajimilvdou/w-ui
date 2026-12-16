import { tr } from '../shared/language.ts'
import { LanguageButton } from '@shared/LanguageButton'
import { canVisit, fullAccess, hasFullBusiness, readOnlyPage } from './permissions'
import { ReadOnlyPage } from './pages/ReadOnlyPage'
import { AccessContext, OwnerContext } from './adminRole'
import React, { Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowRight,
  LogOut,
  Moon,
  Search,
  Sun,
  X,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { DroolCatIcon, SmilingCatLogo } from '@shared/CatArt'
import { CatgirlAvatar } from '@shared/CatgirlGuide'
import { ConfirmProvider } from '@shared/ConfirmDialog'
import { DashboardSkeleton } from '@shared/PageSkeleton'
import { SkinPicker, SkinSvgFilters } from '@shared/SkinPicker'
import { StatusTooltipHost } from '@shared/StatusBlocks'
import { clearSwrCache, fetchSwr, prefetchSwr } from '@shared/swrCache'
import { ToastStack, useToastStack } from '@shared/ToastStack'
import {
  applyDocumentSkin,
  loadStoredSkin,
  normalizeSkinID,
  saveStoredSkin,
  SkinID,
  usePolarSpotlight,
} from '@shared/themes'
import { AdminAuthStatus, InboundModel } from './types'
import { externalSummaryURL } from './pages/nodes/externalSources'
import { chainSummaryURL } from './pages/chainRoutes'
import { CommandPalette, CommandPaletteTarget } from './components/CommandPalette'
import type { SettingsSubTab } from './pages/SettingsPage'
import { AccountSecurity } from './pages/settings/AccountSecurity'
import { NAV_GROUPS, NAV_ITEMS, type NavID } from './navigation'

// A1 + Plan A: Shared chunk loaders power both React.lazy(), hover preloading, and post-login idle warmup.
const CHUNK_LOADERS = {
  traffic: () => import('./pages/TrafficInfoPage').then((m) => ({ default: m.TrafficInfoPage })),
  detail: () => import('./pages/TrafficDetailPage').then((m) => ({ default: m.TrafficDetailPage })),
  nodes: () => import('./pages/NodesPage').then((m) => ({ default: m.NodesPage })),
  users: () => import('./pages/UsersPage').then((m) => ({ default: m.UsersPage })),
  servers: () => import('./pages/ServersPage').then((m) => ({ default: m.ServersPage })),
  chains: () => import('./pages/ChainsPage').then((m) => ({ default: m.ChainsPage })),
  plans: () => import('./pages/PlansPage').then((m) => ({ default: m.PlansPage })),
  certs: () => import('./pages/CertificatesPage').then((m) => ({ default: m.CertificatesPage })),
  templates: () => import('./pages/TemplatesPage').then((m) => ({ default: m.TemplatesPage })),
  settings: () => import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })),
  drool: () => import('./pages/DroolModePage').then((m) => ({ default: m.DroolModePage })),
} as const

const TrafficInfoPage = lazy(CHUNK_LOADERS.traffic)
const TrafficDetailPage = lazy(CHUNK_LOADERS.detail)
const NodesPage = lazy(CHUNK_LOADERS.nodes)
const UsersPage = lazy(CHUNK_LOADERS.users)
const ServersPage = lazy(CHUNK_LOADERS.servers)
const ChainsPage = lazy(CHUNK_LOADERS.chains)
const PlansPage = lazy(CHUNK_LOADERS.plans)
const CertificatesPage = lazy(CHUNK_LOADERS.certs)
const TemplatesPage = lazy(CHUNK_LOADERS.templates)
const SettingsPage = lazy(CHUNK_LOADERS.settings)
const DroolModePage = lazy(CHUNK_LOADERS.drool)

const NAV_PREFETCH_APIS: Record<NavID | 'drool', string[]> = {
  traffic: ['./api/analytics/dashboard?range=month'],
  detail: [],
  nodes: ['./api/nodes', './api/inbounds', externalSummaryURL],
  servers: ['./api/nodes'],
  users: ['./api/users', './api/plans'],
  plans: ['./api/plans', './api/templates', './api/plans/catalog'],
  certs: ['./api/certs', './api/dns-providers', './api/settings'],
  chains: [chainSummaryURL, './api/nodes', './api/inbounds'],
  templates: ['./api/templates', './api/templates/rule-sources'],
  settings: ['./api/settings', './api/probe-skins', './api/probe-targets', './api/system/version'],
  drool: ['./api/nodes', './api/inbounds', './api/templates', './api/plans', chainSummaryURL, externalSummaryURL],
}

const preloadedChunks = new Set<string>()
function preloadChunkOnly(target: NavID | 'drool') {
  if (preloadedChunks.has(target)) return
  preloadedChunks.add(target)
  CHUNK_LOADERS[target]().catch(() => {
    preloadedChunks.delete(target)
  })
}

function preloadFullRoute(target: NavID | 'drool') {
  preloadChunkOnly(target)
  const apis = NAV_PREFETCH_APIS[target]
  if (apis && apis.length > 0) {
    prefetchSwr(apis)
  }
}

const ALL_ROUTE_KEYS: (NavID | 'drool')[] = [
  'users',
  'nodes',
  'servers',
  'plans',
  'settings',
  'traffic',
  'detail',
  'certs',
  'chains',
  'templates',
  'drool',
]

const VALID_NAVS = new Set<NavID>(NAV_ITEMS.map(item => item.id))

const VALID_SETTINGS_TABS = new Set<SettingsSubTab>([
  'probe',
  'skins',
  'alerts',
  'security',
  'sub',
  'backup',
  'update',
])

function parseAdminHash(): { nav: NavID; settingsTab: SettingsSubTab; drool: boolean } {
  const raw = window.location.hash.replace(/^#\/?/, '').trim()
  if (!raw) return { nav: 'traffic', settingsTab: 'probe', drool: false }
  if (raw === 'drool') return { nav: 'traffic', settingsTab: 'probe', drool: true }
  const [head, sub] = raw.split('/')
  if (head === 'settings') {
    const st: SettingsSubTab = VALID_SETTINGS_TABS.has(sub as SettingsSubTab) ? (sub as SettingsSubTab) : 'probe'
    return { nav: 'settings', settingsTab: st, drool: false }
  }
  if (VALID_NAVS.has(head as NavID)) {
    return { nav: head as NavID, settingsTab: 'probe', drool: false }
  }
  return { nav: 'traffic', settingsTab: 'probe', drool: false }
}

function buildAdminHash(nav: NavID, settingsTab: SettingsSubTab, drool: boolean): string {
  if (drool) return '#drool'
  if (nav === 'settings' && settingsTab !== 'probe') return `#settings/${settingsTab}`
  return `#${nav}`
}

const PageFallback: React.FC = () => <DashboardSkeleton />

export const AdminApp: React.FC = () => {
  const initialPref = useMemo(() => {
    let legacyDark = false
    try {
      legacyDark = localStorage.getItem('wui_meow_theme') === 'dark'
    } catch {
      // ignore storage errors in private browsing
    }
    return loadStoredSkin('panel', 'classic', legacyDark)
  }, [])
  const initialRoute = useMemo(() => parseAdminHash(), [])

  const [skin, setSkin] = useState<SkinID>(initialPref.theme)
  const [dark, setDark] = useState<boolean>(initialPref.night)
  const [skinCustomized, setSkinCustomized] = useState<boolean>(initialPref.customized)
  const [auth, setAuth] = useState<AdminAuthStatus | null>(null)
  const [requestedNav, setNav] = useState<NavID>(initialRoute.nav)
  const [settingsTab, setSettingsTab] = useState<SettingsSubTab>(initialRoute.settingsTab)
  const [wizardRequested, setDroolMode] = useState(initialRoute.drool)
  const access = auth?.owner ? fullAccess : auth?.access ?? {}
  const full = hasFullBusiness(access)
  const droolMode = full && wizardRequested
  const preloadRoute = full ? preloadFullRoute : preloadChunkOnly
  const visible = (id: NavID) => canVisit(id, !!auth?.owner, access)
  const nav = visible(requestedNav) ? requestedNav : NAV_ITEMS.find(item => visible(item.id))!.id
  const readOnly = readOnlyPage(nav, access)
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [inboundCount, setInboundCount] = useState<number | null>(null)
  const [bannerDismissed, setBannerDismissed] = useState(false)
  const { items: toastItems, notify, dismiss: dismissToast } = useToastStack()

  const navRef = useRef<HTMLElement | null>(null)
  const [gooeyRect, setGooeyRect] = useState<{ left: number; width: number }>({ left: 0, width: 0 })

  // Auth / First-run setup form
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [otp, setOtp] = useState<string | null>(null)
  const [authErr, setAuthErr] = useState('')
  const [submitting, setSubmitting] = useState(false)

  usePolarSpotlight(skin === 'polar-glass')

  // Bidirectional URL Hash synchronization (A4)
  useEffect(() => {
    const syncFromHash = () => {
      const parsed = parseAdminHash()
      setNav(parsed.nav)
      setSettingsTab(parsed.settingsTab)
      setDroolMode(parsed.drool)
    }
    window.addEventListener('hashchange', syncFromHash)
    return () => window.removeEventListener('hashchange', syncFromHash)
  }, [])

  useEffect(() => {
    if (!auth?.authed) return
    const targetHash = buildAdminHash(nav, settingsTab, droolMode)
    if (window.location.hash !== targetHash) {
      window.history.replaceState(null, '', targetHash)
    }
  }, [nav, settingsTab, droolMode, auth?.authed])

  // U4: Global Ctrl+K / Cmd+K shortcut for Command Palette
  useEffect(() => {
    if (!auth?.authed || !full) return
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen((prev) => !prev)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [auth?.authed, full])

  useEffect(() => {
    const onUnauthorized = () => {
      setDroolMode(false)
      setPaletteOpen(false)
      setAuth((prev) => (prev && prev.authed ? { ...prev, authed: false, username: '' } : prev))
      setAuthErr(tr('登录会话已失效，请重新登录', 'Session expired. Sign in again.'))
    }
    window.addEventListener('wui:unauthorized', onUnauthorized)
    return () => window.removeEventListener('wui:unauthorized', onUnauthorized)
  }, [])

  useEffect(() => {
    applyDocumentSkin(skin, dark)
    try {
      localStorage.setItem('wui_meow_theme', dark ? 'dark' : 'light')
    } catch {
      // ignore storage errors
    }
  }, [skin, dark])

  // --- 用搜索或快捷键切页时，仅在导航栏内滚动到当前项 ---
  useEffect(() => {
    if (droolMode) return
    const updateNav = () => {
      const el = navRef.current
      const btn = el?.querySelector<HTMLElement>('[data-nav-active="true"]')
      if (!el || !btn) return
      const left = btn.offsetLeft
      const width = btn.offsetWidth
      if (left < el.scrollLeft) el.scrollLeft = left
      else if (left + width > el.scrollLeft + el.clientWidth) el.scrollLeft = left + width - el.clientWidth
      if (skin === 'liquid-latte') setGooeyRect({ left, width })
    }
    const raf = window.requestAnimationFrame(updateNav)
    window.addEventListener('resize', updateNav)
    return () => {
      window.cancelAnimationFrame(raf)
      window.removeEventListener('resize', updateNav)
    }
  }, [skin, nav, droolMode, auth?.authed])

  const handleSelectSkin = useCallback(
    (nextSkin: SkinID, nextNight?: boolean) => {
      const targetNight = typeof nextNight === 'boolean' ? nextNight : dark
      setSkin(nextSkin)
      setDark(targetNight)
      setSkinCustomized(true)
      saveStoredSkin('panel', nextSkin, targetNight, true)
    },
    [dark]
  )

  const handleToggleNight = useCallback(() => {
    setDark((prev) => {
      const next = !prev
      setSkinCustomized(true)
      saveStoredSkin('panel', skin, next, true)
      return next
    })
  }, [skin])

  const handleCommandNavigate = useCallback((target: CommandPaletteTarget) => {
    if (target.drool) {
      preloadRoute('drool')
      setDroolMode(true)
      return
    }
    const nextNav = VALID_NAVS.has(target.nav as NavID) ? (target.nav as NavID) : null
    if (nextNav) preloadRoute(nextNav)
    setDroolMode(false)
    if (nextNav) setNav(nextNav)
    if (target.settingsTab && VALID_SETTINGS_TABS.has(target.settingsTab as SettingsSubTab)) {
      setSettingsTab(target.settingsTab as SettingsSubTab)
    }
  }, [preloadRoute])

  const checkAuth = async () => {
    try {
      const st = await apiFetch<AdminAuthStatus>('./api/auth/status')
      setAuth(st)
      if (!skinCustomized) {
        if (st?.panel_theme) setSkin(normalizeSkinID(st.panel_theme))
        if (typeof st?.panel_night === 'boolean') setDark(st.panel_night)
      }
    } catch {
      setAuth({ initialized: true, authed: false, username: '' })
    }
  }

  const refreshInboundCount = useCallback(async () => {
    try {
      const list = await fetchSwr<InboundModel[]>('./api/inbounds')
      setInboundCount(Array.isArray(list) ? list.length : 0)
    } catch {
      // ignore
    }
  }, [])

  useEffect(() => {
    checkAuth()
  }, [])

  useEffect(() => {
    if (!auth?.authed || !full) return
    refreshInboundCount()
    // Silently warm all remaining lazy JS page chunks after initial screen mounts
    // so the very first click on any nav tab transitions immediately with zero chunk-fetch stall.
    let cancelled = false
    const startWarmup = () => {
      if (cancelled) return
      ALL_ROUTE_KEYS.forEach((key, idx) => {
        window.setTimeout(() => {
          if (!cancelled) preloadChunkOnly(key)
        }, idx * 40)
      })
    }
    const win = window as Window & {
      requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number
      cancelIdleCallback?: (id: number) => void
    }
    if (typeof win.requestIdleCallback === 'function') {
      const id = win.requestIdleCallback(startWarmup, { timeout: 350 })
      return () => {
        cancelled = true
        win.cancelIdleCallback?.(id)
      }
    }
    const tid = window.setTimeout(startWarmup, 180)
    return () => {
      cancelled = true
      window.clearTimeout(tid)
    }
  }, [auth?.authed, full, refreshInboundCount])

  const submitAuth = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!auth) return
    setAuthErr('')
    setSubmitting(true)
    try {
      const ep = auth.initialized ? './api/auth/login' : './api/auth/setup'
      const res = await apiFetch(ep, {
        method: 'POST',
        body: JSON.stringify({ username: username.trim(), password, code: otp?.trim() }),
      })
      if (res.requires_otp) {
        setOtp('')
        return
      }
      clearSwrCache()
      setOtp(null)
      if (!auth.initialized) setDroolMode(true)
      setAuth({ initialized: true, authed: true, username: res.username || username, owner: res.owner, access: res.access })
      setPassword('')
    } catch (err: any) {
      setAuthErr(err.message || tr('认证失败', 'Authentication failed'))
    } finally {
      setSubmitting(false)
    }
  }

  const logout = async () => {
    await apiFetch('./api/auth/logout', { method: 'POST' }).catch(() => {})
    clearSwrCache()
    setDroolMode(false)
    setPaletteOpen(false)
    setAuth((prev) => (prev ? { ...prev, authed: false, username: '' } : prev))
  }

  const themeClass = skin === 'classic' ? (dark ? 'theme-meow-dark' : 'theme-meow-light') : ''

  if (!auth) {
    return (
      <div
        className={`${themeClass} m-app flex items-center justify-center`}
        data-panel-theme={skin}
        data-night={dark ? 'true' : 'false'}
      >
        <div className="text-xs m-muted">{tr('正在加载 W-UI 控制台...', 'Loading W-UI…')}</div>
      </div>
    )
  }

  if (!auth.authed) {
    return (
      <div
        className={`${themeClass} m-app flex items-center justify-center p-4`}
        data-panel-theme={skin}
        data-night={dark ? 'true' : 'false'}
      >
        <SkinSvgFilters />
        <div className="m-card skin-header-card w-full max-w-sm p-4 sm:p-6 space-y-5 relative">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex min-w-0 flex-1 basis-36 items-center gap-2.5">
              <SmilingCatLogo size={32} />
              <div>
                <div className="text-base font-bold tracking-tight">W-UI</div>
                <div className="text-[11px] m-muted">
                  {auth.initialized ? tr('管理员安全登录', 'Administrator sign-in') : tr('首次启动初始化管理员账号', 'Set up your administrator account')}
                </div>
              </div>
            </div>
            <div className="ml-auto flex items-center gap-1.5">
              <LanguageButton />
              <SkinPicker
                theme={skin}
                night={dark}
                onSelectTheme={(id) => handleSelectSkin(id)}
                onToggleNight={handleToggleNight}
                variant="panel"
              />
              <button
                type="button"
                onClick={handleToggleNight}
                data-night-toggle="true"
                className="p-2 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer"
                title={tr('切换浅色/深色模式', 'Toggle light/dark mode')}
              >
                {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
              </button>
            </div>
          </div>

          <form onSubmit={submitAuth} className="space-y-3.5 text-xs">
            <div>
              <label className="block m-muted mb-1">{tr('管理员用户名', 'Admin username')}</label>
              <input
                className="m-input w-full"
                value={username}
                onChange={(e) => { setUsername(e.target.value); setOtp(null) }}
                required
                autoFocus
              />
            </div>
            <div>
              <label className="block m-muted mb-1">
                {auth.initialized ? tr('密码', 'Password') : tr('设置登录密码 (至少 6 位)', 'Choose a password (at least 6 characters)')}
              </label>
              <input
                type="password"
                className="m-input w-full"
                value={password}
                onChange={(e) => { setPassword(e.target.value); setOtp(null) }}
                required
                minLength={auth.initialized ? 1 : 6}
              />
            </div>
            {otp !== null && (
              <label className="block">
                <span className="block m-muted mb-1">{tr('验证器动态码或一次性恢复码', 'Authenticator code or one-time recovery code')}</span>
                <input autoFocus autoComplete="one-time-code" className="m-input w-full font-mono" required
                  placeholder={tr('6 位动态码或 16 位恢复码', '6-digit code or 16-character recovery code')} maxLength={16} value={otp} onChange={e => setOtp(e.target.value)} />
              </label>
            )}
            {authErr && <div className="text-red-500 text-xs">{authErr}</div>}
            <button
              type="submit"
              disabled={submitting}
              className="w-full py-2.5 rounded-xl m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {submitting ? tr('请稍候...', 'Please wait…') : auth.initialized ? tr('登录控制台', 'Sign in') : tr('创建主管理员，选择开通方式', 'Create owner account and choose setup')}
            </button>
          </form>
        </div>
      </div>
    )
  }

  return (
    <ConfirmProvider>
      <OwnerContext value={!!auth.owner}>
      <AccessContext value={access}>
      <div
        className={`${themeClass} m-app pb-10`}
        data-panel-theme={skin}
        data-night={dark ? 'true' : 'false'}
      >
        <SkinSvgFilters />
        <StatusTooltipHost />
        {/* Top Floating Pill Navigation Bar */}
        <header className="sticky top-0 z-40 pt-2 px-2 sm:pt-3 sm:px-6">
          <div className="max-w-[1840px] mx-auto relative m-card skin-header-card px-2.5 sm:px-4 py-2.5 2xl:py-3.5 flex flex-wrap items-center justify-between gap-2 2xl:grid 2xl:grid-cols-[minmax(16rem,1fr)_minmax(0,max-content)_minmax(16rem,1fr)] 2xl:gap-3">
            {/* Left Brand + Prominent Drool Mode Entry Pill */}
            <div className="flex items-center gap-2 shrink-0">
              <button
                type="button"
                onMouseEnter={() => preloadRoute('traffic')}
                onFocus={() => preloadRoute('traffic')}
                onClick={() => {
                  setDroolMode(false)
                  setNav('traffic')
                }}
                aria-label={tr('W-UI 首页', 'W-UI home')}
                className="flex items-center gap-1.5 cursor-pointer"
              >
                <SmilingCatLogo size={30} />
                <span className="hidden min-[400px]:inline text-[17px] font-bold tracking-tight">W-UI</span>
              </button>

              {full && <button
                type="button"
                onMouseEnter={() => preloadRoute('drool')}
                onFocus={() => preloadRoute('drool')}
                onClick={() => setDroolMode((v) => !v)}
                data-drool-mode-toggle="true"
                className={`inline-flex items-center gap-1 px-2 sm:px-3 py-1.5 rounded-full text-xs sm:text-sm font-bold whitespace-nowrap transition-opacity shadow-sm border cursor-pointer ${
                  droolMode
                    ? 'skin-btn-rose border-transparent'
                    : 'm-rose-pill border-transparent hover:opacity-90'
                }`}
                title={droolMode ? tr('返回管理页面', 'Back to the admin panel') : tr('跟随向导创建订阅', 'Create a subscription with the setup guide')}
              >
                <span className="hidden min-[380px]:inline-flex"><DroolCatIcon size={19} /></span>
                <span>{droolMode ? tr('返回管理', 'Back to panel') : tr('快速开通', 'Quick setup')}</span>
              </button>}
            </div>

            {/* --- 宽屏两侧等宽，窄屏导航独占一行。自动外边距在溢出时归零，首项仍可滚到。 --- */}
            <nav
              ref={navRef}
              aria-label={tr('管理页面', 'Admin panel')}
              className={`relative order-last basis-full 2xl:order-none min-w-0 flex items-center gap-1 overflow-x-auto no-scrollbar py-0.5 ${
                skin === 'liquid-latte' && !droolMode && gooeyRect.width > 0 ? 'skin-nav-has-gooey' : ''
              }`}
            >
              {skin === 'liquid-latte' && !droolMode && gooeyRect.width > 0 && (
                <span className="skin-gooey-layer" style={{ top: '1.25rem' }} aria-hidden="true">
                  <span
                    className="skin-gooey-trail"
                    style={{ transform: `translateX(${gooeyRect.left}px)`, width: `${gooeyRect.width}px` }}
                  />
                  <span
                    className="skin-gooey-pill"
                    style={{ transform: `translateX(${gooeyRect.left}px)`, width: `${gooeyRect.width}px` }}
                  />
                </span>
              )}
              {NAV_GROUPS.filter(group => group.items.some(item => visible(item.id))).map(group => (
                <div role="group" key={group.label} aria-label={group.label}
                  className="shrink-0 first-of-type:ml-auto last-of-type:mr-auto border-l first-of-type:border-l-0 m-border px-1">
                  <div className="h-5 text-center text-xs m-muted" aria-hidden="true">{group.label}</div>
                  <div className="flex items-center justify-center gap-0.5">
                    {group.items.map((item) => {
                      if (!visible(item.id)) return null
                      const active = !droolMode && nav === item.id
                      return (
                        <button
                          key={item.id}
                          type="button"
                          data-nav-id={item.id}
                          aria-current={active ? 'page' : undefined}
                          data-nav-active={active ? 'true' : undefined}
                          onMouseEnter={() => (auth.owner || item.id !== 'settings') && preloadRoute(item.id)}
                          onFocus={() => (auth.owner || item.id !== 'settings') && preloadRoute(item.id)}
                          onClick={() => {
                            setDroolMode(false)
                            setNav(item.id)
                          }}
                          className={`relative z-10 inline-flex shrink-0 items-center gap-1.5 px-2.5 2xl:px-1.5 min-[1640px]:px-2.5 min-[1800px]:px-3 py-2 rounded-full text-sm min-[1800px]:text-[15px] font-semibold whitespace-nowrap transition cursor-pointer ${
                            active ? 'm-cocoa shadow-sm skin-nav-active' : 'm-muted hover:opacity-80'
                          }`}
                        >
                          <item.Icon className="w-4 h-4" aria-hidden="true" />
                          {item.id === 'settings' && !auth.owner ? tr('账号安全', 'Account security') : item.label}
                        </button>
                      )
                    })}
                  </div>
                </div>
              ))}
            </nav>

            {/* Right Quick Search (Ctrl+K) + Skin Picker + Night Toggle + Admin Pill + Logout */}
            <div className="ml-auto flex items-center gap-0.5 sm:gap-1 shrink-0 2xl:max-w-full">
              {full && <button
                type="button"
                data-command-palette-trigger="true"
                onClick={() => setPaletteOpen(true)}
                className="inline-flex items-center gap-1.5 px-2 sm:px-3 py-2 rounded-full m-subtle m-muted hover:opacity-85 cursor-pointer text-xs font-mono"
                title={tr('全局快捷搜索跳转 (Ctrl+K / ⌘K)', 'Search and jump to a page (Ctrl+K / ⌘K)')}
              >
                <Search className="w-4 h-4" />
                <span className="hidden min-[1800px]:inline">⌘K</span>
              </button>}
              <LanguageButton />
              <SkinPicker
                theme={skin}
                night={dark}
                onSelectTheme={(id) => handleSelectSkin(id)}
                onToggleNight={handleToggleNight}
                variant="panel"
              />
              <button
                type="button"
                onClick={handleToggleNight}
                data-night-toggle="true"
                className="p-2 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer"
                title={tr('切换日间 / 夜间模式', 'Toggle light/dark mode')}
              >
                {dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
              </button>
              <div className="hidden min-[1800px]:flex min-w-0 max-w-20 px-2.5 py-1.5 rounded-full m-rose-pill text-sm font-medium">
                <span className="truncate">{auth.username}</span>
              </div>
              <button
                type="button"
                onClick={logout}
                className="p-2 rounded-full m-subtle m-muted hover:text-red-500 cursor-pointer"
                title={tr('退出登录', 'Sign out')}
              >
                <LogOut className="w-4 h-4" />
              </button>
            </div>
          </div>
        </header>

        {/* Main Content Container */}
        <main className="max-w-[1560px] mx-auto px-4 sm:px-6 lg:px-8 pt-6 space-y-5">
          {full && !droolMode && inboundCount === 0 && !bannerDismissed && (
            <div
              data-drool-welcome-banner="true"
              className="m-card p-4 flex flex-col sm:flex-row items-center justify-between gap-4 border"
              style={{ borderColor: 'var(--m-rose)' }}
            >
              <div className="flex items-center gap-3.5">
                <CatgirlAvatar mood="drool" size={56} />
                <div>
                  <div className="text-sm font-bold flex items-center gap-2">
                    <span>{tr('开通第一条线路', 'Set up your first route')}</span>
                  </div>
                  <div className="text-xs m-muted mt-0.5">
                    {tr('选一台服务器，给自己生成订阅，或为亲友分别创建账号。完成后即可扫码导入。', 'Choose a server to create a subscription for yourself or separate accounts for friends and family. Scan the QR code to import.')}
                  </div>
                </div>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <button
                  type="button"
                  onMouseEnter={() => preloadRoute('drool')}
                  onClick={() => setDroolMode(true)}
                  className="skin-btn-rose px-4 py-2 rounded-xl text-xs font-bold inline-flex items-center gap-1.5 shadow-sm hover:opacity-90 cursor-pointer"
                >
                  {tr('开始开通', 'Get started')}
                  <ArrowRight className="w-3.5 h-3.5" />
                </button>
                <button
                  type="button"
                  onClick={() => setBannerDismissed(true)}
                  className="p-1.5 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer"
                  title={tr('暂时收起', 'Dismiss for now')}
                >
                  <X className="w-3.5 h-3.5" />
                </button>
              </div>
            </div>
          )}

          <Suspense fallback={<PageFallback />}>
            {droolMode ? (
              <DroolModePage
                notify={notify}
                onExit={() => {
                  setDroolMode(false)
                  refreshInboundCount()
                }}
                onNavigate={(tab) => {
                  const nextNav = tab as NavID
                  if (VALID_NAVS.has(nextNav)) preloadRoute(nextNav)
                  setDroolMode(false)
                  setNav(nextNav)
                  refreshInboundCount()
                }}
              />
            ) : readOnly ? (
              <ReadOnlyPage page={readOnly} key={nav} />
            ) : (
              <>
                {nav === 'traffic' && (
                  <TrafficInfoPage
                    notify={notify}
                    onOpenCerts={auth.owner ? () => {
                      preloadRoute('certs')
                      setNav('certs')
                    } : undefined}
                  />
                )}
                {nav === 'detail' && <TrafficDetailPage notify={notify} />}
                {nav === 'nodes' && <NodesPage notify={notify} />}
                {nav === 'users' && <UsersPage notify={notify} />}
                {nav === 'servers' && <ServersPage notify={notify} />}
                {nav === 'chains' && <ChainsPage notify={notify} />}
                {nav === 'plans' && <PlansPage notify={notify} />}
                {nav === 'certs' && auth.owner && <CertificatesPage notify={notify} />}
                {nav === 'templates' && <TemplatesPage notify={notify} />}
                {!auth.owner && (nav === 'settings' || nav === 'certs') && <div className="mx-auto max-w-xl"><AccountSecurity notify={notify} /></div>}
                {auth.owner && nav === 'settings' && (
                  <SettingsPage
                    notify={notify}
                    activePanelSkin={skin}
                    activePanelNight={dark}
                    onApplyPanelSkin={handleSelectSkin}
                    onOpenCerts={() => {
                      preloadRoute('certs')
                      setNav('certs')
                    }}
                    initialTab={settingsTab}
                    onTabChange={setSettingsTab}
                  />
                )}
              </>
            )}
          </Suspense>
        </main>

        {/* U4: Global Command Palette (Ctrl+K / Cmd+K) */}
        {full && <CommandPalette
          open={paletteOpen}
          onClose={() => setPaletteOpen(false)}
          onNavigate={handleCommandNavigate}
          dark={dark}
          onToggleNight={handleToggleNight}
        />}

        {/* U5: Stacked Toast Notifications with Undo Support */}
        <ToastStack items={toastItems} onDismiss={dismissToast} />
      </div>
      </AccessContext>
      </OwnerContext>
    </ConfirmProvider>
  )
}
