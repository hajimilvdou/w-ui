import { tr } from '../../shared/language.ts'
import React, { useEffect, useRef, useState } from 'react'
import {
  Activity,
  ArrowRight,
  ArrowUpCircle,
  Bell,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  Database,
  Download,
  Edit3,
  Loader2,
  Palette,
  Plus,
  Power,
  RefreshCw,
  RotateCcw,
  Save,
  Server,
  Shield,
  ShieldCheck,
  Sliders,
  Sparkles,
  Trash2,
  Upload,
  X,
} from 'lucide-react'
import { apiFetch, isMasterRestartDisconnect } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { SplitPaneSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { clearSwrCache, fetchSwr, hasSwrCache, prefetchSwr, readSwrCache, writeSwrCache } from '@shared/swrCache'
import { SkinID } from '@shared/themes'
import { ProbeTargetModel, ToastFn } from '../types'
import { useListOrder } from '../useListOrder'
import { ProbeIntegrationsCard } from './ProbeIntegrationsCard'
import { ProbeTrafficValuePanel } from './ProbeTrafficValuePanel'
import { AlertSettingsPanel } from './AlertSettingsPanel'
import { agentReleaseRequest, masterReleaseRequest, releaseLabel, validDigest, type ReleaseCheck } from './settings/releaseCheck'
import { confirmedSettings, SettingsDraft } from './settings/settingsDraft'
import { SkinsPanel } from './settings/SkinsPanel'
import { SkinChange, SkinList, SkinWriter, skinsURL } from './settings/skinChanges'
import { SecurityAuditPanel } from './settings/SecurityAuditPanel'
import { BackupRestorePanel } from './settings/BackupRestorePanel'
import { SubIPCertStatus, SubIPCertWarningModal } from '../components/SubIPCertWarningModal'

export type SettingsSubTab = 'probe' | 'skins' | 'alerts' | 'security' | 'sub' | 'backup' | 'update'

interface SettingsPageProps {
  notify: ToastFn
  activePanelSkin?: SkinID
  activePanelNight?: boolean
  onApplyPanelSkin?: (id: SkinID, night?: boolean) => void
  onOpenCerts?: () => void
  initialTab?: SettingsSubTab
  onTabChange?: (tab: SettingsSubTab) => void
}

export const SettingsPage: React.FC<SettingsPageProps> = ({
  notify,
  activePanelSkin = 'classic',
  activePanelNight = false,
  onApplyPanelSkin,
  onOpenCerts,
  initialTab,
  onTabChange,
}) => {
  const confirm = useConfirm()
  const cachedSettings = readSwrCache<Record<string, string>>('./api/settings')
  const [tab, setTabState] = useState<SettingsSubTab>(initialTab || 'probe')
  const draftRef = useRef<SettingsDraft | null>(null)
  if (!draftRef.current) draftRef.current = new SettingsDraft(cachedSettings || {})
  const draft = draftRef.current
  const [settings, setSettings] = useState(() => draft.values)
  const [loadError, setLoadError] = useState(false)
  const [skinList, setSkinList] = useState(() => readSwrCache<SkinList>(skinsURL))
  const [skinWriter] = useState(() => new SkinWriter())
  const [savingSkin, setSavingSkin] = useState(false)
  const [skinLoadError, setSkinLoadError] = useState(false)
  const [targets, setTargets] = useState<ProbeTargetModel[]>(() => readSwrCache<ProbeTargetModel[]>('./api/probe-targets') || [])
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/settings'))
  const [saving, setSaving] = useState(false)
  const [togglingProbe, setTogglingProbe] = useState(false)
  const [purgingProbe, setPurgingProbe] = useState(false)
  const [ipCert, setIpCert] = useState<SubIPCertStatus | null>(null)
  const [ipCertModalOpen, setIpCertModalOpen] = useState(false)
  const [ipCertRetrying, setIpCertRetrying] = useState(false)

  useEffect(() => {
    if (initialTab && initialTab !== tab) {
      setTabState(initialTab)
    }
  }, [initialTab])

  useEffect(() => {
    if (tab !== 'sub') return
    apiFetch('./api/sub-ip-cert/status')
      .then((res) => setIpCert(res as SubIPCertStatus))
      .catch(() => {})
  }, [tab])

  const setTab = (next: SettingsSubTab) => {
    setTabState(next)
    onTabChange?.(next)
  }

  // Hot-update state
  const [sysVer, setSysVer] = useState<any>(() => readSwrCache('./api/system/version') ?? null)
  const [checkingUpdate, setCheckingUpdate] = useState(false)
  const [remoteRelease, setRemoteRelease] = useState<ReleaseCheck | null>(null)
  const releaseRef = useRef<AbortController | null>(null)
  const updateRepo = settings.system_update_repo ?? sysVer?.update_repo ?? 'hajimilvdou/w-ui'
  const updateManifest = settings.system_update_manifest_url ?? sysVer?.update_manifest_url ?? ''
  const masterRelease = remoteRelease && masterReleaseRequest(remoteRelease)
  const agentRelease = remoteRelease && agentReleaseRequest(remoteRelease)

  // --- 切换更新源后，中止旧请求并使旧确认框失效 ---
  useEffect(() => {
    setRemoteRelease(null)
    setCheckingUpdate(false)
    return () => {
      releaseRef.current?.abort()
      releaseRef.current = null
    }
  }, [updateRepo, updateManifest])

  const checkUpdate = async () => {
    releaseRef.current?.abort()
    const request = new AbortController()
    releaseRef.current = request
    const { signal } = request
    setRemoteRelease(null)
    setCheckingUpdate(true)
    try {
      const res = await apiFetch<ReleaseCheck>('./api/system/update/check', {
        method: 'POST',
        signal,
        body: JSON.stringify({
          repo: updateRepo.trim() || 'hajimilvdou/w-ui',
          manifest_url: updateManifest.trim(),
        }),
      }, () => !signal.aborted)
      if (signal.aborted) return
      setRemoteRelease(res)
      notify(`${releaseLabel(res)}（${res.latest_version}）`)
    } catch (err) {
      if (!signal.aborted) notify(err instanceof Error ? err.message : tr('检查更新失败', 'Failed to check for updates'), 'err')
    } finally {
      if (!signal.aborted) setCheckingUpdate(false)
    }
  }

  const [manualUrl, setManualUrl] = useState('')
  const [manualSha, setManualSha] = useState('')
  const [agentUrl, setAgentUrl] = useState('')
  const [agentSha, setAgentSha] = useState('')
  const [updatingMaster, setUpdatingMaster] = useState(false)
  const [updatingAgents, setUpdatingAgents] = useState(false)
  const [restartingMsg, setRestartingMsg] = useState('')
  const masterBinRef = useRef<HTMLInputElement | null>(null)
  const agentBinRef = useRef<HTMLInputElement | null>(null)
  const masterSwapBusyRef = useRef(false)
  const restartPollRef = useRef<number | null>(null)
  const restartRequestRef = useRef<AbortController | null>(null)
  const masterSwapBusy = updatingMaster || Boolean(restartingMsg)

  const stopRestartPoll = () => {
    restartRequestRef.current?.abort()
    restartRequestRef.current = null
    if (restartPollRef.current !== null) {
      window.clearTimeout(restartPollRef.current)
      restartPollRef.current = null
    }
  }

  const startRestartPoll = (previousID: string) => {
    stopRestartPoll()
    if (!previousID) {
      setRestartingMsg('')
      notify(tr('更新已提交，请在主控恢复后刷新页面确认版本', 'Update submitted. Refresh to verify the version once the master is back.'))
      return
    }
    const controller = new AbortController()
    restartRequestRef.current = controller
    const { signal } = controller
    const deadline = window.setTimeout(() => {
      stopRestartPoll()
      setRestartingMsg('')
      notify(tr('60 秒内未确认主控已恢复，请稍后刷新版本状态', 'Master recovery could not be confirmed within 60 seconds. Refresh the version status later.'), 'err')
    }, 60_000)
    signal.addEventListener('abort', () => window.clearTimeout(deadline), { once: true })

    const poll = async () => {
      if (signal.aborted) return
      try {
        const state = await apiFetch<{ instance_id?: string; master?: { version: string } }>(
          './api/system/version', { signal, cache: 'no-store' }, () => false,
        )
        if (!signal.aborted && state.master?.version && Boolean(state.instance_id) && state.instance_id !== previousID) {
          stopRestartPoll()
          window.location.reload()
          return
        }
      } catch {
        // 服务切换期间允许下一次轮询。
      }
      if (!signal.aborted) restartPollRef.current = window.setTimeout(poll, 1_000)
    }
    restartPollRef.current = window.setTimeout(poll, 1_000)
  }

  const submitMasterSwap = async (path: string, init: RequestInit, disconnectLabel: string): Promise<any | null> => {
    if (masterSwapBusyRef.current || restartingMsg) return null
    masterSwapBusyRef.current = true
    setUpdatingMaster(true)
    try {
      let previousID = ''
      try {
        const current = await apiFetch<{ instance_id?: string; can_hot_restart?: boolean }>(
          './api/system/version', { cache: 'no-store' }, () => false,
        )
        if (current.can_hot_restart) previousID = current.instance_id ?? ''
      } catch {
        // 正常更新回执仍可提供准确的实例标识。
      }

      try {
        return await apiFetch(path, init)
      } catch (err) {
        if (isMasterRestartDisconnect(err) && previousID) {
          setRestartingMsg(disconnectLabel)
          startRestartPoll(previousID)
        } else if (isMasterRestartDisconnect(err)) {
          notify(tr('更新回执中断，请刷新版本确认结果', 'Update response interrupted. Refresh to check the current version.'), 'err')
        } else {
          notify(err instanceof Error ? err.message : tr('主控操作失败', 'Master operation failed'), 'err')
        }
        return null
      }
    } finally {
      masterSwapBusyRef.current = false
      setUpdatingMaster(false)
    }
  }

  useEffect(() => {
    return () => {
      stopRestartPoll()
    }
  }, [])

  // New / editing probe target form
  const [ptName, setPtName] = useState('')
  const [ptHostPort, setPtHostPort] = useState('')
  const [ptType, setPtType] = useState<'tcping' | 'icmp'>('tcping')
  const [ptInterval, setPtInterval] = useState(30)
  const [editingTarget, setEditingTarget] = useState<ProbeTargetModel | null>(null)

  const loadVersion = async () => {
    try {
      setSysVer(await fetchSwr('./api/system/version'))
    } catch {
      // ignore
    }
  }

  const loadTargets = async () => {
    try {
      const pts = await fetchSwr<ProbeTargetModel[]>('./api/probe-targets')
      setTargets(pts || [])
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message, 'err')
    }
  }

  // --- 设置单独加载，避免等待皮肤或版本接口后用旧值覆盖刚保存的内容 ---
  const loadSettings = async () => {
    const url = './api/settings'
    setLoadError(false)
    try {
      const incoming = await fetchSwr<Record<string, string>>(url)
      setSettings(draft.refresh(readSwrCache(url) ?? incoming))
      setLoaded(true)
    } catch (err: any) {
      setLoadError(true)
      if (err?.name !== 'AbortError') notify(err.message, 'err')
    }
  }

  const loadSkins = async () => {
    setSkinLoadError(false)
    try {
      const incoming = await fetchSwr<SkinList>(skinsURL)
      setSkinList(readSwrCache<SkinList>(skinsURL) ?? incoming)
    } catch (err: any) {
      if (err?.name !== 'AbortError') {
        setSkinLoadError(true)
        notify(err.message, 'err')
      }
    }
  }

  const loadAll = async () => {
    await Promise.all([loadSettings(), loadSkins(), loadTargets(), loadVersion()])
  }

  useEffect(() => {
    loadAll()
  }, [])

  const setVal = (key: string, value: string) => {
    setSettings(draft.edit(key, value))
  }

  const publishSavedSettings = (
    confirmed: Record<string, string>,
    sent: Record<string, string> = confirmed,
  ) => {
    const url = './api/settings'
    const saved = readSwrCache<Record<string, string>>(url)
    if (saved) {
      writeSwrCache(url, { ...saved, ...confirmed })
    } else {
      clearSwrCache([url])
    }

    setSettings(draft.publish(confirmed, sent))
  }

  // --- 切换标签时仍由设置页持有写入状态，避免回到皮肤页后重复提交 ---
  const changeSkin = async (change: SkinChange): Promise<boolean> => {
    if (!skinList || savingSkin || purgingProbe || skinWriter.pending) return false
    setSavingSkin(true)
    try {
      const saved = await skinWriter.save(apiFetch, () => readSwrCache<SkinList>(skinsURL) ?? skinList, change)
      if (!saved) return false
      if (saved.fields) publishSavedSettings(saved.fields)
      if (saved.list) setSkinList(writeSwrCache(skinsURL, saved.list))
      return true
    } catch (err: any) {
      notify(err.message, 'err')
      // --- 处理其他管理员已切换、删除部分完成或回执丢失 ---
      clearSwrCache([skinsURL, './api/settings'])
      await Promise.all([loadSkins(), loadSettings()])
      return false
    } finally {
      setSavingSkin(false)
    }
  }

  const saveSettings = async (keys: readonly string[]): Promise<boolean> => {
    const payload = draft.begin(keys)
    if (!payload) return false
    if (!Object.keys(payload).length) {
      notify(tr('当前分组没有待保存的修改', 'No pending changes in this section'))
      return false
    }
    setSaving(true)
    const oldPath = window.location.pathname.replace(/\/+$/, '')
    try {
      const res = await apiFetch('./api/settings', {
        method: 'PUT',
        body: JSON.stringify(payload),
      })
      const confirmed = confirmedSettings(payload, res)
      if ('auto_firewall' in payload) clearSwrCache(['./api/nodes'])
      publishSavedSettings(confirmed, payload)
      notify(draft.hasEdits(keys) ? tr('已保存提交时的设置，之后的修改仍需保存', 'Submitted settings saved. Later changes still need saving.') : tr('系统设置已热重载生效', 'System settings applied'))
      if (payload.admin_path && res.admin_path && confirmed.admin_path !== oldPath) {
        notify(tr('后台安全路径已更新为 {0}，正在跳转...', 'Admin path changed to {0}. Redirecting…', confirmed.admin_path))
        setTimeout(() => {
          window.location.href = confirmed.admin_path + '/'
        }, 700)
      }
      return true
    } catch (err: any) {
      notify(err.message, 'err')
      return false
    } finally {
      draft.finish()
      setSaving(false)
    }
  }

  const addTarget = async () => {
    if (!ptName.trim() || !ptHostPort.trim()) {
      notify(tr('请输入监测点名称和目标地址', 'Enter a monitor name and target address'), 'err')
      return
    }
    try {
      await apiFetch('./api/probe-targets', {
        method: 'POST',
        body: JSON.stringify({
          Name: ptName.trim(),
          HostPort: ptHostPort.trim(),
          ProbeType: ptType,
          IntervalSec: Number(ptInterval) || 30,
        }),
      })
      notify(tr('探针监测目标已添加并即时热下发至所有 Agent', 'Monitoring target added and sent to all Agents'))
      setPtName('')
      setPtHostPort('')
      loadTargets()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const saveEditTarget = async () => {
    if (!editingTarget) return
    try {
      await apiFetch(`./api/probe-targets/${editingTarget.ID}`, {
        method: 'PUT',
        body: JSON.stringify({
          Name: editingTarget.Name,
          HostPort: editingTarget.HostPort,
          ProbeType: editingTarget.ProbeType,
          IntervalSec: Number(editingTarget.IntervalSec) || 30,
          Enabled: editingTarget.Enabled,
        }),
      })
      notify(tr('监测目标已更新并同步至全部 Agent', 'Monitoring target updated and synced to all Agents'))
      setEditingTarget(null)
      loadTargets()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const toggleTargetEnabled = async (pt: ProbeTargetModel) => {
    try {
      await apiFetch(`./api/probe-targets/${pt.ID}`, {
        method: 'PUT',
        body: JSON.stringify({ Enabled: !pt.Enabled }),
      })
      notify(pt.Enabled ? tr('已暂停监测「{0}」', 'Monitoring paused for “{0}”', pt.Name) : tr('已恢复监测「{0}」', 'Monitoring resumed for “{0}”', pt.Name))
      loadTargets()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const { move: moveTarget, saving: savingOrder } = useListOrder(
    './api/probe-targets', targets, setTargets, (target) => target.ID, loadTargets, notify,
  )

  const importPresetTargets = async (preset: 'cf_zstatic_cn' | 'cn_tcping' | 'cn_icmp' | 'global_tcping' | 'global_icmp') => {
    try {
      const res = await apiFetch<{ added: number }>('./api/probe-targets/presets', {
        method: 'POST',
        body: JSON.stringify({ preset }),
      })
      notify(res.added > 0 ? tr('已导入 {0} 条预设监测线路并立即同步探针主页与 Agent', 'Imported {0} preset routes and synced them to the status page and Agents', res.added) : tr('所选预设线路均已存在', 'All selected presets already exist'))
      loadTargets()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteTarget = async (id: number) => {
    try {
      await apiFetch(`./api/probe-targets/${id}`, { method: 'DELETE' })
      notify(tr('监测目标已移除并立即同步至探针主页', 'Monitoring target removed and status page updated'))
      loadTargets()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const probeEnabled = settings.probe_enabled === 'true'

  const toggleProbeModule = async (enable: boolean) => {
    setTogglingProbe(true)
    const nextVal = enable ? 'true' : 'false'
    try {
      await apiFetch('./api/settings', {
        method: 'PUT',
        body: JSON.stringify({ probe_enabled: nextVal }),
      })
      publishSavedSettings({ probe_enabled: nextVal })
      notify(
        enable
          ? tr('公开探针模块已开启并热生效（访问 / 即可查看，Agent 已自动恢复拨测）', 'Public status page enabled at /. Agents have resumed checks.')
          : tr('公开探针模块已关闭（/ 入口已切换为零指纹 404，Agent 已停止外部拨测与历史落库）', 'Public status page disabled. / now returns an empty 404. External checks and history collection stopped.'),
      )
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setTogglingProbe(false)
    }
  }

  const purgeProbeModule = async () => {
    const ok = await confirm({
      title: tr('关闭并彻底清理探针数据？', 'Disable the status page and delete its data?'),
      message: tr('将立即关闭公开探针模块、断开在线访客、清空所有历史延迟/硬件趋势表并删除全部自定义探针皮肤包。节点、用户与代理业务不受任何影响，日后随时可一键重新开启。', 'This immediately disables the public page, disconnects visitors and deletes all latency history, hardware trends and custom themes. Nodes, users and proxy services are unaffected. You can enable the page again later.'),
      confirmLabel: tr('确认清理并关闭', 'Delete data and disable'),
      danger: true,
    })
    if (!ok || savingSkin) return
    setPurgingProbe(true)
    try {
      const res = await apiFetch<{
        deleted_latency: number
        deleted_metrics: number
        deleted_skins: number
        skin_cleanup_incomplete?: boolean
      }>('./api/probe/purge', {
        method: 'POST',
      })
      publishSavedSettings({ probe_enabled: 'false', active_probe_skin: '' })
      if (res.skin_cleanup_incomplete) {
        notify(tr('探针已关闭，历史已清理，部分皮肤未清理完成', 'Status page disabled and history cleared. Some themes couldn\'t be removed.'), 'err')
      } else {
        notify(
          tr('已关闭探针并清理：延迟记录 {0} 条、趋势记录 {1} 条、自定义皮肤 {2} 套', 'Status page disabled. Deleted {0} latency records, {1} trend records and {2} custom themes.', res.deleted_latency || 0, res.deleted_metrics || 0, res.deleted_skins || 0),
        )
      }
      clearSwrCache([skinsURL])
      setSkinList(undefined)
      await loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setPurgingProbe(false)
    }
  }

  const tabs: { id: SettingsSubTab; label: string; icon: React.ReactNode }[] = [
    { id: 'probe', label: probeEnabled ? tr('探针设置', 'Status page') : tr('探针模块 (已关)', 'Status page (off)'), icon: <Activity className="w-4 h-4" /> },
    { id: 'skins', label: tr('皮肤外观', 'Appearance'), icon: <Palette className="w-4 h-4" /> },
    { id: 'alerts', label: tr('通知告警', 'Alerts'), icon: <Bell className="w-4 h-4" /> },
    { id: 'security', label: tr('安全设置', 'Security'), icon: <Shield className="w-4 h-4" /> },
    { id: 'sub', label: tr('订阅设置', 'Subscriptions'), icon: <Sliders className="w-4 h-4" /> },
    { id: 'backup', label: tr('数据备份', 'Backups'), icon: <Database className="w-4 h-4" /> },
    { id: 'update', label: tr('在线热更新', 'Online updates'), icon: <ArrowUpCircle className="w-4 h-4" /> },
  ]

  const prefetchSettingsSubTab = (id: SettingsSubTab) => {
    if (id === 'alerts') prefetchSwr(['./api/alerts/config', './api/alerts/events?limit=80'])
    else if (id === 'security') prefetchSwr(['./api/audit-logs?limit=15&offset=0'])
    else if (id === 'probe') prefetchSwr(['./api/nodes'])
  }

  return (
    <div className="space-y-5 w-full">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="inline-flex flex-wrap items-center gap-1.5 p-1.5 rounded-full m-card">
          {tabs.map((t) => (
            <button
              key={t.id}
              type="button"
              data-settings-tab={t.id}
              onMouseEnter={() => prefetchSettingsSubTab(t.id)}
              onFocus={() => prefetchSettingsSubTab(t.id)}
              onClick={() => setTab(t.id)}
              className={`inline-flex items-center gap-1.5 px-4 py-2 rounded-full text-[13px] font-medium transition cursor-pointer ${
                tab === t.id ? 'm-cocoa shadow-sm skin-nav-active' : 'm-muted hover:opacity-80'
              }`}
            >
              {t.icon}
              {t.label}
            </button>
          ))}
        </div>

        {onOpenCerts && (
          <button
            type="button"
            data-settings-open-certs="true"
            onClick={onOpenCerts}
            className="inline-flex items-center gap-2 px-4 py-2.5 rounded-2xl m-card border m-border text-[13px] font-semibold hover:opacity-85 transition cursor-pointer"
          >
            <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
            <span>{tr('域名接入与 SSL/TLS 证书管理', 'Domains and SSL/TLS certificates')}</span>
            <ArrowRight className="w-3.5 h-3.5 m-muted" />
          </button>
        )}
      </div>

      {!loaded && tab !== 'alerts' && tab !== 'backup' ? (
        loadError ? (
          <div role="alert" className="m-card p-5 flex items-center gap-3">
            {tr('设置加载失败，请重新读取后再编辑。', 'Failed to load settings. Reload before editing.')}
            <button type="button" onClick={loadSettings} className="m-cocoa rounded-xl px-3 py-1.5 cursor-pointer">{tr('重新加载', 'Reload')}</button>
          </div>
        ) : <SplitPaneSkeleton />
      ) : (
      <>
      {/* ==================== TAB 1: PROBE SETTINGS (OPTIONAL MODULE MASTER SWITCH + GLOBAL + TARGETS + INTEGRATIONS) ==================== */}
      {tab === 'probe' && (
        <div className="space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="probe">
          {/* Master Optional Probe Switch & Uninstall/Purge Card */}
          <div className="m-card p-6 space-y-4 border-2" style={{ borderColor: probeEnabled ? 'var(--m-teal)' : 'var(--m-border)' }}>
            <div className="flex flex-wrap items-center justify-between gap-4">
              <div className="space-y-1">
                <div className="flex flex-wrap items-center gap-2.5">
                  <Activity className="w-5 h-5" style={{ color: probeEnabled ? 'var(--m-teal)' : 'var(--m-muted)' }} />
                  <span className="text-base font-bold">{tr('可选模块：公开探针与多线路延迟拨测', 'Optional public status page and latency checks')}</span>
                  <span
                    data-probe-status-badge="true"
                    className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${
                      probeEnabled ? 'm-teal-pill' : 'm-subtle m-muted border m-border'
                    }`}
                  >
                    {probeEnabled ? tr('已启用 · 运行中', 'Enabled · Running') : tr('已关闭 · 纯代理面板模式', 'Off · Proxy panel only')}
                  </span>
                </div>
                <div className="text-xs m-muted max-w-2xl leading-relaxed">
                  {probeEnabled
                    ? tr('当前已对外开放公开探针首页 /、实时 WebSocket 推送、历史趋势入库与 Agent 多线路 TCPing/ICMP 拨测。随时可一键关闭切换回纯代理模式。', 'The public page at /, live WebSocket updates, history and Agent TCP/ICMP checks are active. Turn them off at any time.')
                    : tr('默认关闭以保持极致隐蔽与低占用：公开探针 / 与全部 /api/probe/* 接口均返回零指纹静默 404，后台停止历史时序写盘，Agent 自动停跑外部拨测（仅保留极轻量节点心跳与代理管理）。', 'Off by default. The root page / and all /api/probe/* endpoints return an empty 404. Agents stop external checks and history collection. Only heartbeats and proxy management remain active.')}
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-2.5">
                <button
                  type="button"
                  data-probe-master-toggle="true"
                  disabled={togglingProbe || purgingProbe || savingSkin}
                  onClick={() => toggleProbeModule(!probeEnabled)}
                  className={`inline-flex items-center gap-1.5 px-4 py-2 rounded-xl font-semibold transition cursor-pointer disabled:opacity-50 ${
                    probeEnabled ? 'm-subtle border m-border hover:opacity-85' : 'm-cocoa shadow-sm'
                  }`}
                >
                  {togglingProbe ? <Loader2 className="w-4 h-4 animate-spin" /> : <Power className="w-4 h-4" />}
                  <span>{probeEnabled ? tr('关闭探针模块', 'Disable status page') : tr('一键开启探针模块', 'Enable status page')}</span>
                </button>
                <button
                  type="button"
                  data-probe-purge-btn="true"
                  disabled={togglingProbe || purgingProbe || savingSkin}
                  onClick={purgeProbeModule}
                  className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl border border-red-400/40 text-red-500 hover:bg-red-500/10 font-medium transition cursor-pointer disabled:opacity-50"
                  title={tr('关闭探针并清空全部历史延迟、趋势表及自定义探针皮肤', 'Disable the status page and delete all latency history, trends and custom status page themes')}
                >
                  {purgingProbe ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Trash2 className="w-3.5 h-3.5" />}
                  <span>{tr('卸载 / 清空探针数据', 'Disable and clear data')}</span>
                </button>
              </div>
            </div>

            {!probeEnabled && (
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 pt-1">
                <div className="p-3.5 rounded-2xl m-subtle space-y-1">
                  <div className="font-semibold text-xs">{tr('零暴露伪装', 'Private by default')}</div>
                  <div className="text-[11.5px] m-muted">{tr('根路径', 'Root path')} <code>/</code>、<code>/api/probe/*</code> {tr('与', 'and')} <code>/ws/probe</code> {tr('全部返回空壳 404，不暴露任何探针特征。', 'return an empty 404 with no status page details.')}</div>
                </div>
                <div className="p-3.5 rounded-2xl m-subtle space-y-1">
                  <div className="font-semibold text-xs">{tr('零后台开销', 'Lower background usage')}</div>
                  <div className="text-[11.5px] m-muted">{tr('Agent 自动停止 30s 三网拨测且心跳降频至 10s，SQLite 零时序写入，极省小鸡 CPU 与磁盘。', 'Agents stop the 30-second carrier checks and send heartbeats every 10 seconds. SQLite stops recording trend data to save CPU and disk space.')}</div>
                </div>
                <div className="p-3.5 rounded-2xl m-subtle space-y-1">
                  <div className="font-semibold text-xs">{tr('随时即插即用', 'Enable at any time')}</div>
                  <div className="text-[11.5px] m-muted">{tr('无需重装或重启服务，点击上方「一键开启探针模块」或运行安装脚本', 'No reinstall or restart needed. Select Enable status page above or run the installer with')} <code>--with-probe</code> {tr('即可秒开。', 'to activate it.')}</div>
                </div>
              </div>
            )}
          </div>

          {probeEnabled && (
          <>
          {/* Basic Probe Branding, Default View/Sort, Cadence, Privacy Toggles & Access Lock */}
          <div className="m-card p-6 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-base font-bold">{tr('公共探针站点外观、采集频率与隐私展示', 'Status page appearance, refresh interval and privacy')}</div>
                <div className="text-xs m-muted mt-0.5">
                  {tr('配置公共探针', 'Set the public status page')} <code>/</code> {tr('的标题、副标题、图标、默认视图排序、全局 WSS 采集频率与公开隐私项，保存后立即通过 WebSocket 热生效。', 'title, subtitle, icon, default view, sorting, WSS interval and privacy options. Changes are sent over WebSocket as soon as you save.')}
                </div>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 items-end">
              <div>
                <label className="block m-muted mb-1.5">{tr('站点标题 (勿含代理词)', 'Site title (avoid proxy-related terms)')}</label>
                <input
                  className="m-input w-full"
                  placeholder="Server Monitor"
                  value={settings.probe_site_title ?? 'Server Monitor'}
                  onChange={(e) => setVal('probe_site_title', e.target.value)}
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('站点副标题 / 简介 (可选)', 'Subtitle or description (optional)')}</label>
                <input
                  className="m-input w-full"
                  placeholder={tr('如：全球基础设施实时状态大盘', 'e.g. Global infrastructure status')}
                  value={settings.probe_subtitle ?? ''}
                  onChange={(e) => setVal('probe_subtitle', e.target.value)}
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('自定义 Favicon 图标 URL (可选)', 'Custom favicon URL (optional)')}</label>
                <input
                  className="m-input w-full font-mono"
                  placeholder="https://example.com/favicon.svg"
                  value={settings.probe_favicon_url ?? ''}
                  onChange={(e) => setVal('probe_favicon_url', e.target.value)}
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('自定义页脚版权文案 (可选)', 'Custom footer text (optional)')}</label>
                <input
                  className="m-input w-full"
                  placeholder={tr('如：Powered by Infrastructure Status', 'e.g. Powered by Infrastructure Status')}
                  value={settings.probe_footer_text ?? ''}
                  onChange={(e) => setVal('probe_footer_text', e.target.value)}
                />
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 items-end">
              <div>
                <label className="block m-muted mb-1.5">{tr('访客默认视图模式', 'Default visitor view')}</label>
                <SkinSelect
                  value={settings.probe_default_view || 'grid'}
                  onChange={(v) => setVal('probe_default_view', v)}
                  options={[
                    { value: 'grid', label: tr('网格卡片 (Grid)', 'Card grid') },
                    { value: 'wide', label: tr('宽屏大卡 (Wide)', 'Wide cards') },
                    { value: 'ring', label: tr('环形仪表盘 (Ring)', 'Ring gauges') },
                    { value: 'table', label: tr('高密度表格 (Table)', 'Compact table') },
                    { value: 'map', label: tr('全球地图分布 (Map)', 'World map') },
                  ]}
                  className="w-full"
                  testId="probe-default-view"
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('访客默认节点排序', 'Default server order')}</label>
                <SkinSelect
                  value={settings.probe_default_sort || 'default'}
                  onChange={(v) => setVal('probe_default_sort', v)}
                  options={[
                    { value: 'default', label: tr('按后台自定义顺序', 'Custom order') },
                    { value: 'cpu', label: tr('按 CPU 占用降序', 'CPU usage, highest first') },
                    { value: 'mem', label: tr('按内存占用降序', 'Memory usage, highest first') },
                    { value: 'speed', label: tr('按实时总带宽降序', 'Live bandwidth, highest first') },
                    { value: 'traffic', label: tr('按月度已用流量降序', 'Monthly data usage, highest first') },
                  ]}
                  className="w-full"
                  testId="probe-default-sort"
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('默认展示语言', 'Default language')}</label>
                <SkinSelect
                  value={settings.probe_default_lang || 'zh'}
                  onChange={(v) => setVal('probe_default_lang', v)}
                  options={[
                    { value: 'zh', label: tr('简体中文', 'Simplified Chinese') },
                    { value: 'en', label: 'English' },
                  ]}
                  className="w-full"
                  testId="probe-default-lang"
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('全局 WSS 实时推送间隔', 'Global WSS update interval')}</label>
                <SkinSelect
                  value={settings.probe_ws_interval_sec || '2'}
                  onChange={(v) => setVal('probe_ws_interval_sec', v)}
                  options={[
                    { value: '1', label: tr('1 秒（极速实时）', '1 second (fastest)') },
                    { value: '2', label: tr('2 秒（推荐均衡）', '2 seconds (recommended)') },
                    { value: '3', label: tr('3 秒（低负载）', '3 seconds (lower load)') },
                    { value: '5', label: tr('5 秒（省流量）', '5 seconds (less data)') },
                  ]}
                  className="w-full"
                  testId="probe-ws-interval"
                />
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 items-end">
              <div className="sm:col-span-2">
                <label className="block m-muted mb-1.5">{tr('顶部状态公告横幅（可选，留空隐藏）', 'Status banner (optional, leave blank to hide)')}</label>
                <input
                  className="m-input w-full"
                  placeholder={tr('如：香港与东京线路已完成 BBR 优化维护', 'e.g. BBR maintenance completed on Hong Kong and Tokyo routes')}
                  value={settings.probe_announcement ?? ''}
                  onChange={(e) => setVal('probe_announcement', e.target.value)}
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('探针访问口令 (留空=完全公开)', 'Status page passcode (blank for public access)')}</label>
                <input
                  type="password"
                  className="m-input w-full font-mono"
                  placeholder={tr('留空不设密码', 'Leave blank for no password')}
                  value={settings.probe_access_password ?? ''}
                  onChange={(e) => setVal('probe_access_password', e.target.value)}
                />
              </div>
              <div>
                <label className="block m-muted mb-1.5">{tr('延迟 / 趋势历史留存 (天)', 'Latency and trend retention (days)')}</label>
                <div className="grid grid-cols-2 gap-2">
                  <div className="relative">
                    <span className="absolute left-2.5 top-1/2 -translate-y-1/2 text-[10.5px] m-muted pointer-events-none">{tr('延迟', 'Latency')}</span>
                    <input
                      type="number"
                      min={1}
                      max={30}
                      className="m-input w-full font-mono pl-11"
                      title={tr('延迟样本保留天数', 'Days to keep latency samples')}
                      value={settings.probe_latency_retention_days ?? '7'}
                      onChange={(e) => setVal('probe_latency_retention_days', e.target.value)}
                    />
                  </div>
                  <div className="relative">
                    <span className="absolute left-2.5 top-1/2 -translate-y-1/2 text-[10.5px] m-muted pointer-events-none">{tr('趋势', 'Trends')}</span>
                    <input
                      type="number"
                      min={1}
                      max={30}
                      className="m-input w-full font-mono pl-11"
                      title={tr('1分钟历史趋势保留天数', 'Days to keep one-minute trend data')}
                      value={settings.probe_metrics_retention_days ?? '7'}
                      onChange={(e) => setVal('probe_metrics_retention_days', e.target.value)}
                    />
                  </div>
                </div>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3 pt-1">
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  data-toggle-probe-billing="true"
                  checked={settings.probe_show_billing === 'true'}
                  onChange={(e) => setVal('probe_show_billing', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('公开显示 VPS 续费价格与资产概览', 'Show VPS renewal prices and asset overview')}</span>
              </label>
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  data-toggle-probe-expire="true"
                  checked={settings.probe_show_expire !== 'false'}
                  onChange={(e) => setVal('probe_show_expire', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('公开显示服务器到期时间与剩余天数', 'Show expiry dates and days remaining')}</span>
              </label>
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  data-toggle-probe-traffic="true"
                  checked={settings.probe_show_traffic !== 'false'}
                  onChange={(e) => setVal('probe_show_traffic', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('公开显示月流量配额进度与重置日', 'Show monthly usage, allowances and reset days')}</span>
              </label>
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  data-toggle-probe-carriers="true"
                  checked={settings.probe_show_carriers !== 'false'}
                  onChange={(e) => setVal('probe_show_carriers', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('首页卡片显示三网多线延迟方格', 'Show carrier latency tiles on home page cards')}</span>
              </label>
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  checked={settings.probe_show_specs !== 'false'}
                  onChange={(e) => setVal('probe_show_specs', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('公开显示操作系统、CPU 型号与内核信息', 'Show OS, CPU model and kernel details')}</span>
              </label>
              <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
                <input
                  type="checkbox"
                  checked={settings.probe_show_ip_flags !== 'false'}
                  onChange={(e) => setVal('probe_show_ip_flags', e.target.checked ? 'true' : 'false')}
                />
                <span>{tr('公开显示 V4 / V6 网络栈标识', 'Show IPv4 / IPv6 badges')}</span>
              </label>
            </div>

            <button
              type="button"
              disabled={saving}
              onClick={() =>
                saveSettings([
                  'probe_site_title',
                  'probe_subtitle',
                  'probe_favicon_url',
                  'probe_footer_text',
                  'probe_show_billing',
                  'probe_show_expire',
                  'probe_show_traffic',
                  'probe_show_carriers',
                  'probe_show_specs',
                  'probe_show_ip_flags',
                  'probe_latency_retention_days',
                  'probe_metrics_retention_days',
                  'probe_default_view',
                  'probe_default_sort',
                  'probe_default_lang',
                  'probe_ws_interval_sec',
                  'probe_announcement',
                  'probe_access_password',
                ])
              }
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-60"
            >
              <Save className="w-3.5 h-3.5" />
              {tr('保存探针全局设置', 'Save global status page settings')}
            </button>
          </div>

          {/* Server Asset Valuation, FX Rates & Per-Node Traffic Quota / Calibration / Value Console */}
          <ProbeTrafficValuePanel
            settings={settings}
            setVal={setVal}
            saveSettings={saveSettings}
            saving={saving}
            notify={notify}
          />

          {/* Multi-Carrier & Global Probe Targets (TCPing + ICMP — Strictly Synced 1:1 with Public Homepage) */}
          <div className="m-card p-6 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-sm font-bold">{tr('全局多线路延迟监测目标（与公共探针主页严格 1:1 实时同步）', 'Global latency targets (synced with the public status page)')}</div>
                <div className="text-xs m-muted mt-0.5">
                  {tr('新增、编辑、暂停、排序或删除目标后将立即清理旧缓存并热同步至探针主页与所有 Agent；如需针对某台服务器单独指定监测目标，可在「服务器管理 → 编辑」中覆盖。', 'Adding, editing, pausing, reordering or removing targets clears the cache and syncs the status page and all Agents. To override targets for an individual server, go to Servers → Edit.')}
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => importPresetTargets('cf_zstatic_cn')}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Sparkles className="w-3 h-3" />
                  <span>{tr('导入 CF 双栈三网', 'Import Cloudflare dual-stack carrier targets')}</span>
                </button>
                <button
                  type="button"
                  onClick={() => importPresetTargets('cn_tcping')}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
                >
                  <Sparkles className="w-3 h-3" />
                  <span>{tr('广东三网 TCP', 'Guangdong carrier TCP')}</span>
                </button>
                <button
                  type="button"
                  onClick={() => importPresetTargets('cn_icmp')}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
                >
                  <Sparkles className="w-3 h-3" />
                  <span>{tr('三网 ICMP', 'Carrier ICMP')}</span>
                </button>
                <button
                  type="button"
                  onClick={() => importPresetTargets('global_tcping')}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
                >
                  <Sparkles className="w-3 h-3" />
                  <span>{tr('国际 TCP', 'International TCP')}</span>
                </button>
                <button
                  type="button"
                  onClick={() => importPresetTargets('global_icmp')}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
                >
                  <Sparkles className="w-3 h-3" />
                  <span>{tr('国际 ICMP', 'International ICMP')}</span>
                </button>
              </div>
            </div>

            <div className="flex flex-wrap gap-2 items-center">
              <input
                className="m-input w-40"
                placeholder={tr('名称 (如: 河南电信)', 'Name (e.g. Henan Telecom)')}
                value={ptName}
                onChange={(e) => setPtName(e.target.value)}
              />
              <SkinSelect
                value={ptType}
                onChange={(v) => setPtType(v === 'icmp' ? 'icmp' : 'tcping')}
                options={[
                  { value: 'tcping', label: 'TCPing' },
                  { value: 'icmp', label: 'ICMP Ping' },
                ]}
                className="w-32"
                testId="probe-target-type"
              />
              <input
                className="m-input w-64 font-mono"
                placeholder={ptType === 'icmp' ? tr('IP 或域名 (如: 1.1.1.1)', 'IP or domain (e.g. 1.1.1.1)') : tr('host[:port] (不填端口默认 :443)', 'host[:port] (default :443)')}
                value={ptHostPort}
                onChange={(e) => setPtHostPort(e.target.value)}
              />
              <input
                type="number"
                className="m-input w-24 font-mono"
                value={ptInterval}
                onChange={(e) => setPtInterval(Number(e.target.value))}
                placeholder={tr('间隔(s)', 'Interval (s)')}
              />
              <button
                type="button"
                onClick={addTarget}
                className="inline-flex items-center gap-1 px-4 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer"
              >
                <Plus className="w-3.5 h-3.5" />
                {tr('添加目标', 'Add target')}
              </button>
            </div>

            {editingTarget && (
              <div className="p-4 rounded-2xl m-subtle border m-border flex flex-wrap items-center gap-2">
                <span className="text-xs font-semibold">{tr('编辑目标：', 'Editing target:')}</span>
                <input
                  className="m-input w-36"
                  value={editingTarget.Name}
                  onChange={(e) => setEditingTarget({ ...editingTarget, Name: e.target.value })}
                />
                <SkinSelect
                  value={editingTarget.ProbeType || 'tcping'}
                  onChange={(v) => setEditingTarget({ ...editingTarget, ProbeType: v })}
                  options={[
                    { value: 'tcping', label: 'TCPing' },
                    { value: 'icmp', label: 'ICMP' },
                  ]}
                  className="w-28"
                  testId="edit-probe-target-type"
                />
                <input
                  className="m-input w-56 font-mono"
                  value={editingTarget.HostPort}
                  onChange={(e) => setEditingTarget({ ...editingTarget, HostPort: e.target.value })}
                />
                <input
                  type="number"
                  className="m-input w-20 font-mono"
                  value={editingTarget.IntervalSec}
                  onChange={(e) => setEditingTarget({ ...editingTarget, IntervalSec: Number(e.target.value) || 30 })}
                />
                <button
                  type="button"
                  onClick={saveEditTarget}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                >
                  <Check className="w-3.5 h-3.5" />
                  {tr('保存', 'Save')}
                </button>
                <button
                  type="button"
                  onClick={() => setEditingTarget(null)}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer"
                >
                  <X className="w-3.5 h-3.5" />
                  {tr('取消', 'Cancel')}
                </button>
              </div>
            )}

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5" data-probe-targets-grid="true">
              {targets.map((pt, idx) => (
                <div
                  key={pt.ID}
                  data-probe-target-item={pt.Name}
                  className={`flex items-center justify-between gap-2 px-3.5 py-2.5 rounded-xl m-subtle border m-border ${
                    pt.Enabled ? '' : 'opacity-55'
                  }`}
                >
                  <div className="min-w-0">
                    <div className="flex items-center gap-1.5">
                      <span className="font-semibold truncate">{pt.Name}</span>
                      <span
                        className="px-1.5 py-0.5 rounded text-[9.5px] font-mono uppercase shrink-0"
                        style={{
                          background: pt.ProbeType === 'icmp' ? 'var(--m-teal-soft)' : 'var(--m-rose-soft)',
                          color: pt.ProbeType === 'icmp' ? 'var(--m-teal)' : 'var(--m-rose)',
                        }}
                      >
                        {pt.ProbeType || 'tcping'}
                      </span>
                    </div>
                    <div className="font-mono text-[10.5px] m-muted truncate mt-0.5">
                      {pt.HostPort} {tr('· 每', '· Every')} {pt.IntervalSec}s
                    </div>
                  </div>
                  <div className="flex items-center gap-0.5 shrink-0">
                    <button
                      type="button"
                      onClick={() => moveTarget(idx, -1)}
                      disabled={savingOrder || idx === 0}
                      className="p-1 rounded hover:opacity-80 disabled:opacity-30 cursor-pointer"
                      title={tr('上移', 'Move up')}
                    >
                      <ChevronUp className="w-3.5 h-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => moveTarget(idx, 1)}
                      disabled={savingOrder || idx === targets.length - 1}
                      className="p-1 rounded hover:opacity-80 disabled:opacity-30 cursor-pointer"
                      title={tr('下移', 'Move down')}
                    >
                      <ChevronDown className="w-3.5 h-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => toggleTargetEnabled(pt)}
                      className="px-1.5 py-0.5 rounded text-[10px] font-medium m-card border m-border cursor-pointer"
                      title={pt.Enabled ? tr('点击暂停', 'Click to pause') : tr('点击启用', 'Click to enable')}
                    >
                      {pt.Enabled ? tr('启用', 'Enable') : tr('暂停', 'Pause')}
                    </button>
                    <button
                      type="button"
                      onClick={() => setEditingTarget({ ...pt })}
                      className="p-1 rounded m-muted hover:opacity-80 cursor-pointer"
                      title={tr('编辑', 'Edit')}
                    >
                      <Edit3 className="w-3.5 h-3.5" />
                    </button>
                    <button
                      type="button"
                      onClick={() => deleteTarget(pt.ID)}
                      className="p-1 text-red-500 cursor-pointer"
                      title={tr('删除', 'Delete')}
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          </div>

          {/* P2.2 & P2.3: Status SVG Badge, Summary JSON API, PWA & iOS Scriptable Generator */}
          <ProbeIntegrationsCard
            probeDomain={settings.probe_domain}
            siteTitle={settings.probe_site_title}
            hasPassword={Boolean((settings.probe_access_password || '').trim())}
            notify={notify}
          />
          </>
          )}
        </div>
      )}

      {/* ==================== TAB 2: SKIN APPEARANCE (8 BUILT-IN SKINS + CUSTOM SKIN UPLOAD) ==================== */}
      {tab === 'skins' && !skinList && (
        skinLoadError
          ? <button type="button" onClick={loadSkins} className="m-cocoa rounded-xl px-3 py-1.5 cursor-pointer">{tr('重新加载皮肤', 'Reload themes')}</button>
          : <div className="m-muted">{tr('正在加载皮肤…', 'Loading themes…')}</div>
      )}
      {tab === 'skins' && skinList && (
        <SkinsPanel
          settings={settings}
          skins={skinList.skins}
          activeSkinId={skinList.active_skin_id}
          changeSkin={changeSkin}
          busy={savingSkin || purgingProbe}
          activePanelSkin={activePanelSkin}
          activePanelNight={activePanelNight}
          onApplyPanelSkin={onApplyPanelSkin}
          notify={notify}
        />
      )}

      {/* ==================== TAB 3: ALERTS (U11 PROBE + SUBSCRIBER ALERTS) ==================== */}
      {tab === 'alerts' && <AlertSettingsPanel notify={notify} />}

      {/* ==================== TAB 4: SECURITY + PASSWORD + AUDIT LOG (U1 + U3) ==================== */}
      {tab === 'security' && (
        <div className="space-y-5">
          <section className="m-card p-5 space-y-3">
            <div className="flex items-center justify-between flex-wrap gap-3">
              <label className="inline-flex items-center gap-2 font-semibold">
                <input type="checkbox" checked={settings.auto_firewall === 'true'}
                  onChange={e => setVal('auto_firewall', String(e.target.checked))} />
                {tr('自动管理节点端口', 'Manage node ports automatically')}
              </label>
              <button type="button" disabled={saving} className="m-cocoa rounded-xl px-4 py-2 text-sm"
                onClick={() => void saveSettings(['auto_firewall'])}>{tr('保存端口设置', 'Save port settings')}</button>
            </div>
            <p className="m-muted text-sm leading-relaxed">{tr('节点监听后按需放行，停用、关闭托管或卸载时回收面板创建的规则。关闭后可能影响连接。云安全组需单独配置。', 'Allow ports when nodes start listening. W-UI removes its rules when you disable nodes, turn off management or uninstall. This may interrupt connections. Configure cloud security groups separately.')}</p>
            <p className="m-muted text-xs">{tr('单台服务器可在「服务器 → 网络诊断」单独设置，优先于此处。远程服务器需要同步更新 Agent。', 'Override individual servers under Servers → Network diagnostics. Update remote Agents first.')}</p>
          </section>
        <SecurityAuditPanel
          settings={settings}
          setVal={setVal}
          saving={saving}
          saveSettings={saveSettings}
          notify={notify}
          onOpenCerts={onOpenCerts}
        />
        </div>
      )}

      {/* ==================== TAB 5: SUBSCRIPTION SETTINGS ==================== */}
      {tab === 'sub' && (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-5 text-[13px] w-full min-h-[540px] items-start" data-settings-panel="sub">
          <div className="lg:col-span-8 m-card p-6 space-y-5">
            <div>
              <div className="text-base font-bold">{tr('全局订阅编译与防探测策略', 'Subscription settings and access controls')}</div>
              <div className="text-xs m-muted mt-1">
                {tr('控制 Clash / Mihomo / sing-box / v2rayN / Shadowrocket 订阅编译器的全局行为与防泄露策略。', 'Configure how Clash, Mihomo, sing-box, v2rayN and Shadowrocket subscriptions are generated and protected.')}
              </div>
            </div>
            <div className="space-y-3">
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_global_enabled !== 'false'}
                  onChange={(e) => setVal('sub_global_enabled', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold">{tr('启用全局订阅下发服务 (/s/<token>)', 'Enable subscriptions (/s/<token>)')}</div>
                  <div className="text-xs m-muted mt-0.5">{tr('关闭后所有订阅链接将立即暂停响应，适合紧急维护期间临时止损', 'Turning this off immediately disables all subscription URLs during maintenance.')}</div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_hardened_security !== 'false'}
                  onChange={(e) => setVal('sub_hardened_security', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold flex flex-wrap items-center gap-1.5">
                    <span>{tr('防 DNS 泄露与全链路加密加固', 'DNS leak protection and encryption')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-medium">{tr('默认开启 · 校园网推荐', 'On by default · Recommended for campus networks')}</span>
                  </div>
                  <div className="text-xs m-muted mt-0.5 leading-relaxed">
                    {tr('Clash/Mihomo 启用', 'Clash/Mihomo enables')} <code>respect-rules</code> {tr('+ 按规则分流的纯 IP 加密 DoH、', 'with rule-based DoH via IP addresses,')}<code>sniffer</code> {tr('域名嗅探、规则集走主组下载、', 'for domain detection, rule downloads through the main group,')}<code>bind-address: 127.0.0.1</code>、<code>global-client-fingerprint: chrome</code> {tr('与预置 TUN 参数（默认', 'and preset TUN settings (default')} <code>tun.enable: false</code>{tr('）；sing-box 补全分类型加密 DNS、', '). sing-box adds encrypted DNS by type,')}<code>sniff</code> {tr('与末尾', 'and a final')} <code>resolve</code>{tr('；Surge 禁用系统默认 DNS 并在 UDP 不支持时拒绝（Base64 仅下发节点，不受此开关控制）', '. Surge disables system DNS and rejects unsupported UDP. Base64 contains only nodes and is unaffected.')}
                  </div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_block_quic !== 'false'}
                  onChange={(e) => setVal('sub_block_quic', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold flex flex-wrap items-center gap-1.5">
                    <span>{tr('封锁 UDP/443 (QUIC / HTTP3) 防止明文 SNI 泄露', 'Block UDP/443 (QUIC / HTTP3) to limit plaintext SNI exposure')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-medium">{tr('默认开启', 'On by default')}</span>
                  </div>
                  <div className="text-xs m-muted mt-0.5 leading-relaxed">
                    {tr('在国内直连域名段之后对海外目标拦截 UDP/443（Mihomo/Surge）或已嗅探的 QUIC（sing-box），促使海外浏览回落至代理隧道内的 TCP/443；未命中前置直连域名的纯 IP UDP/443 在 Mihomo/Surge 中同样会被拦截', 'After direct-routing rules for local domains, Mihomo and Surge block UDP/443 and sing-box blocks detected QUIC for overseas destinations. Browsers can fall back to TCP/443 over the proxy. Mihomo and Surge also block IP-only UDP/443 traffic without a matching direct rule.')}
                  </div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_ip_cert_enabled !== 'false'}
                  onChange={(e) => setVal('sub_ip_cert_enabled', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold flex flex-wrap items-center gap-1.5">
                    <span>{tr('自动申请 Let\'s Encrypt 裸公网 IP 正规 HTTPS 证书', 'Request a Let\'s Encrypt HTTPS certificate for the public IP')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-medium">{tr('默认开启 · 免域名', 'On by default · No domain needed')}</span>
                  </div>
                  <div className="text-xs m-muted mt-0.5 leading-relaxed">
                    {tr('未绑定正式域名时，通过临时 80 端口自动申请免费公网 IP 证书（每 6.7 天自动续签）并自动将明文 HTTP 307 跳转至绿锁 HTTPS；绑定正式域名 HTTPS 后自动停用。NAT 无 80 端口机器可在此关闭', 'Without a domain, the server uses port 80 to obtain a free IP certificate, renews it every 6.7 days and redirects HTTP to HTTPS with a 307 response. Domain HTTPS disables this feature. Turn it off if NAT blocks port 80.')}
                  </div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_force_https === 'true'}
                  onChange={(e) => setVal('sub_force_https', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold flex flex-wrap items-center gap-1.5">
                    <span>{tr('强制仅允许 HTTPS 加密拉取订阅', 'Require HTTPS for subscriptions')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-amber-pill font-medium">{tr('防明文截获', 'Prevent plaintext interception')}</span>
                  </div>
                  <div className="text-xs m-muted mt-0.5 leading-relaxed">
                    {tr('开启后拒绝所有明文 HTTP 订阅请求（直接返回静默 404，不再跳转），防止校园网/公共 Wi-Fi 网关明文抓取订阅节点表。在正式域名 HTTPS 或自动公网 IP 证书生效后即可安全开启', 'Reject HTTP subscription requests with a blank 404 instead of redirecting, reducing exposure on campus networks and public Wi-Fi. Enable this after HTTPS works for your domain or public IP.')}
                  </div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_block_browser === 'true'}
                  onChange={(e) => setVal('sub_block_browser', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold">{tr('禁止普通浏览器直接访问订阅链接', 'Block direct browser access to subscriptions')}</div>
                  <div className="text-xs m-muted mt-0.5">{tr('仅允许代理客户端 UA 拉取订阅，防止好友把链接发在聊天框被爬虫预览泄露', 'Allow only proxy client user agents to reduce exposure through automatic chat link previews')}</div>
                </div>
              </label>
              <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={settings.sub_skip_valid_ca_pin !== 'false'}
                  onChange={(e) => setVal('sub_skip_valid_ca_pin', e.target.checked ? 'true' : 'false')}
                />
                <div>
                  <div className="font-semibold">{tr('合法 CA 证书节点自动跳过指纹固定 (Pin-SHA256)', 'Skip fingerprint pinning (Pin-SHA256) for trusted CA certificates')}</div>
                  <div className="text-xs m-muted mt-0.5">{tr('使用 Let\'s Encrypt / ZeroSSL 等正规证书时避免每 60 天自动续期导致旧订阅断连', 'Avoid broken subscriptions after routine certificate renewals by Let\'s Encrypt, ZeroSSL and other trusted CAs')}</div>
                </div>
              </label>
            </div>
            <div>
              <label className="block m-muted mb-1.5">{tr('外部机场噪音节点过滤正则', 'Filter unrelated entries in external subscriptions (regex)')}</label>
              <input
                className="m-input w-full font-mono"
                placeholder={tr('剩余|流量|到期|订阅|时间|重置', 'remaining|traffic|expiry|subscription|time|reset')}
                value={settings.external_node_filter_regex ?? '剩余|流量|到期|订阅|时间|重置'}
                onChange={(e) => setVal('external_node_filter_regex', e.target.value)}
              />
            </div>
            <button
              disabled={saving}
              onClick={async () => {
                const saved = await saveSettings([
                  'sub_global_enabled',
                  'sub_hardened_security',
                  'sub_block_quic',
                  'sub_ip_cert_enabled',
                  'sub_force_https',
                  'sub_block_browser',
                  'sub_skip_valid_ca_pin',
                  'external_node_filter_regex',
                ])
                if (!saved) return
                apiFetch('./api/sub-ip-cert/status')
                  .then((res) => setIpCert(res as SubIPCertStatus))
                  .catch(() => {})
              }}
              className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl m-cocoa font-medium cursor-pointer"
            >
              <Save className="w-4 h-4" />
              {tr('保存订阅设置', 'Save subscription settings')}
            </button>
          </div>

          <div className="lg:col-span-4 space-y-4">
            <div className="m-card p-6 space-y-3">
              <div className="text-base font-bold flex items-center gap-2">
                <ShieldCheck className="w-4 h-4 shrink-0" />
                <span>{tr('面板传输加密自检', 'Panel encryption check')}</span>
              </div>
              {ipCert?.cert_valid && !ipCert.show_warning ? (
                <div className="p-3 rounded-xl m-teal-pill text-xs leading-relaxed space-y-1">
                  <div>
                    <strong>{tr('已启用 Let\'s Encrypt 公网 IP 证书', 'Let\'s Encrypt public IP certificate active')}{ipCert.issuer && tr('（{0}）', ' ({0})', ipCert.issuer)}</strong>
                  </div>
                  <div className="font-mono text-[11px] break-all">
                    {ipCert.sub_base_url}/s/&lt;token&gt;
                  </div>
                  <div className="text-[11px] opacity-90">
                    {tr('订阅拉取与浏览器面板已自动 307 强制升级为绿锁 HTTPS（不对裸 IP 下发 HSTS 防止锁死），剩余约', 'Panel and subscription requests redirect to HTTPS (307). HSTS is omitted for IP addresses to avoid lockouts. About')} {ipCert.hours_left ?? 0} {tr('小时自动无感续签；绑定正式域名证书后自动覆盖。', 'hours left before automatic renewal. A domain certificate takes precedence.')}
                  </div>
                </div>
              ) : ipCert?.cert_valid && ipCert.show_warning ? (
                <div className="p-3 rounded-xl m-amber-pill text-xs leading-relaxed space-y-2">
                  <div>
                    <strong>{tr('当前 IP 证书仍有效（剩约', 'IP certificate still valid (about')} {ipCert.hours_left ?? 0} {tr('小时），但提前续签检测失败', 'hours left), but the early renewal check failed')}</strong>{tr('，请尽快排查 80 端口避免到期回退明文 HTTP。', '. Check port 80 soon to avoid falling back to HTTP after expiry.')}
                  </div>
                  <button
                    type="button"
                    onClick={() => setIpCertModalOpen(true)}
                    className="inline-flex items-center gap-1.5 px-3 py-1 rounded-lg m-card border m-border text-[11px] font-semibold cursor-pointer hover:opacity-85"
                  >
                    {tr('查看排查并立即续签', 'Troubleshoot and renew now')}
                  </button>
                </div>
              ) : ipCert?.status === 'superseded' || (typeof window !== 'undefined' && window.location.protocol === 'https:') ? (
                <div className="p-3 rounded-xl m-teal-pill text-xs leading-relaxed">
                  {ipCert?.superseded_reason ||
                    tr('当前面板已通过正式 HTTPS (TLS + HSTS) 加密访问，订阅拉取全程加密。可放心勾选左侧「强制仅允许 HTTPS 拉取订阅」彻底杜绝明文降级。', 'The panel and subscriptions use HTTPS with TLS and HSTS. You can now require HTTPS for subscriptions to prevent HTTP fallback.')}
                </div>
              ) : ipCert?.status === 'disabled' ? (
                <div className="p-3 rounded-xl m-subtle border m-border text-xs leading-relaxed space-y-2">
                  <div className="m-muted">
                    {tr('自动公网 IP HTTPS 证书当前已暂停（适合 NAT 无 80 端口机器）。若服务器已具备公网 80 端口，可随时重新开启。', 'Automatic IP certificates are paused. Enable them again when public port 80 is available.')}
                  </div>
                  <button
                    type="button"
                    data-settings-recheck-ip-cert="true"
                    disabled={ipCertRetrying}
                    onClick={async () => {
                      setIpCertRetrying(true)
                      try {
                        const next = (await apiFetch('./api/sub-ip-cert/check', {
                          method: 'POST',
                          body: JSON.stringify({ enable: true }),
                        })) as SubIPCertStatus
                        setIpCert(next)
                        setVal('sub_ip_cert_enabled', next.enabled ? 'true' : 'false')
                        if (next.status === 'active') {
                          notify(tr('Let\'s Encrypt 公网 IP 证书已重新生效（{0}）', 'Let\'s Encrypt IP certificate active again ({0})', next.sub_base_url), 'ok')
                        } else if (next.status === 'superseded') {
                          notify(tr('已检测到正式域名 HTTPS 生效', 'HTTPS is active on the domain'), 'ok')
                        } else {
                          setIpCertModalOpen(true)
                        }
                      } catch (err: any) {
                        notify(err?.message || tr('检测失败', 'Check failed'), 'err')
                      } finally {
                        setIpCertRetrying(false)
                      }
                    }}
                    className="inline-flex items-center gap-1.5 px-3 py-1 rounded-lg m-cocoa text-[11px] font-semibold cursor-pointer hover:opacity-90 disabled:opacity-60"
                  >
                    {ipCertRetrying ? <Loader2 className="w-3 h-3 animate-spin" /> : <RefreshCw className="w-3 h-3" />}
                    <span>{ipCertRetrying ? tr('正在检测并签发...', 'Checking and issuing certificate…') : tr('一键重新启用并检测', 'Re-enable and check')}</span>
                  </button>
                </div>
              ) : (
                <div className="p-3 rounded-xl m-amber-pill text-xs leading-relaxed space-y-2">
                  <div>
                    {tr('当前面板正通过', 'The panel uses')} <strong>{tr('明文 HTTP', 'unencrypted HTTP')}</strong> {tr('访问，且公网 IP 证书尚未就绪。在校园网或公共 Wi-Fi 下明文拉取订阅可能被网关截获节点表。', 'and the public IP certificate isn\'t ready. Downloading subscriptions over campus networks or public Wi-Fi could expose the node list.')}
                  </div>
                  {ipCert?.show_warning && (
                    <button
                      type="button"
                      onClick={() => setIpCertModalOpen(true)}
                      className="inline-flex items-center gap-1.5 px-3 py-1 rounded-lg m-card border m-border text-[11px] font-semibold cursor-pointer hover:opacity-85"
                    >
                      {tr('查看排查与立即检测签发', 'Troubleshoot and request certificate')}
                    </button>
                  )}
                </div>
              )}
              <div className="text-xs m-muted leading-relaxed space-y-1.5 pt-1">
                <p>• <strong>{tr('服务端加密', 'Server encryption')}</strong>{tr('：面板 TLS 1.2+/1.3 强前向安全套件 + 正式域名 HSTS，节点自动强推 TLS 1.2+ / REALITY + 后量子抗干扰。', ': TLS 1.2+/1.3 with forward secrecy and HSTS on panel domains. Nodes use TLS 1.2+ / REALITY with post-quantum protection.')}</p>
                <p>
                  • <strong>{tr('客户端补齐', 'Client settings')}</strong>：
                  {settings.sub_hardened_security !== 'false'
                    ? tr('当前已开启加固，Mihomo / sing-box / Surge 完整订阅会下发加密 DNS 与防泄露参数（Base64 仅含节点）；整机流量接管仍需在客户端内开启 ', 'Protection is on. Full Mihomo, sing-box and Surge subscriptions include encrypted DNS and leak prevention. Base64 contains only nodes. For device-wide routing, enable ')
                    : tr('当前已关闭加固，sing-box 不下发内置加密 DNS 与域名嗅探，Mihomo/Surge 亦退回基础配置（Base64 仅含节点）；整机流量接管需在客户端内开启 ', 'Protection is off. sing-box omits encrypted DNS and domain detection. Mihomo and Surge use basic settings. Base64 contains only nodes. For device-wide routing, enable ')}
                  <strong>{tr('TUN 模式', 'TUN mode')}</strong>{tr('并确认实际生效配置。', 'and verify the active settings in your client.')}
                </p>
              </div>
              <SubIPCertWarningModal
                open={ipCertModalOpen}
                status={ipCert}
                onClose={() => setIpCertModalOpen(false)}
                onStatusChange={(next) => {
                  setIpCert(next)
                  setVal('sub_ip_cert_enabled', next.enabled ? 'true' : 'false')
                }}
                onOpenCerts={onOpenCerts}
                notify={notify}
              />
            </div>

            <div className="m-card p-6 space-y-3.5">
              <div className="text-base font-bold">{tr('多客户端自适应说明', 'Client compatibility')}</div>
              <div className="text-xs m-muted leading-relaxed space-y-2.5">
                <p>{tr('同一个订阅地址', 'The same subscription URL')} <code>/s/&lt;token&gt;</code> {tr('会根据客户端 User-Agent 或', 'selects the format based on the client\'s User-Agent or the')} <code>?t=</code>{tr('（兼容', 'parameter (also accepts')} <code>?target=</code>{tr('）参数自动编译对应配置：', ') as follows:')}</p>
                <p>• <strong>Clash / Mihomo</strong>{tr('：输出完整 YAML、加密 DoH 分流、代理内拉取规则集与链式 dialer-proxy；默认', ': Full YAML, encrypted DoH routing, rule downloads through the proxy and chained dialer-proxy. Default:')} <code>tun.enable: false</code>{tr('，整机接管需在客户端开启 TUN。', '. Enable TUN in the client to route all traffic.')}</p>
                <p>• <strong>sing-box（1.12–1.14）</strong>{tr('：输出分类型加密 DNS、', ': Encrypted DNS by type,')}<code>sniff</code>、<code>cache_file</code> {tr('与远程', 'and remote')} <code>.srs</code> {tr('规则集（不含入站', 'rule sets. Excludes')} <code>inbounds</code>{tr('，由 SFA / SFI / SFM 等客户端宿主接管流量，暂跳过 XHTTP）。', 'as SFA, SFI or SFM handles traffic. XHTTP is currently skipped.')}</p>
                <p>• <strong>Surge</strong>{tr('：输出托管 CONF、加密 DoH 与内置规则集（暂跳过 VLESS 与非 TCP/WS 传输的 Trojan/VMess）。', ': Managed CONF with encrypted DoH and built-in rules. Skips VLESS and Trojan/VMess transports other than TCP or WS.')}</p>
                <p>• <strong>Shadowrocket / v2rayN / Base64</strong>{tr('：仅输出节点链接与流量到期 Header，不包含服务端下发的分流规则或 DNS 策略，需依赖客户端本地规则。', ': Node links and data/expiry headers only. Routing and DNS follow the client\'s local rules.')}</p>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* ==================== TAB 6: SQLITE HOT BACKUP & ATOMIC RESTORE (U2) ==================== */}
      {tab === 'backup' && <BackupRestorePanel notify={notify} />}

      {/* ==================== TAB 5: ONLINE HOT UPDATE (MASTER + AGENTS) ==================== */}
      {tab === 'update' && (
        <div className="space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="update">
          {restartingMsg && (
            <div
              data-hot-restart-banner="true"
              className="m-card p-4 border flex items-center gap-3"
              style={{ borderColor: 'var(--m-teal)' }}
            >
              <Loader2 className="w-4 h-4 animate-spin shrink-0" style={{ color: 'var(--m-teal)' }} />
              <div className="font-medium">{restartingMsg}</div>
            </div>
          )}

          {/* Current Version & Rollback Card */}
          <div className="m-card p-6 space-y-4">
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div>
                <div className="text-base font-bold flex items-center gap-2">
                  <ArrowUpCircle className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                  <span>{tr('主控面板在线热更新（原地原子替换 · 同 PID 无缝热重启）', 'Update master in place (keeps the same process ID)')}</span>
                </div>
                <div className="text-xs m-muted mt-1">
                  {tr('替换前自动校验 ELF 架构、SHA-256 及', 'Checks the ELF architecture, SHA-256 and')} <code>--version</code> {tr('自检，并保留上一版本', 'before installing, and keeps the previous version as a')} <code>.bak</code> {tr('备份，失败绝不宕机。', 'backup for rollback.')}
                </div>
              </div>
              <div className="flex items-center gap-2">
                {sysVer?.has_rollback_backup && (
                  <button
                    type="button"
                    data-update-rollback="true"
                    disabled={masterSwapBusy}
                    onClick={async () => {
                      if (masterSwapBusy) return
                      if (!(await confirm({ title: tr('回滚上一版本', 'Roll back to previous version'), message: tr('确认回滚至上一版本备份并原地热重启？', 'Restore the previous version and restart in place?'), confirmLabel: tr('确认回滚', 'Roll back'), danger: true }))) return
                      const res = await submitMasterSwap(
                        './api/system/update/rollback',
                        { method: 'POST' },
                        tr('回滚请求在主控热重启期间断开，正在等待主控恢复后自动刷新...', 'Connection interrupted during rollback. The page will refresh when the master is back.'),
                      )
                      if (!res) return
                      if (res.restarting !== false) {
                        setRestartingMsg(tr('已回滚至 {0}，正在原地无缝热重启，恢复后自动刷新...', 'Rolled back to {0}. Restarting in place. The page will refresh when ready.', res.restored_version || tr('上一版本', 'Previous version')))
                        startRestartPoll(res.previous_instance_id || '')
                      } else {
                        notify(tr('已回滚至 {0}，请手动重启服务', 'Rolled back to {0}. Restart the service manually.', res.restored_version || tr('上一版本', 'Previous version')))
                      }
                    }}
                    className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-subtle border m-border font-medium cursor-pointer hover:opacity-85 disabled:opacity-50"
                  >
                    <RotateCcw className="w-3.5 h-3.5" />
                    {tr('一键回滚上一版本', 'Restore previous version')}
                  </button>
                )}
                <button
                  type="button"
                  onClick={loadVersion}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle border m-border cursor-pointer"
                >
                  <RefreshCw className="w-3.5 h-3.5" />
                  {tr('刷新状态', 'Refresh status')}
                </button>
              </div>
            </div>

            <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
              <div className="p-3 rounded-xl m-subtle">
                <div className="text-[10px] m-muted">{tr('当前主控版本', 'Master version')}</div>
                <div className="font-mono font-bold text-sm mt-0.5" data-master-version="true">
                  {sysVer?.master?.version || tr('加载中...', 'Loading…')}
                </div>
              </div>
              <div className="p-3 rounded-xl m-subtle">
                <div className="text-[10px] m-muted">{tr('平台架构', 'Platform')}</div>
                <div className="font-mono font-semibold mt-0.5">
                  {sysVer ? `${sysVer.master.os}/${sysVer.master.arch}` : '—'}
                </div>
              </div>
              <div className="p-3 rounded-xl m-subtle">
                <div className="text-[10px] m-muted">{tr('构建时间', 'Build time')}</div>
                <div className="font-mono font-semibold mt-0.5 truncate">
                  {sysVer?.master?.build_time || '—'}
                </div>
              </div>
              <div className="p-3 rounded-xl m-subtle">
                <div className="text-[10px] m-muted">{tr('回滚备份状态', 'Rollback backup')}</div>
                <div className="font-semibold mt-0.5" style={{ color: sysVer?.has_rollback_backup ? 'var(--m-teal)' : 'var(--m-muted)' }}>
                  {sysVer?.has_rollback_backup ? tr('已有 .bak 可随时回滚', '.bak available for rollback') : tr('首次运行无备份', 'First run, no backup')}
                </div>
              </div>
            </div>

            {/* Remote Update Source Config & Check */}
            <div className="p-4 rounded-2xl m-subtle space-y-3">
              <div className="font-semibold">{tr('方式一：远程检查更新（GitHub Release 自动校验 SHA-256 或自定义镜像清单）', 'Option 1: Check for updates via GitHub Releases with SHA-256 verification or a custom manifest')}</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="block m-muted mb-1">{tr('GitHub 仓库（默认官方源 hajimilvdou/w-ui）', 'GitHub repository (default: hajimilvdou/w-ui)')}</label>
                  <input
                    className="m-input w-full font-mono"
                    style={{ background: 'var(--m-card)' }}
                    value={updateRepo}
                    onChange={(e) => setVal('system_update_repo', e.target.value)}
                    placeholder="hajimilvdou/w-ui"
                  />
                </div>
                <div>
                  <label className="block m-muted mb-1">{tr('自定义更新清单 JSON URL（优先于 GitHub，适合国内镜像）', 'Custom update manifest JSON URL (overrides GitHub, useful for mirrors)')}</label>
                  <input
                    data-update-manifest-input="true"
                    className="m-input w-full font-mono"
                    style={{ background: 'var(--m-card)' }}
                    value={updateManifest}
                    onChange={(e) => setVal('system_update_manifest_url', e.target.value)}
                    placeholder="https://mirror.example.com/w-ui/manifest.json"
                  />
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  disabled={checkingUpdate || masterSwapBusy || updatingAgents}
                  data-check-update-btn="true"
                  onClick={checkUpdate}
                  className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-50"
                >
                  {checkingUpdate ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RefreshCw className="w-3.5 h-3.5" />}
                  {tr('立即检查更新', 'Check for updates')}
                </button>
                <button
                  type="button"
                  disabled={saving}
                  onClick={() => {
                    if (!updateRepo.trim()) {
                      setVal('system_update_repo', 'hajimilvdou/w-ui')
                    }
                    saveSettings(['system_update_repo', 'system_update_manifest_url'])
                  }}
                  className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-card border m-border font-medium cursor-pointer"
                >
                  <Save className="w-3.5 h-3.5" />
                  {tr('保存更新源', 'Save update source')}
                </button>
              </div>

              {remoteRelease && (
                <div className="p-3.5 rounded-xl m-card border m-border space-y-2.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2 font-semibold">
                      <span>{tr('远端版本：', 'Remote version:')}<span className="font-mono">{remoteRelease.latest_version || tr('未知', 'Unknown')}</span></span>
                      <span className={`px-2 py-0.5 rounded-full text-[10px] ${remoteRelease.has_update ? 'm-rose-pill' : 'm-teal-pill'}`}>
                        {releaseLabel(remoteRelease)}
                      </span>
                      {validDigest(remoteRelease.sha256) ? (
                        <span className="px-2 py-0.5 rounded-full text-[10px] m-teal-pill font-mono" title={`SHA-256: ${remoteRelease.sha256}`}>
                          {tr('SHA-256 已自动匹配', 'SHA-256 matched')}
                        </span>
                      ) : (
                        <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill" title={tr('缺少发布清单校验值，请从可信发布源补齐 64 位 SHA-256 后再通过下方直链更新', 'Missing checksum. Get the 64-character SHA-256 from a trusted release source and use the direct URL below.')}>
                          {tr('缺少 SHA-256 · 请从可信发布源补齐校验值', 'Missing SHA-256. Get the checksum from a trusted release source.')}
                        </span>
                      )}
                      {remoteRelease.release_url && (
                        <a
                          href={remoteRelease.release_url}
                          target="_blank"
                          rel="noreferrer"
                          className="text-[11px] underline m-muted hover:opacity-80"
                        >
                          {tr('查看 GitHub Release', 'View GitHub Release')}
                        </a>
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {remoteRelease.version_status === 'newer' && remoteRelease.download_url && (
                        <button
                          type="button"
                          disabled={masterSwapBusy || updatingAgents || !masterRelease}
                          title={validDigest(remoteRelease.sha256) ? undefined : tr('当前发布缺少有效 SHA-256，请从可信发布源补齐校验值后使用下方直链更新', 'This release lacks a valid SHA-256. Obtain the checksum from a trusted source and use the direct URL below.')}
                          onClick={async () => {
                            if (masterSwapBusy || !masterRelease) return
                            const request = releaseRef.current
                            if (!(await confirm({ title: tr('在线热更新主控', 'Update master'), message: tr('确认从{0}拉取 {1}（含 SHA-256 强校验）并原地原子热更新主控？', 'Download {1} from {0}, verify its SHA-256 and update the master in place with an atomic swap?', remoteRelease.source === 'github' ? ' GitHub Release ' : tr('自定义清单', 'Custom manifest'), remoteRelease.latest_version), confirmLabel: tr('立即热更新', 'Update now') }))) return
                            if (!request || request.signal.aborted) return
                            const res = await submitMasterSwap(
                              './api/system/update/apply',
                              {
                                method: 'POST',
                                body: JSON.stringify(masterRelease),
                              },
                              tr('更新请求在主控热重启期间断开，正在等待主控恢复后自动刷新...', 'The connection closed while the master was restarting. This page will refresh when it returns…'),
                            )
                            if (!res) return
                            if (res.restarting !== false) {
                              setRestartingMsg(tr('新版本 {0} 校验通过，正在原地热重启，恢复后自动刷新...', 'Version {0} verified. Restarting in place. This page will refresh automatically…', res.new_version))
                              startRestartPoll(res.previous_instance_id || '')
                            } else {
                              notify(tr('新版本 {0} 已替换就绪', 'Version {0} installed and ready', res.new_version))
                            }
                          }}
                          className="skin-btn-rose px-4 py-1.5 rounded-xl font-semibold cursor-pointer disabled:opacity-50"
                        >
                          {updatingMaster ? tr('拉取并校验中...', 'Downloading and verifying…') : tr('一键在线拉取并热更新主控', 'Download and update master')}
                        </button>
                      )}
                      {agentRelease && (
                        <button
                          type="button"
                          disabled={updatingAgents || masterSwapBusy}
                          onClick={async () => {
                            const request = releaseRef.current
                            if (!(await confirm({ title: tr('批量热更新在线远端 Agent', 'Update online remote agents'), message: tr('将更新 {0} 台版本较旧、架构和校验值匹配的在线节点至 {1}，确认继续？', 'Update {0} online nodes running older versions to {1}? Only nodes with a matching architecture and checksum are included.', agentRelease.node_ids.length, remoteRelease.latest_version), confirmLabel: tr('立即推送更新', 'Push update now') }))) return
                            if (!request || request.signal.aborted) return
                            setUpdatingAgents(true)
                            try {
                              const res = await apiFetch('./api/system/update/agents', {
                                method: 'POST',
                                body: JSON.stringify(agentRelease),
                              })
                              if (!request.signal.aborted) setRemoteRelease({ ...remoteRelease, agent_update_ids: [] })
                              const list = (res?.results || []) as any[]
                              const okCnt = list.filter((r) => r.ok).length
                              const failed = list.filter((r) => !r.ok)
                              if (failed.length > 0) {
                                notify(tr('远端 Agent 更新部分失败（成功 {0}/{1}）：{2}', 'Some agent updates failed ({0}/{1} succeeded) — {2}', okCnt, list.length, failed.map((r) => `${r.name}: ${r.error || tr('未知错误', 'Unknown error')}`).join('；')), 'err')
                              } else {
                                notify(tr('已向 {0} 台远端 Agent 推送 {1} 热更新并校验通过', 'Version {1} sent to {0} remote agents and verified', list.length, remoteRelease.latest_version))
                              }
                              setTimeout(loadVersion, 3500)
                            } catch (err: any) {
                              notify(err.message, 'err')
                            } finally {
                              setUpdatingAgents(false)
                            }
                          }}
                          className="px-3.5 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-50"
                        >
                          {updatingAgents ? tr('推送中...', 'Sending…') : tr('更新 {0} 台在线 Agent', 'Update online agents ({0})', agentRelease.node_ids.length)}
                        </button>
                      )}
                    </div>
                  </div>
                  {remoteRelease.changelog && (
                    <pre className="text-[11px] m-muted whitespace-pre-wrap font-sans max-h-32 overflow-y-auto">
                      {remoteRelease.changelog}
                    </pre>
                  )}
                </div>
              )}
            </div>

            {/* Direct URL or Binary Upload Hot Update */}
            <div className="p-4 rounded-2xl m-subtle space-y-3">
              <div className="font-semibold">{tr('方式二：直链拉取或本地上传新二进制热更新（适合无 GitHub 访问环境）', 'Option 2. Update via direct URL or local file if GitHub is unavailable')}</div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                <input
                  className="m-input sm:col-span-2 font-mono"
                  style={{ background: 'var(--m-card)' }}
                  value={manualUrl}
                  onChange={(e) => setManualUrl(e.target.value)}
                  placeholder={tr('新版本 w-ui-master 二进制直链 URL', 'Direct URL for the new w-ui-master binary')}
                />
                <input
                  className="m-input font-mono"
                  style={{ background: 'var(--m-card)' }}
                  value={manualSha}
                  onChange={(e) => setManualSha(e.target.value)}
                  placeholder={tr('直链必填 64 位 SHA-256（本地上传可选）', '64-digit SHA-256 required for direct URLs, optional for uploads')}
                />
              </div>
              <div className="flex flex-wrap items-center gap-2.5">
                <button
                  type="button"
                  disabled={masterSwapBusy || !manualUrl.trim() || !validDigest(manualSha)}
                  onClick={async () => {
                    const res = await submitMasterSwap(
                      './api/system/update/apply',
                      {
                        method: 'POST',
                        body: JSON.stringify({ download_url: manualUrl.trim(), sha256: manualSha.trim() }),
                      },
                      tr('更新请求在主控热重启期间断开，正在等待主控恢复后自动刷新...', 'The connection closed while the master was restarting. This page will refresh when it returns…'),
                    )
                    if (!res) return
                    if (res.restarting !== false) {
                      setRestartingMsg(tr('新版本 {0} 校验通过，正在无缝热重启...', 'Version {0} verified. Restarting in place…', res.new_version))
                      startRestartPoll(res.previous_instance_id || '')
                    } else {
                      notify(tr('新版本 {0} 已替换就绪', 'Version {0} installed and ready', res.new_version))
                    }
                  }}
                  className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-50"
                >
                  <Download className="w-3.5 h-3.5" />
                  {tr('从直链热更新主控', 'Update master via URL')}
                </button>

                <input
                  ref={masterBinRef}
                  type="file"
                  id="wui-master-bin-upload"
                  disabled={masterSwapBusy}
                  className="hidden"
                  onChange={async (e) => {
                    const f = e.target.files?.[0]
                    if (!f) return
                    const fd = new FormData()
                    fd.append('file', f)
                    if (manualSha.trim()) fd.append('sha256', manualSha.trim())
                    try {
                      const res = await submitMasterSwap(
                        './api/system/update/apply',
                        { method: 'POST', body: fd },
                        tr('上传的更新在主控热重启期间断开，正在等待主控恢复后自动刷新...', 'The upload connection closed while the master was restarting. This page will refresh when it returns…'),
                      )
                      if (!res) return
                      if (res.restarting !== false) {
                        setRestartingMsg(tr('上传的新版主控 ({0}) 校验通过，正在原地热重启...', 'Uploaded master ({0}) verified. Restarting in place…', res.new_version))
                        startRestartPoll(res.previous_instance_id || '')
                      } else {
                        notify(tr('上传的新版主控 ({0}) 已替换就绪', 'Uploaded master ({0}) installed and ready', res.new_version))
                      }
                    } finally {
                      if (masterBinRef.current) masterBinRef.current.value = ''
                    }
                  }}
                />
                <label
                  htmlFor="wui-master-bin-upload"
                  data-master-upload-label="true"
                  className={`inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-card border m-border font-medium hover:opacity-85 ${
                    masterSwapBusy ? 'opacity-60 pointer-events-none' : 'cursor-pointer'
                  }`}
                >
                  <Upload className="w-3.5 h-3.5" />
                  {updatingMaster ? tr('校验并替换中...', 'Verifying and replacing…') : tr('本地上传 w-ui-master 热更新', 'Upload w-ui-master to update')}
                </label>
              </div>
            </div>
          </div>

          {/* Remote Agents Cluster Hot Update */}
          <div className="m-card p-6 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-sm font-semibold flex items-center gap-2">
                  <Server className="w-4 h-4" style={{ color: 'var(--m-blue)' }} />
                  <span>{tr('集群 Agent 版本一览与批量远程热更新', 'Agent versions and bulk updates')}</span>
                </div>
                <div className="text-[11px] m-muted mt-0.5">
                  {tr('通过加密 WSS 通道向所有在线远端 Agent 下发自检热更新指令（直链更新需提供 64 位 SHA-256，或直接上传由主控自动计算校验值分发）。', 'Send verified updates to all online remote agents over encrypted WSS. For a direct URL, enter a 64-digit SHA-256 checksum. For uploads, the master calculates and distributes the checksum.')}
                </div>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
              {(sysVer?.agents || []).map((ag: any) => (
                <div key={ag.id} className="p-3 rounded-xl m-subtle border m-border flex items-center justify-between gap-2">
                  <div className="min-w-0">
                    <div className="font-semibold truncate">{ag.name}</div>
                    <div className="text-[10px] font-mono m-muted">
                      {ag.agent_version || tr('未知版本', 'Unknown version')} {ag.is_standalone ? tr('· 随主控同进程', '· Runs in the master process') : ''}
                    </div>
                  </div>
                  <span className={`px-2 py-0.5 rounded-full text-[10px] font-medium shrink-0 ${ag.online ? 'm-teal-pill' : 'm-rose-pill'}`}>
                    {ag.online ? tr('在线', 'Online') : tr('离线', 'Offline')}
                  </span>
                </div>
              ))}
            </div>

            <div className="flex flex-wrap items-center gap-2.5">
              <input
                className="m-input flex-1 min-w-[220px] font-mono"
                value={agentUrl}
                onChange={(e) => setAgentUrl(e.target.value)}
                placeholder={tr('远端 w-ui-agent 二进制直链 URL（或直接点击右侧上传由主控分发）', 'Direct URL for w-ui-agent, or upload a file for the master to distribute')}
              />
              <input
                className="m-input w-full sm:w-64 font-mono"
                value={agentSha}
                onChange={(e) => setAgentSha(e.target.value)}
                placeholder={tr('直链必填 64 位 SHA-256', '64-digit SHA-256 required for direct URLs')}
              />
              <button
                type="button"
                disabled={updatingAgents || !agentUrl.trim() || !validDigest(agentSha)}
                onClick={async () => {
                  setUpdatingAgents(true)
                  try {
                    const res = await apiFetch('./api/system/update/agents', {
                      method: 'POST',
                      body: JSON.stringify({ download_url: agentUrl.trim(), sha256: agentSha.trim() }),
                    })
                    const list = (res?.results || []) as any[]
                    const okCnt = list.filter((r) => r.ok).length
                    const failed = list.filter((r) => !r.ok)
                    if (failed.length > 0) {
                      notify(
                        tr('远端 Agent 更新部分失败（成功 {0}/{1}）：{2}', 'Some agent updates failed ({0}/{1} succeeded) — {2}', okCnt, list.length, failed
                          .map((r) => `${r.name}: ${r.error || tr('未知错误', 'Unknown error')}`)
                          .join('；')),
                        'err'
                      )
                    } else {
                      notify(tr('已向 {0} 台远端 Agent 推送热更新，全部校验通过正在热重启', 'Update sent to {0} remote agents. All verified the update and are restarting.', list.length))
                    }
                    setTimeout(loadVersion, 3000)
                  } catch (err: any) {
                    notify(err.message, 'err')
                  } finally {
                    setUpdatingAgents(false)
                  }
                }}
                className="px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-50"
              >
                {tr('推送更新至全部远端 Agent', 'Send update to all remote agents')}
              </button>

              <input
                ref={agentBinRef}
                type="file"
                id="wui-agent-bin-upload"
                disabled={updatingAgents}
                className="hidden"
                onChange={async (e) => {
                  const f = e.target.files?.[0]
                  if (!f) return
                  setUpdatingAgents(true)
                  const fd = new FormData()
                  fd.append('file', f)
                  try {
                    const res = await apiFetch('./api/system/update/agents', { method: 'POST', body: fd })
                    const list = (res?.results || []) as any[]
                    const okCnt = list.filter((r) => r.ok).length
                    const failed = list.filter((r) => !r.ok)
                    if (failed.length > 0) {
                      notify(
                        tr('主控中转分发异常（成功 {0}/{1}）：{2}', 'Distribution via master failed ({0}/{1} succeeded) — {2}', okCnt, list.length, failed
                          .map((r) => `${r.name}: ${r.error || tr('未知错误', 'Unknown error')}`)
                          .join('；')),
                        'err'
                      )
                    } else {
                      notify(tr('主控中转分发完成：{0}/{1} 台远端 Agent 校验通过并开始同 PID 热重启', 'Update distributed. {0}/{1} remote agents verified it and started restarting with the same PID.', okCnt, list.length))
                    }
                    setTimeout(loadVersion, 3000)
                  } catch (err: any) {
                    notify(err.message, 'err')
                  } finally {
                    setUpdatingAgents(false)
                    if (agentBinRef.current) agentBinRef.current.value = ''
                  }
                }}
              />
              <label
                htmlFor="wui-agent-bin-upload"
                className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-subtle border m-border font-medium cursor-pointer hover:opacity-85"
              >
                <Upload className="w-3.5 h-3.5" />
                {updatingAgents ? tr('分发校验中...', 'Distributing and verifying…') : tr('上传 w-ui-agent 并分发', 'Upload and distribute w-ui-agent')}
              </label>
            </div>
          </div>

          {/* Safe Uninstaller & Port Restore */}
          <div className="m-card p-6 space-y-3.5">
            <div>
              <div className="text-sm font-semibold flex items-center gap-2">
                <Trash2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span>{tr('安全卸载命令（先预览逐项清单，再按角色清理 W-UI 文件与端口）', 'Uninstall commands — preview the files and ports to clean up for each role')}</span>
              </div>
              <div className="text-[11px] m-muted mt-1 leading-relaxed">
                {tr('推荐先将卸载脚本下载到本地再预览与执行，确保预览清单和正式执行为同一份文件。卸载前会逐级校验非符号链接路径、核对目录与角色归属，仅删除属于当前角色的 W-UI 文件并以非递归', 'Download the uninstall script first so you can preview and run the same file. The script checks each path for symbolic links, verifies directories and roles, and removes only W-UI files belonging to the selected role. It uses a non-recursive')} <code className="font-mono">rmdir</code> {tr('清理空目录；主机 TCP Brutal 模块仅在核实为 W-UI 独占安装（非安装前已有）时才会移除，未知或第三方文件一律保留。', 'command to remove empty directories. TCP Brutal is removed only if W-UI installed it for its own use. Pre-existing modules and all unknown or third-party files are retained.')}
              </div>
            </div>

            {(() => {
              const scriptUrl = `${window.location.origin}/scripts/uninstall.sh`
              const previewCmd = `curl -fsSL '${scriptUrl}' -o /tmp/w-ui-uninstall.sh && $([ "$(id -u)" -eq 0 ] || echo sudo) sh /tmp/w-ui-uninstall.sh --dry-run`
              const fullCmd = `$([ "$(id -u)" -eq 0 ] || echo sudo) sh /tmp/w-ui-uninstall.sh --yes`
              const agentCmd = `curl -fsSL '${scriptUrl}' -o /tmp/w-ui-uninstall.sh && $([ "$(id -u)" -eq 0 ] || echo sudo) sh /tmp/w-ui-uninstall.sh --agent --yes`
              const copyCmd = async (text: string, label: string) => {
                try {
                  await navigator.clipboard.writeText(text)
                  notify(tr('已复制{0}命令', 'Copied {0} command', label))
                } catch {
                  notify(tr('浏览器拒绝剪贴板访问，请手动框选复制', 'Clipboard access denied. Select and copy the text manually.'), 'err')
                }
              }
              return (
                <div className="space-y-2.5 text-xs">
                  <div className="p-3 rounded-xl m-subtle border m-border space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-semibold">{tr('推荐第一步：下载同源脚本并只读预览逐项清理清单', 'Step 1 (recommended). Download the script from this site and preview the list of items to remove.')}</span>
                      <button
                        type="button"
                        onClick={() => copyCmd(previewCmd, tr('只读预览卸载', 'Preview uninstall (read-only)'))}
                        className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                      >
                        <Copy className="w-3 h-3" /> {tr('复制命令', 'Copy command')}
                      </button>
                    </div>
                    <pre className="text-[11px] font-mono overflow-x-auto whitespace-pre-wrap break-all m-0 opacity-85 select-all">
                      {previewCmd}
                    </pre>
                  </div>

                  <div className="p-3 rounded-xl m-subtle border m-border space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-semibold">{tr('第二步：复用已核对脚本执行整机卸载（主控 + 节点 + 已核实归属组件）', 'Step 2. Run the reviewed script to remove the master, nodes and verified W-UI components.')}</span>
                      <button
                        type="button"
                        onClick={() => copyCmd(fullCmd, tr('整机卸载', 'Uninstall everything'))}
                        className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                      >
                        <Copy className="w-3 h-3" /> {tr('复制命令', 'Copy command')}
                      </button>
                    </div>
                    <pre className="text-[11px] font-mono overflow-x-auto whitespace-pre-wrap break-all m-0 opacity-85 select-all">
                      {fullCmd}
                    </pre>
                  </div>

                  <div className="p-3 rounded-xl m-subtle border m-border space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-semibold">{tr('仅卸载远端节点 Agent（同机仍有主控时自动保留共用内核与主控数据）', 'Remove only the remote agent. If the master also runs here, its data and shared core are retained.')}</span>
                      <button
                        type="button"
                        onClick={() => copyCmd(agentCmd, tr('仅卸载节点 Agent', 'Uninstall agent only'))}
                        className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                      >
                        <Copy className="w-3 h-3" /> {tr('复制命令', 'Copy command')}
                      </button>
                    </div>
                    <pre className="text-[11px] font-mono overflow-x-auto whitespace-pre-wrap break-all m-0 opacity-85 select-all">
                      {agentCmd}
                    </pre>
                  </div>

                  <div className="text-[11px] m-muted">
                    {tr('可选参数：', 'Optional flags')}<code className="font-mono">--keep-data</code> {tr('保留全部数据与加速模块；', 'Keep all data and acceleration modules')}<code className="font-mono">--keep-identity</code> {tr('保留节点凭据 (', 'Keep node credentials (')}<code className="font-mono">agent_auth.json</code>{tr(') 便于重装沿用旧身份；', ') to reuse the same identity after reinstalling')}<code className="font-mono">--keep-pending-traffic</code> {tr('保留未上报流量队列。', 'Keep unreported traffic in the queue.')}
                  </div>
                </div>
              )
            })()}
          </div>
        </div>
      )}
      </>
      )}
    </div>
  )
}
