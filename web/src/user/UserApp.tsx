import { LanguageButton } from '@shared/LanguageButton'
import { tr } from '../shared/language.ts'
import { canExport, SubscriptionAvailability, type Availability } from '@shared/SubscriptionAvailability'
import { portal, PortalUsage } from '@shared/PortalUsage'
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CalendarClock,
  Check,
  Copy,
  ExternalLink,
  KeyRound,
  Laptop,
  LogOut,
  Moon,
  QrCode,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Smartphone,
  Sun,
} from 'lucide-react'
import { SmilingCatLogo } from '@shared/CatArt'
import { ConfirmProvider, useConfirm } from '@shared/ConfirmDialog'
import { apiFetch, calcModeShort, formatBytes, formatLimitSpeed, formatNodeLimits, formatShortDate, formatSpeed } from '@shared/format'
import { Modal } from '@shared/Modal'
import { QrCodeBox } from '@shared/QrCodeBox'
import { subscriptionLinks, type ClientLinkKind } from '@shared/subscriptionLinks'
import { useScopedCopy } from '@shared/useScopedCopy'
import { SkinPicker, SkinSvgFilters } from '@shared/SkinPicker'
import { SkinSelect } from '@shared/SkinSelect'
import { SkinMeterBar, StatusTooltipHost } from '@shared/StatusBlocks'
import { portalAlert, portalStatus, type UserAlertBanner } from './portalStatus'
import {
  applyDocumentSkin,
  loadStoredSkin,
  normalizeSkinID,
  saveStoredSkin,
  SkinID,
  usePolarSpotlight,
} from '@shared/themes'

interface UserProfile {
  auto_renew: boolean
  portal_access: number
  username: string
  nickname: string
  plan_name: string
  traffic_used_bytes: number
  traffic_limit_bytes: number
  traffic_calc_mode?: string
  speed_limit_kbps: number
  max_connections: number
  max_online_ips: number
  over_limit_action?: string
  monthly_reset_enabled?: boolean
  reset_day: number
  days_until_reset?: number
  expire_at: string | null
  enabled: boolean
  sub_enabled: boolean
  sub_url: string
  node_count: number
  availability?: Availability
  live_up_bps: number
  live_down_bps: number
  active_conns: number
  online_ips: number
  preferred_template_id: number
  available_templates: { id: number; name: string; client_family: string }[]
  alerts?: UserAlertBanner[]
}

type DeviceTab = 'ios' | 'android' | 'desktop' | 'qr'

const UserPortalInner: React.FC = () => {
  const confirm = useConfirm()
  const initialPref = useMemo(() => loadStoredSkin('portal', 'classic', false), [])
  const [skin, setSkin] = useState<SkinID>(initialPref.theme)
  const [dark, setDark] = useState<boolean>(initialPref.night)
  const skinCustomizedRef = useRef<boolean>(initialPref.customized)
  const [profile, setProfile] = useState<UserProfile | null>(null)
  const [loading, setLoading] = useState(true)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [err, setErr] = useState('')
  const [notice, setNotice] = useState('')
  const [copiedFmt, setCopiedFmt] = useState('')

  // U9: Device-guided onboarding tabs + offline QR format
  const [deviceTab, setDeviceTab] = useState<DeviceTab>('ios')
  const [qrFormat, setQrFormat] = useState<ClientLinkKind>('auto')

  // U10: Self-service password change modal & serialized portal mutations
  const [pwdModalOpen, setPwdModalOpen] = useState(false)
  const [curPwd, setCurPwd] = useState('')
  const [newPwd, setNewPwd] = useState('')
  const [confirmPwd, setConfirmPwd] = useState('')
  const [changingPwd, setChangingPwd] = useState(false)
  const [portalEditBusy, setPortalEditBusy] = useState(false)
  const portalActionsLocked = portalEditBusy || changingPwd

  usePolarSpotlight(skin === 'polar-glass')

  useEffect(() => {
    applyDocumentSkin(skin, dark)
  }, [skin, dark])

  const onSelectSkin = (id: SkinID) => {
    setSkin(id)
    skinCustomizedRef.current = true
    saveStoredSkin('portal', id, dark, true)
  }

  const onToggleNight = () => {
    const next = !dark
    setDark(next)
    skinCustomizedRef.current = true
    saveStoredSkin('portal', skin, next, true)
  }

  const profileRequestRef = useRef<AbortController | null>(null)
  const allowProfileReads = useRef(true)
  const passwordSessionChangingRef = useRef(false)
  const authBusyRef = useRef(false)
  const sessionSeqRef = useRef(0)

  const cancelProfileRead = useCallback(() => {
    profileRequestRef.current?.abort()
    profileRequestRef.current = null
  }, [])

  const loadMe = useCallback(async (checkAuth = true) => {
    if (!allowProfileReads.current || passwordSessionChangingRef.current) return
    cancelProfileRead()
    const controller = new AbortController()
    profileRequestRef.current = controller
    const { signal } = controller
    const current = () => profileRequestRef.current === controller && !signal.aborted

    try {
      if (checkAuth) {
        const status = await apiFetch<{ authed: boolean; panel_theme?: string; panel_night?: boolean }>(
          './api/auth/status', { signal }, current,
        )
        if (!current()) return
        if (!skinCustomizedRef.current) {
          if (status.panel_theme) setSkin(normalizeSkinID(status.panel_theme))
          if (typeof status.panel_night === 'boolean') setDark(status.panel_night)
        }
        if (!status.authed) {
          setProfile(null)
          return
        }
      }
      const next = await apiFetch<UserProfile>('./api/me', { signal }, current)
      if (current()) setProfile(next)
    } catch {
      if (checkAuth && current()) setProfile(null)
    } finally {
      if (current()) {
        profileRequestRef.current = null
        if (checkAuth) setLoading(false)
      }
    }
  }, [cancelProfileRead])

  useEffect(() => {
    void loadMe()
    return cancelProfileRead
  }, [loadMe, cancelProfileRead])

  useEffect(() => {
    const onUnauthorized = () => {
      sessionSeqRef.current += 1
      allowProfileReads.current = false
      cancelProfileRead()
      setLoading(false)
      setPwdModalOpen(false)
      setProfile(null)
      setNotice('')
    }
    window.addEventListener('wui:unauthorized', onUnauthorized)
    return () => window.removeEventListener('wui:unauthorized', onUnauthorized)
  }, [cancelProfileRead])

  const { canImport, usedPct, resetLabel } = portalStatus(profile)
  const subUrl = canImport ? profile?.sub_url : undefined
  const copyTimerRef = useRef<number | null>(null)
  useEffect(() => {
    setCopiedFmt('')
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
    }
  }, [subUrl])

  // Refresh live traffic / speed / online status every 15s while logged in and tab is visible
  const isLoggedIn = Boolean(profile)
  useEffect(() => {
    if (!isLoggedIn) return
    const refresh = () => {
      if (document.visibilityState === 'visible' && !profileRequestRef.current && !authBusyRef.current) {
        void loadMe(false)
      }
    }
    const timer = window.setInterval(refresh, 15_000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [isLoggedIn, loadMe])

  const onLogin = async (e: React.FormEvent) => {
    e.preventDefault()
    if (authBusyRef.current) return
    authBusyRef.current = true
    sessionSeqRef.current += 1
    allowProfileReads.current = false
    cancelProfileRead()
    setPwdModalOpen(false)
    setErr('')
    setNotice('')
    try {
      await apiFetch('./api/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      })
      allowProfileReads.current = true
      await loadMe()
    } catch (ex: any) {
      setErr(ex.message || tr('登录失败', 'Sign-in failed'))
    } finally {
      authBusyRef.current = false
    }
  }

  const onLogout = async () => {
    if (authBusyRef.current) return
    authBusyRef.current = true
    setPortalEditBusy(true)
    sessionSeqRef.current += 1
    allowProfileReads.current = false
    cancelProfileRead()
    setPwdModalOpen(false)
    setErr('')
    setNotice('')
    try {
      await apiFetch('./api/auth/logout', { method: 'POST' })
    } catch {
      // 网络失败时仍清空当前页面上的资料。
    } finally {
      authBusyRef.current = false
      setPortalEditBusy(false)
      setProfile(null)
    }
  }

  const profileName = profile?.plan_name || profile?.username || ''
  const links = useMemo(() => subUrl ? subscriptionLinks(subUrl, profileName) : null, [subUrl, profileName])
  const availability = profile?.availability
  const deepLinks = links?.deep
  const copySubscription = useScopedCopy(subUrl)

  const copyLink = async (format: ClientLinkKind) => {
    if (!links) return
    setErr('')
    setCopiedFmt('')
    const ok = await copySubscription(links.plain[format])
    if (ok === undefined) return
    if (!ok) {
      setErr(tr('复制失败，请手动选中上方订阅链接复制', 'Copy failed. Select and copy the subscription link above.'))
      return
    }
    setCopiedFmt(format)
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current)
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null
      setCopiedFmt('')
    }, 1500)
  }

  const onSwitchTemplate = async (tplID: number) => {
    if (authBusyRef.current) return
    authBusyRef.current = true
    setPortalEditBusy(true)
    cancelProfileRead()
    const reqSeq = sessionSeqRef.current
    const isCurrent = () => reqSeq === sessionSeqRef.current
    setErr('')
    setNotice('')
    try {
      await apiFetch(
        './api/me/template',
        {
          method: 'PUT',
          body: JSON.stringify({ template_id: tplID }),
        },
        isCurrent,
      )
      if (!isCurrent()) return
      setNotice(tr('分流模板已更新，在代理客户端刷新订阅即可生效', 'Routing template updated. Refresh the subscription in your client to apply it.'))
      if (allowProfileReads.current) await loadMe()
    } catch (ex: any) {
      if (isCurrent()) setErr(ex.message)
    } finally {
      authBusyRef.current = false
      setPortalEditBusy(false)
    }
  }

  const onResetToken = async () => {
    if (authBusyRef.current) return
    const reqSeq = sessionSeqRef.current
    const isCurrent = () => reqSeq === sessionSeqRef.current
    const ok = await confirm({
      title: tr('重置专属订阅链接', 'Reset personal subscription link'),
      message: tr('确认重置订阅链接？重置后旧链接会立即失效，需要在所有客户端重新导入新链接。', 'Reset this link? The old link will stop working immediately. Import the new link on all your devices.'),
      confirmLabel: tr('确认重置', 'Reset link'),
      danger: true,
    })
    if (!ok || !isCurrent() || authBusyRef.current || !allowProfileReads.current) return
    authBusyRef.current = true
    setPortalEditBusy(true)
    cancelProfileRead()
    setErr('')
    setNotice('')
    try {
      const reply = await apiFetch<{ ok: boolean; sub_url: string }>('./api/me/reset-token', { method: 'POST' }, isCurrent)
      if (!isCurrent()) return
      if (reply?.ok !== true || typeof reply.sub_url !== 'string') {
        throw new Error(tr('无法确认重置结果，请刷新核对后再操作', 'Reset unconfirmed. Refresh and check before trying again.'))
      }
      setProfile(prev => prev ? { ...prev, sub_url: reply.sub_url } : prev)
      setCopiedFmt('')
      setNotice(reply.sub_url ? tr('旧链接已失效，请重新导入新链接', 'The old link no longer works. Import the new link.') : tr('旧链接已失效，订阅恢复后可获取新链接', 'The old link no longer works. Get a new link when your subscription resumes.'))
    } catch (ex: any) {
      if (isCurrent()) {
        setProfile(prev => prev ? { ...prev, sub_url: '' } : prev)
        setErr(ex.message || tr('重置结果未确认，请刷新核对', 'Reset unconfirmed. Refresh to verify.'))
      }
    } finally {
      // --- 丢失回包时也要核对服务端结果，避免继续复制旧链接或重复重置 ---
      if (isCurrent() && allowProfileReads.current) await loadMe(false)
      authBusyRef.current = false
      setPortalEditBusy(false)
    }
  }

  const onSubmitPasswordChange = async (e: React.FormEvent) => {
    e.preventDefault()
    setErr('')
    setNotice('')
    if (newPwd.length < 4) {
      setErr(tr('新密码至少需要 4 位字符', 'New password must be at least 4 characters'))
      return
    }
    if (newPwd !== confirmPwd) {
      setErr(tr('两次输入的新密码不一致', 'New passwords do not match'))
      return
    }
    if (authBusyRef.current) return
    authBusyRef.current = true
    passwordSessionChangingRef.current = true
    setPortalEditBusy(true)
    cancelProfileRead()
    setChangingPwd(true)
    const reqSeq = sessionSeqRef.current
    const isCurrent = () => reqSeq === sessionSeqRef.current
    try {
      await apiFetch(
        './api/me/password',
        {
          method: 'POST',
          body: JSON.stringify({ current_password: curPwd, new_password: newPwd }),
        },
        isCurrent,
      )
      if (!isCurrent()) return
      setCurPwd('')
      setNewPwd('')
      setConfirmPwd('')
      setPwdModalOpen(false)
      setNotice(tr('登录密码已修改成功，下次登录请使用新密码', 'Password changed. Use your new password next time you sign in.'))
    } catch (ex: any) {
      if (isCurrent()) setErr(ex.message || tr('修改密码失败', 'Could not change password'))
    } finally {
      passwordSessionChangingRef.current = false
      authBusyRef.current = false
      setPortalEditBusy(false)
      setChangingPwd(false)
      if (isCurrent() && allowProfileReads.current) void loadMe(false)
    }
  }

  const themeClass = skin === 'classic' ? (dark ? 'theme-meow-dark' : 'theme-meow-light') : ''

  return (
    <div
      className={`${themeClass} m-app px-4 py-8 transition-colors`}
      data-panel-theme={skin}
      data-night={dark ? 'true' : 'false'}
    >
      <SkinSvgFilters />
      <StatusTooltipHost />
      <div className="max-w-3xl mx-auto space-y-5">
        <div className="m-card skin-header-card px-4 py-2.5 flex flex-wrap gap-2 items-center justify-between relative z-30">
          <div className="flex items-center gap-2.5">
            <span className="w-9 h-9 rounded-full flex items-center justify-center m-rose-pill border m-border">
              <SmilingCatLogo size={24} />
            </span>
            <span className="font-bold text-sm tracking-tight">{tr('个人订阅中心', 'My subscription')}</span>
          </div>
          <div className="ml-auto flex flex-wrap items-center justify-end gap-1 sm:gap-2">
            <LanguageButton />
            <SkinPicker
              theme={skin}
              night={dark}
              onSelectTheme={onSelectSkin}
              onToggleNight={onToggleNight}
              variant="panel"
            />
            <button
              type="button"
              onClick={onToggleNight}
              data-night-toggle="true"
              className="w-8 h-8 rounded-full m-subtle m-muted flex items-center justify-center cursor-pointer"
              aria-label={tr('切换日夜模式', 'Toggle light and dark mode')}
            >
              {dark ? <Sun size={15} /> : <Moon size={15} />}
            </button>
            {profile && (
              <>
                <button
                  type="button"
                  data-change-password-btn="true"
                  title={tr('修改密码', 'Change password')}
                  disabled={portalActionsLocked}
                  onClick={() => setPwdModalOpen(true)}
                  className="px-3 py-1.5 rounded-full m-subtle text-xs flex items-center gap-1.5 cursor-pointer m-muted hover:opacity-85 disabled:opacity-50"
                >
                  <KeyRound size={13} /><span className="sr-only sm:not-sr-only">{tr('改密', 'Change password')}</span>
                </button>
                <button
                  type="button"
                  disabled={portalActionsLocked}
                  onClick={onLogout}
                  title={tr('退出', 'Sign out')}
                  className="px-3 py-1.5 rounded-full m-subtle text-xs flex items-center gap-1.5 cursor-pointer m-muted hover:text-red-500 disabled:opacity-50"
                >
                  <LogOut size={13} /><span className="sr-only sm:not-sr-only">{tr('退出', 'Sign out')}</span>
                </button>
              </>
            )}
          </div>
        </div>

        {loading ? (
          <div className="m-card p-10 text-center text-xs m-muted">{tr('加载中...', 'Loading…')}</div>
        ) : !profile ? (
          <form onSubmit={onLogin} className="m-card max-w-md mx-auto p-6 space-y-4">
            <div className="text-center space-y-1">
              <div className="w-12 h-12 rounded-full m-rose-pill border m-border mx-auto flex items-center justify-center">
                <SmilingCatLogo size={30} />
              </div>
              <h1 className="text-base font-bold pt-1">{tr('登录查看个人订阅', 'Sign in to view your subscription')}</h1>
              <p className="text-xs m-muted">{tr('请输入管理员分配的用户名与密码', 'Use the username and password your admin gave you')}</p>
            </div>
            {err && <div className="text-xs p-2.5 rounded-xl m-rose-pill">{err}</div>}
            <div className="space-y-3 text-xs">
              <div>
                <label className="block m-muted mb-1">{tr('用户名', 'Username')}</label>
                <input
                  required
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  className="m-input w-full"
                  placeholder={tr('输入用户名', 'Enter username')}
                />
              </div>
              <div>
                <label className="block m-muted mb-1">{tr('密码', 'Password')}</label>
                <input
                  required
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  className="m-input w-full"
                  placeholder={tr('输入密码', 'Enter password')}
                />
              </div>
            </div>
            <button type="submit" className="w-full py-2.5 rounded-full m-cocoa text-xs font-semibold cursor-pointer">
              {tr('立即登录', 'Sign in')}
            </button>
          </form>
        ) : (
          <div className="space-y-4">
            {notice && (
              <div data-user-notice="true" className="m-card px-4 py-2.5 text-xs m-teal-pill font-medium">
                {notice}
              </div>
            )}
            {err && (
              <div data-user-error="true" className="m-card px-4 py-2.5 text-xs m-rose-pill font-medium">
                {err}
              </div>
            )}

            {/* U11: Structured Subscription Expiry & Quota Alert Banners */}
            {profile.alerts && profile.alerts.length > 0 && (
              <div className="space-y-2" data-user-alerts="true">
                {profile.alerts.map((al, idx) => {
                  const { title, message } = portalAlert(al, profile)
                  const isCrit = al.level === 'critical'
                  return (
                    <div
                      key={`${al.code}-${idx}`}
                      data-user-alert-code={al.code}
                      className="m-card px-4 py-3 border flex items-start gap-3 text-xs"
                      style={{
                        borderColor: isCrit ? 'var(--m-danger)' : 'var(--m-amber)',
                        backgroundColor: isCrit
                          ? 'color-mix(in srgb, var(--m-danger) 10%, var(--m-card))'
                          : 'color-mix(in srgb, var(--m-amber) 12%, var(--m-card))',
                      }}
                    >
                      {isCrit ? (
                        <ShieldAlert className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-danger)' }} />
                      ) : (
                        <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-amber)' }} />
                      )}
                      <div className="min-w-0">
                        <div className="font-bold">{title}</div>
                        <div className="m-muted mt-0.5 leading-relaxed">{message}</div>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}

            <div className="m-card p-5 flex flex-wrap items-center justify-between gap-3">
              <div className="min-w-0 [overflow-wrap:anywhere]">
                <div className="text-base font-bold">{tr('你好，{0}', 'Hello, {0}', profile.nickname || profile.username)}</div>
                <div className="text-xs m-muted mt-0.5">
                  {tr('套餐：{0} · 订阅节点 {1} 个', 'Plan {0} · Nodes {1}', profile.plan_name, profile.node_count)}
                </div>
              </div>
              <span className="px-3 py-1 rounded-full m-rose-pill text-xs font-semibold">
                {formatLimitSpeed(profile.speed_limit_kbps, tr('每节点限速 ', 'Speed per node '))}
              </span>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
              <div className="m-card p-4 space-y-2">
                <div className="m-muted">
                  {tr('本周期已用流量', 'Data used this cycle')}
                  {profile.traffic_calc_mode && tr('（{0}×倍率）', ' ({0}× usage rate)', calcModeShort(profile.traffic_calc_mode))}
                </div>
                <div className="skin-kpi-num text-xl font-bold font-mono">
                  {formatBytes(profile.traffic_used_bytes)}{' '}
                  <span className="text-xs font-normal font-sans m-muted">
                    / {profile.traffic_limit_bytes > 0 ? formatBytes(profile.traffic_limit_bytes) : tr('不限', 'Unlimited')}
                  </span>
                </div>
                {profile.traffic_limit_bytes > 0 && (
                  <SkinMeterBar
                    pct={usedPct}
                    color={usedPct >= 95 ? 'var(--m-danger)' : usedPct >= 80 ? 'var(--m-amber)' : 'var(--m-teal)'}
                    label={tr('本周期已用流量', 'Data used this cycle')}
                    valueText={`${formatBytes(profile.traffic_used_bytes)} / ${formatBytes(profile.traffic_limit_bytes)}`}
                    detailText={tr('已消耗 {0}% · {1}', '{0}% used · {1}', usedPct.toFixed(1), resetLabel)}
                  />
                )}
                {/* U10: Traffic Reset Countdown */}
                <div className="flex items-center justify-between gap-2 m-muted">
                  <span>{resetLabel}</span>
                  {profile.monthly_reset_enabled !== false && typeof profile.days_until_reset === 'number' && (
                    <span
                      data-reset-countdown="true"
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full m-subtle font-mono text-[10.5px] font-semibold"
                      style={{ color: 'var(--m-teal)' }}
                    >
                      <CalendarClock size={11} />
                      {profile.days_until_reset === 0 ? tr('今日重置', 'Resets today') : tr('距重置 {0} 天', '{0} days until reset', profile.days_until_reset)}
                    </span>
                  )}
                </div>
              </div>

              <div className="m-card p-4 space-y-1.5">
                <div className="m-muted">{tr('在线节点合计', 'Nodes online')}</div>
                <div className="skin-kpi-num text-xl font-bold font-mono">
                  {profile.online_ips} IP · {profile.active_conns} {tr('连接', 'Connections')}
                </div>
                <div className="font-mono">
                  <span style={{ color: 'var(--m-blue)' }}>↓ {formatSpeed(profile.live_down_bps)}</span>
                  <span className="mx-1.5 m-muted">·</span>
                  <span style={{ color: 'var(--m-teal)' }}>↑ {formatSpeed(profile.live_up_bps)}</span>
                </div>
                <div className="m-muted">{formatNodeLimits(profile)}</div>
              </div>

              <div className="m-card p-4 space-y-1.5">
                <div className="m-muted">{tr('到期时间', 'Expires')}</div>
                <div className="skin-kpi-num text-base font-bold font-mono">{formatShortDate(profile.expire_at)}</div>
                <div
                  className="flex items-center gap-1.5 pt-1"
                  style={{ color: canImport ? 'var(--m-teal)' : 'var(--m-danger)' }}
                >
                  {canImport ? <ShieldCheck size={14} /> : <ShieldAlert size={14} />}
                  <span>{canImport ? tr('订阅可更新', 'Subscription updates available') : tr('订阅已暂停', 'Subscription paused')}</span>
                </div>
              </div>
            </div>

            {Boolean(profile.portal_access & (portal.trend | portal.lines)) && (
              <div className="m-card p-5"><PortalUsage key={profile.username} access={profile.portal_access} /></div>
            )}

            {/* U9: Device-Guided 1-Click Import & Offline QR Onboarding Card */}
            {canImport && <SubscriptionAvailability data={availability} />}
            {deepLinks && canExport(availability, "auto") && (
              <div className="m-card p-5 space-y-4 text-xs" data-device-onboarding="true">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div className="text-sm font-bold">{tr('客户端一键导入与离线二维码', 'Import into a client or scan a QR code')}</div>
                    <div className="m-muted mt-0.5">{tr('选择设备和客户端，或打开二维码扫码导入。', 'Choose your device and client, or open the QR code and scan it to import.')}</div>
                  </div>
                  <div className="grid w-full grid-cols-2 sm:inline-flex sm:w-auto items-center gap-1 p-1 rounded-2xl sm:rounded-full m-subtle border m-border">
                    {(
                      [
                        ['ios', 'iOS', <Smartphone key="i" size={12} />],
                        ['android', 'Android', <Smartphone key="a" size={12} />],
                        ['desktop', 'Win / Mac', <Laptop key="d" size={12} />],
                        ['qr', tr('离线二维码', 'Offline QR code'), <QrCode key="q" size={12} />],
                      ] as const
                    ).map(([id, label, icon]) => (
                      <button
                        key={id}
                        type="button"
                        data-device-tab={id}
                        onClick={() => setDeviceTab(id)}
                        className={`inline-flex justify-center items-center gap-1 px-1.5 sm:px-2.5 py-2 sm:py-1 rounded-full font-medium cursor-pointer transition ${
                          deviceTab === id ? 'm-cocoa shadow-sm' : 'm-muted hover:opacity-80'
                        }`}
                      >
                        {icon}
                        <span>{label}</span>
                      </button>
                    ))}
                  </div>
                </div>

                {deviceTab === 'ios' && (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5" data-device-panel="ios">
                    {canExport(availability, 'shadowrocket') && <a
                      href={deepLinks.shadowrocket}
                      data-deeplink="shadowrocket"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">{tr('Shadowrocket (小火箭)', 'Shadowrocket')}</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('一键拉起添加 Base64 托管节点', 'Open and import a Base64 subscription')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'stash') && <a
                      href={deepLinks.stash}
                      data-deeplink="stash"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">{tr('Stash (Clash 核心)', 'Stash (Clash core)')}</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('一键导入 Clash/Mihomo 分流规则', 'Import Clash/Mihomo routing rules')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'surge') && <a
                      href={deepLinks.surge}
                      data-deeplink="surge"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">Surge iOS</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('一键导入原生 Surge 托管配置', 'Import a native Surge managed profile')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'singbox') && <a
                      href={deepLinks.singbox}
                      data-deeplink="singbox-ios"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">sing-box (SFI)</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('原生支持 AnyTLS / Hysteria2 / REALITY', 'Native support for AnyTLS, Hysteria2 and REALITY')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                  </div>
                )}

                {deviceTab === 'android' && (
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5" data-device-panel="android">
                    {canExport(availability, 'clash') && <a
                      href={deepLinks.clash}
                      data-deeplink="clash-android"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">FlClash / Clash Meta</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('推荐 · 内置分流规则与主流代理协议', 'Recommended · Built-in routing rules and popular protocols')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'singbox') && <a
                      href={deepLinks.singbox}
                      data-deeplink="singbox-android"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">sing-box (SFA)</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('轻量高性能原生内核', 'Fast, lightweight native core')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'v2rayng') && <a
                      href={deepLinks.v2rayng}
                      data-deeplink="v2rayng"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">v2rayNG</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('通用 V2Ray / Xray 节点订阅', 'Standard V2Ray / Xray node subscription')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                  </div>
                )}

                {deviceTab === 'desktop' && (
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5" data-device-panel="desktop">
                    {canExport(availability, 'clash') && <a
                      href={deepLinks.clash}
                      data-deeplink="clash-desktop"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">Clash Verge / Mihomo Party</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('Windows / macOS / Linux 一键拉起', 'Open on Windows, macOS or Linux')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'surge') && <a
                      href={deepLinks.surge}
                      data-deeplink="surge-mac"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">Surge Mac</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('macOS 原生托管配置文件', 'Native managed profile for macOS')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                    {canExport(availability, 'singbox') && <a
                      href={deepLinks.singbox}
                      data-deeplink="singbox-desktop"
                      className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-2 hover:opacity-85 transition"
                    >
                      <div>
                        <div className="font-bold">sing-box (SFM)</div>
                        <div className="text-[11px] m-muted mt-0.5">{tr('macOS / Windows 远端 JSON 配置', 'Remote JSON configuration for macOS and Windows')}</div>
                      </div>
                      <ExternalLink size={14} className="m-muted shrink-0" />
                    </a>}
                  </div>
                )}

                {deviceTab === 'qr' && (
                  <div
                    className="p-4 rounded-2xl m-subtle flex flex-col sm:flex-row items-center gap-5"
                    data-device-panel="qr"
                  >
                    {canExport(availability, qrFormat) && <QrCodeBox
                      value={links.qr[qrFormat]}
                      size={168}
                      label={tr('本地离线生成 · {0}', 'Generated offline · {0}', qrFormat.toUpperCase())}
                      downloadName={`sub-${profile.username}-${qrFormat}`}
                    />}
                    <div className="space-y-3 flex-1 min-w-0">
                      <div className="font-bold text-sm">{tr('本地生成二维码', 'Generate QR code locally')}</div>
                      <div className="m-muted leading-relaxed">
                        {tr('二维码完全在您的设备本地通过 SVG 生成，不经过任何外部服务器。请切换与手机客户端匹配的订阅格式后直接扫码导入：', 'Your device creates the SVG QR code offline. No external server is involved. Choose the format for your mobile client and scan to import.')}
                      </div>
                      <div className="flex flex-wrap gap-1.5">
                        {(
                          [
                            ['auto', tr('通用自动识别', 'Auto-detect client')],
                            ['base64', tr('Shadowrocket 扫码', 'Scan with Shadowrocket')],
                            ['clash', 'Clash / Stash'],
                            ['singbox', 'sing-box'],
                            ['surge', 'Surge'],
                          ] as const
                        ).map(([fmt, label]) => (
                          <button
                            key={fmt}
                            type="button"
                            disabled={!canExport(availability, fmt)}
                            onClick={() => setQrFormat(fmt)}
                            className={`px-3 py-1 rounded-full font-medium cursor-pointer ${
                              qrFormat === fmt ? 'm-cocoa' : 'm-card border m-border m-muted hover:opacity-85'
                            }`}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                    </div>
                  </div>
                )}
              </div>
            )}

            <div className="m-card p-5 space-y-4 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-sm font-bold">{tr('专属订阅链接（自动识别客户端）', 'Personal subscription link (auto-detect client)')}</span>
                {Boolean(profile.portal_access & portal.reset) && (<button
                  type="button"
                  data-reset-token-btn="true"
                  disabled={portalActionsLocked}
                  onClick={onResetToken}
                  className="px-3 py-1.5 rounded-full border m-border flex items-center gap-1.5 cursor-pointer font-medium disabled:opacity-50"
                  style={{ color: 'var(--m-danger)' }}
                >
                  <RefreshCw size={13} /> {tr('重置泄露链接', 'Reset exposed link')}
                </button>)}
              </div>

              {canImport && canExport(availability, "auto") ? (
                <>
                  <div className="flex flex-wrap gap-2">
                    <input readOnly value={profile.sub_url} className="m-input w-full min-w-0 sm:flex-1 font-mono" />
                    <button
                      type="button"
                      onClick={() => copyLink('auto')}
                      className="px-4 py-2 rounded-full m-cocoa font-semibold flex items-center gap-1.5 cursor-pointer"
                    >
                      {copiedFmt === 'auto' ? <Check size={13} /> : <Copy size={13} />}
                      <span>{copiedFmt === 'auto' ? tr('已复制', 'Copied') : tr('复制通用订阅', 'Copy universal link')}</span>
                    </button>
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    <span className="m-muted">{tr('指定格式复制：', 'Copy in a specific format')}</span>
                    {([
                      ['clash', 'Clash / Mihomo'],
                      ['surge', tr('Surge 托管配置', 'Surge managed profile')],
                      ['singbox', 'sing-box JSON'],
                      ['base64', tr('Shadowrocket / 通用 Base64', 'Shadowrocket / standard Base64')],
                    ] as const).map(([key, label]) => (
                      <button
                        key={key}
                        type="button"
                        disabled={!canExport(availability, key)}
                        onClick={() => copyLink(key)}
                        className="px-3 py-1 rounded-full m-subtle cursor-pointer hover:opacity-80"
                      >
                        {copiedFmt === key ? tr('已复制', 'Copied') : label}
                      </button>
                    ))}
                  </div>
                </>
              ) : (
                <p className="m-muted">{tr('当前没有可复制或导入的订阅。', 'No subscription available to copy or import.')}</p>
              )}

              {Boolean(profile.portal_access & portal.template) && (
              <div className="pt-3 border-t m-border flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-2">
                  <span className="m-muted shrink-0">{tr('我的分流模板：', 'My routing template')}</span>
                  <SkinSelect
                    value={profile.preferred_template_id}
                    disabled={portalActionsLocked}
                    onChange={(v) => onSwitchTemplate(Number(v))}
                    options={[
                      { value: 0, label: tr('跟随套餐默认', 'Use plan default') },
                      ...profile.available_templates.map((t) => ({
                        value: t.id,
                        label: `${t.name} (${t.client_family})`,
                      })),
                    ]}
                    className="min-w-[180px]"
                    testId="user-template"
                  />
                </div>
                <span className="m-muted">{tr('切换后在客户端刷新订阅即自动套用新分组', 'Refresh your subscription in the client to apply the new groups.')}</span>
              </div>
              )}
            </div>

            <div className="m-card p-5 space-y-2.5 text-xs">
              <div className="flex items-center justify-between gap-2">
                <span className="text-sm font-bold flex items-center gap-1.5">
                  <ShieldCheck size={15} /> {tr('安全防泄露使用建议（校园网 / 公共 Wi-Fi 必看）', 'Privacy tips for campus networks and public Wi-Fi')}
                </span>
                <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-medium">{tr('完整订阅含分流规则（加密 DNS 随面板加固开关下发）', 'Full subscriptions include routing rules. Encrypted DNS depends on the panel\'s security settings.')}</span>
              </div>
              <div className="m-muted leading-relaxed space-y-1.5">
                <p>1. <strong>{tr('建议开启客户端 TUN（虚拟网卡）模式', 'Enable TUN mode in your client')}</strong>{tr('：Mihomo 订阅默认不强行改写整机路由（', '. Mihomo leaves system routing unchanged by default (')}<code>tun.enable: false</code>{tr('），sing-box 订阅由客户端宿主提供入站；仅用“系统代理”时，命令行、部分桌面软件、UDP 与系统 DNS 可能绕过代理。', '). For sing-box, the client handles inbound connections. With system proxy alone, command-line tools, some desktop apps, UDP traffic and system DNS may bypass the proxy.')}</p>
                <p>2. <strong>{tr('区分客户端格式', 'Check your client format')}</strong>{tr('：Shadowrocket / v2rayNG 等纯节点导入（Base64）只含节点列表，不含本面板的分流规则与 DNS 策略，请在对应客户端内开启本地分流规则。', '. Base64 subscriptions for Shadowrocket, v2rayNG and similar clients include only the node list. Enable routing and DNS rules in your client.')}</p>
                <p>3. <strong>{tr('禁止开启“允许局域网连接”', 'Keep “Allow LAN connections” off')}</strong>{tr('：保持仅本机回环监听，避免同网段设备扫描到本地代理端口；请勿在校园网内直连运行 BT/P2P 下载。', '. Listen only on localhost to keep the proxy port private. Avoid direct BitTorrent or P2P downloads on campus networks.')}</p>
                {profile.sub_url.startsWith('http://') && (
                  <p className="p-2.5 rounded-xl m-amber-pill">
                    {tr('提示：当前订阅链接为明文', 'Your subscription link uses unencrypted')} <code>http://</code>{tr('，校园网/公共网络环境下建议请管理员为面板开启 HTTPS 后再更新订阅。', '. On campus or public networks, ask your admin to enable HTTPS before refreshing your subscription.')}
                  </p>
                )}
              </div>
            </div>
          </div>
        )}
      </div>

      {/* U10: User Self-Service Password Change Modal */}
      <Modal
        open={pwdModalOpen}
        onClose={() => {
          if (!portalActionsLocked) setPwdModalOpen(false)
        }}
        title={tr('修改门户登录密码', 'Change user portal password')}
        subtitle={tr('密码修改后立即生效，不会影响已发放的代理节点与订阅链接', 'Your new password takes effect immediately. Existing nodes and subscription links stay the same.')}
        maxWidthClass="max-w-md"
        dataAttr="user-change-password"
      >
        <form onSubmit={onSubmitPasswordChange} className="space-y-3.5 text-xs">
          <div>
            <label className="block m-muted mb-1">{tr('当前密码', 'Current password')}</label>
            <input
              type="password"
              data-user-cur-pwd="true"
              required
              className="m-input w-full"
              value={curPwd}
              onChange={(e) => setCurPwd(e.target.value)}
              placeholder={tr('输入当前登录密码', 'Enter your current password')}
            />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('新密码 (至少 4 位)', 'New password (at least 4 characters)')}</label>
            <input
              type="password"
              data-user-new-pwd="true"
              required
              minLength={4}
              className="m-input w-full"
              value={newPwd}
              onChange={(e) => setNewPwd(e.target.value)}
              placeholder={tr('输入新密码', 'Enter new password')}
            />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('确认新密码', 'Confirm new password')}</label>
            <input
              type="password"
              data-user-confirm-pwd="true"
              required
              minLength={4}
              className="m-input w-full"
              value={confirmPwd}
              onChange={(e) => setConfirmPwd(e.target.value)}
              placeholder={tr('再次输入新密码', 'Re-enter the new password')}
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              disabled={portalActionsLocked}
              onClick={() => setPwdModalOpen(false)}
              className="px-4 py-2 rounded-xl m-subtle cursor-pointer disabled:opacity-50"
            >
              {tr('取消', 'Cancel')}
            </button>
            <button
              type="submit"
              data-user-save-pwd="true"
              disabled={portalActionsLocked}
              className="px-5 py-2 rounded-xl m-cocoa font-semibold cursor-pointer disabled:opacity-50"
            >
              {changingPwd ? tr('提交中...', 'Saving…') : tr('保存新密码', 'Save new password')}
            </button>
          </div>
        </form>
      </Modal>
    </div>
  )
}

export const UserApp: React.FC = () => (
  <ConfirmProvider>
    <UserPortalInner />
  </ConfirmProvider>
)
