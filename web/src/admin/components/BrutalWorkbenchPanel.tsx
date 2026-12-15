import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Download,
  Flame,
  Gauge,
  Loader2,
  Network,
  Plus,
  RefreshCw,
  Save,
  Shield,
  ShieldCheck,
  Sliders,
  Sparkles,
  Trash2,
  Zap,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { SkinSelect } from '@shared/SkinSelect'
import {
  BrutalHostStatus,
  BrutalInboundItem,
  BrutalInstallTask,
  BrutalPortMetric,
  CustomBrutalPort,
  InboundBrutalSpec,
  NodeBrutalConfig,
  NodeSummary,
  ToastFn,
} from '../types'
import {
  brutalRuntimeNotes,
  invalidPortRateMessage,
  PORT_RATE_HINT,
  validPortRate,
  createLatestRequestGuard,
  hasSharedBrutalTarget,
  isTCPProtocol,
  MIN_BRUTAL_RATE_MBPS,
  MAX_BRUTAL_RATE_MBPS,
  parseMasterBrutalConfig,
  parseRateMbpsInput,
  pollBrutalTask,
  resolveServerRateState,
  type BrutalAtomicStateResponse,
} from '../pages/drool/brutalTask'
import { normalizeBrutalStrategy } from '../pages/nodes/inboundEdit'

const QUICK_RATE_PRESETS = [50, 100, 200, 500, 1000]

const DEFAULT_BRUTAL_CFG: NodeBrutalConfig = {
  enabled: false,
  default_engine: 'brutal',
  strategy: 'smart_auto',
  auto_protect: true,
  rate_configured: false,
  total_rate_mbps: 200,
  per_client_max_mbps: 0,
  cwnd_gain: 20,
  overbook_pct: 112,
  kernel_profile: 'standard',
  custom_ports: [],
}

// --- 入站和外部端口共用同一限速编辑器，旧值原样保留到用户确认 ---
function PortRateInput({ label, rate, placeholder, onChange }: {
  label: string
  rate?: number
  placeholder: string
  onChange: (rate: number) => void
}) {
  return (
    <input
      type="number"
      min={0}
      max={MAX_BRUTAL_RATE_MBPS}
      aria-label={label}
      title={PORT_RATE_HINT}
      aria-invalid={!validPortRate(rate)}
      placeholder={placeholder}
      value={rate || ''}
      onChange={(e) => onChange(Number(e.currentTarget.value))}
      className="m-input w-28 font-mono py-1 aria-invalid:border-red-500"
    />
  )
}

function normalizeUiStrategy(raw?: string): 'smart_auto' | 'global_pool' {
  return String(raw || '').toLowerCase().trim() === 'global_pool' ? 'global_pool' : 'smart_auto'
}

function parseOutput(raw: any): any {
  if (typeof raw !== 'string') return raw
  const s = raw.trim()
  if (!s) return null
  try {
    return JSON.parse(s)
  } catch {
    return { output: s }
  }
}

function normalizeInboundSpec(spec?: InboundBrutalSpec): InboundBrutalSpec {
  return {
    enabled: Boolean(spec?.enabled),
    engine: spec?.engine ? 'brutal' : '',
    strategy: normalizeBrutalStrategy(spec?.strategy),
    rate_mbps: Number(spec?.rate_mbps || 0),
    cwnd_gain: Number(spec?.cwnd_gain || 0),
  }
}

export const BrutalWorkbenchPanel: React.FC<{
  node: NodeSummary
  notify: ToastFn
  onUpdated?: () => void
}> = ({ node, notify, onUpdated }) => {
  const confirm = useConfirm()
  const [loading, setLoading] = useState(true)
  const [status, setStatus] = useState<BrutalHostStatus | null>(null)
  const [task, setTask] = useState<BrutalInstallTask | null>(null)
  const [loadErr, setLoadErr] = useState('')
  const [busy, setBusy] = useState('')

  // Master desired config & version (authoritative source of truth; Agent brutal_detect reports live applied state, C02).
  const [masterCfg, setMasterCfg] = useState<NodeBrutalConfig | null>(() => parseMasterBrutalConfig(node.brutal_config_json))
  const [masterVersion, setMasterVersion] = useState<number>(node.config_version || 0)
  const [appliedVersion, setAppliedVersion] = useState<number>(node.applied_config_version || 0)
  const [lastConfigErr, setLastConfigErr] = useState<string>(node.last_config_error || '')

  // Node-level config draft
  const [cfg, setCfg] = useState<NodeBrutalConfig>(() => {
    const parsed = parseMasterBrutalConfig(node.brutal_config_json)
    return {
      ...DEFAULT_BRUTAL_CFG,
      ...(parsed || {}),
      strategy: normalizeUiStrategy(parsed?.strategy),
      custom_ports: Array.isArray(parsed?.custom_ports) ? parsed!.custom_ports! : [],
    }
  })

  // Dedicated rate input text + explicit touch flag so untouched speed-test suggestions are NEVER
  // silently committed as confirmed Brutal rates when saving unconfigured base settings (B03/F04).
  const [rateInput, setRateInput] = useState('')
  const [rateUserTouched, setRateUserTouched] = useState(false)

  // Kernel build intensity profile selector
  const [brutalInstallProfile, setBrutalInstallProfile] = useState<'standard' | 'extreme'>('standard')

  // Node inbounds & atomic state readiness (F13: block full-config overwrite if /brutal/state failed!)
  const [inbounds, setInbounds] = useState<BrutalInboundItem[]>([])
  const [stateLoaded, setStateLoaded] = useState(false)
  const [inboundsErr, setInboundsErr] = useState('')
  const [inbDrafts, setInbDrafts] = useState<Record<number, InboundBrutalSpec>>({})

  // New custom external port form
  const [newPortName, setNewPortName] = useState('')
  const [newListenPort, setNewListenPort] = useState('')
  const [newTargetAddr, setNewTargetAddr] = useState('127.0.0.1:')
  const [newPortRate, setNewPortRate] = useState('')
  const [newPortProxyProto, setNewPortProxyProto] = useState(false)

  const refreshGuardRef = useRef(createLatestRequestGuard())
  const liveStatusGuardRef = useRef(createLatestRequestGuard())
  const logsEndRef = useRef<HTMLDivElement | null>(null)
  const activeNodeIdRef = useRef(node.id)
  const masterVersionRef = useRef<number>(masterVersion)
  const mountedRef = useRef(true)
  activeNodeIdRef.current = node.id
  masterVersionRef.current = masterVersion

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      refreshGuardRef.current.cancel()
      liveStatusGuardRef.current.cancel()
    }
  }, [])

  const rateState = useMemo(() => resolveServerRateState(status, masterCfg), [status, masterCfg])
  const parsedRate = useMemo(() => parseRateMbpsInput(rateInput), [rateInput])
  const isLegacyAgent = Boolean(status && typeof status.first_packet_supported !== 'boolean')

  const sendCmd = async (action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${node.id}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || 'Agent 执行失败')
    return parseOutput(res?.output)
  }

  // F13: Refresh ONLY live telemetry (brutal_detect) without touching unsaved cfg, rateInput, or inbDrafts!
  const refreshLiveStatusOnly = async () => {
    const targetNodeId = node.id
    const { id: reqId, signal } = liveStatusGuardRef.current.begin()
    try {
      const hostSt = (await sendCmd('brutal_detect', {}, signal)) as BrutalHostStatus
      if (!mountedRef.current || !liveStatusGuardRef.current.isCurrent(reqId) || activeNodeIdRef.current !== targetNodeId) return
      setStatus(hostSt)
      if (hostSt?.active_task && hostSt.active_task.status !== 'idle') {
        setTask(hostSt.active_task)
      }
      setBrutalInstallProfile(hostSt?.brutal_profile === 'extreme' ? 'extreme' : 'standard')
    } catch {
      // Non-fatal telemetry refresh error: preserve current form drafts untouched.
    }
  }

  const refreshAll = async (showSpinner = false) => {
    const targetNodeId = node.id
    const { id: reqId, signal } = refreshGuardRef.current.begin()
    liveStatusGuardRef.current.cancel()
    if (showSpinner) setLoading(true)
    setLoadErr('')
    setInboundsErr('')
    try {
      // B08: Single-transaction GET /brutal/state guarantees config, version, and inbounds come from the SAME snapshot!
      const [hostRes, stateRes] = await Promise.allSettled([
        sendCmd('brutal_detect', {}, signal) as Promise<BrutalHostStatus>,
        apiFetch<BrutalAtomicStateResponse>(`./api/nodes/${targetNodeId}/brutal/state`, { signal }),
      ])
      if (!mountedRef.current || !refreshGuardRef.current.isCurrent(reqId) || activeNodeIdRef.current !== targetNodeId) return
      if (hostRes.status === 'rejected') {
        throw hostRes.reason
      }
      const hostSt = hostRes.value
      setStatus(hostSt)
      if (hostSt?.active_task && hostSt.active_task.status !== 'idle') {
        setTask(hostSt.active_task)
      }
      setBrutalInstallProfile(hostSt?.brutal_profile === 'extreme' ? 'extreme' : 'standard')

      // C02/B08/F13: Only reload editable form drafts when /brutal/state succeeded cleanly!
      if (stateRes.status === 'fulfilled') {
        const atomicState = stateRes.value
        const nextMasterCfg = parseMasterBrutalConfig(atomicState.brutal_config_json) || atomicState.config || null
        setMasterCfg(nextMasterCfg)
        setMasterVersion(Number(atomicState.config_version || 0))
        setAppliedVersion(Number(atomicState.applied_config_version || 0))
        setLastConfigErr(String(atomicState.last_config_error || ''))

        const desiredCfg = nextMasterCfg || hostSt?.config || null
        if (desiredCfg) {
          setCfg({
            ...DEFAULT_BRUTAL_CFG,
            ...desiredCfg,
            default_engine: 'brutal',
            strategy: normalizeUiStrategy(desiredCfg.strategy),
            custom_ports: Array.isArray(desiredCfg.custom_ports) ? desiredCfg.custom_ports : [],
          })
        }
        setRateInput(resolveServerRateState(hostSt, nextMasterCfg).initialInput)
        setRateUserTouched(false)

        const mine = Array.isArray(atomicState?.inbounds) ? atomicState.inbounds : []
        setInbounds(mine)
        setStateLoaded(true)
        setInboundsErr('')
        const drafts: Record<number, InboundBrutalSpec> = {}
        mine.forEach((it) => {
          drafts[it.ID] = normalizeInboundSpec(it.tcpBrutal)
        })
        setInbDrafts(drafts)
      } else {
        setStateLoaded(false)
        setInboundsErr((stateRes.reason as any)?.message || '读取节点加速配置快照失败，请点击重试后再保存')
      }
    } catch (err: any) {
      if (mountedRef.current && refreshGuardRef.current.isCurrent(reqId) && activeNodeIdRef.current === targetNodeId) {
        setLoadErr(err.message || '无法读取服务器加速引擎状态')
      }
    } finally {
      if (mountedRef.current && refreshGuardRef.current.isCurrent(reqId) && activeNodeIdRef.current === targetNodeId) {
        setLoading(false)
      }
    }
  }

  useEffect(() => {
    setInbounds([])
    setInbDrafts({})
    setStateLoaded(false)
    setInboundsErr('')
    setRateInput('')
    setRateUserTouched(false)
    setMasterCfg(parseMasterBrutalConfig(node.brutal_config_json))
    setMasterVersion(node.config_version || 0)
    setAppliedVersion(node.applied_config_version || 0)
    setLastConfigErr(node.last_config_error || '')
    refreshAll(true)
    return () => {
      refreshGuardRef.current.cancel()
      liveStatusGuardRef.current.cancel()
    }
  }, [node.id])

  // Poll live installation progress sequentially while task is running
  useEffect(() => {
    if (!task || task.status !== 'running' || !task.task_id) return
    let active = true
    const targetNodeId = node.id
    const stop = pollBrutalTask(
      task.task_id,
      (signal) => sendCmd('brutal_task_status', {}, signal),
      async ({ task: next, finished, replaced }) => {
        if (!active || !mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        setTask(next)
        if (replaced) {
          if (next.status !== 'running' && mountedRef.current && activeNodeIdRef.current === targetNodeId) {
            await refreshAll(false)
            if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated?.()
          }
          return
        }
        if (!finished) return
        // C05: setTask(done/error) triggers effect cleanup (active=false); check mountedRef & activeNodeIdRef after await!
        if (next.status === 'done') {
          notify(next.stage || '加速引擎操作已完成')
        } else if (next.status === 'error') {
          notify('引擎操作失败：' + (next.error || '请查看下方日志'), 'err')
        }
        if (!mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        await refreshAll(false)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated?.()
      },
      1500,
    )
    return () => {
      active = false
      stop()
    }
  }, [task?.status, task?.task_id, node.id])

  useEffect(() => {
    logsEndRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
  }, [task?.logs?.length])

  const portMetricByKey = useMemo(() => {
    const m: Record<string, BrutalPortMetric> = {}
    ;(status?.runtime?.ports || []).forEach((p) => {
      m[p.key] = p
    })
    return m
  }, [status?.runtime?.ports])

  const isTaskRunning = task?.status === 'running'
  const rt = status?.runtime

  const handleInstallBrutal = async () => {
    if (brutalInstallProfile === 'extreme') {
      const ok = await confirm({
        title: '安装激进版 TCP Brutal（高丢包专用）',
        message: '激进版发包更强硬，专门用于晚高峰严重丢包或超售线路；普通线路用稳妥版即可。确定安装激进版？',
        confirmLabel: '确认安装激进版',
      })
      if (!ok) return
    }
    setBusy('brutal_install')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_install', { profile: brutalInstallProfile })
      setTask(st)
      notify(`已启动 TCP Brutal (${brutalInstallProfile === 'extreme' ? '激进版' : '稳妥版'}) 后台安装...`)
    } catch (err: any) {
      notify('启动安装失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleUninstallBrutal = async () => {
    const ok = await confirm({
      title: '卸载 TCP Brutal 加速引擎',
      message: `确认从「${node.name}」卸载 TCP Brutal？只移除安装清单内由 W-UI 创建的模块。已有连接占用时，需等连接结束后再卸载。`,
      confirmLabel: '确认卸载',
      danger: true,
    })
    if (!ok) return
    setBusy('brutal_uninstall')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_uninstall', {})
      setTask(st)
      notify('正在卸载 TCP Brutal 加速引擎...')
    } catch (err: any) {
      notify('卸载失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  // C02/C03/F13: 勾选内置首包双发时仅发送单字段补丁，且只刷新实时挂载状态（绝不覆盖未保存的带宽/策略/入站草稿！）
  const handleToggleFirstPacket = async (nextVal: boolean) => {
    const prevVal = Boolean(cfg.first_packet_redundancy)
    setCfg((prev) => ({ ...prev, first_packet_redundancy: nextVal }))
    setBusy('first_pkt')
    try {
      const resp = await apiFetch(`./api/nodes/${node.id}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify({
          expected_config_version: masterVersionRef.current || undefined,
          first_packet_redundancy: nextVal,
        }),
      })
      if (resp?.config) {
        setMasterCfg(resp.config)
        setCfg((prev) => ({ ...prev, first_packet_redundancy: Boolean(resp.config.first_packet_redundancy) }))
      }
      if (typeof resp?.config_version === 'number') {
        setMasterVersion(resp.config_version)
      }
      notify(nextVal ? '已保存开启内置首包双发，正在同步到节点' : '已保存关闭内置首包双发，正在同步到节点')
      // F13: Refresh ONLY live status so unsaved form drafts (rateInput, cfg, inbDrafts) stay intact!
      void refreshLiveStatusOnly()
      onUpdated?.()
    } catch (err: any) {
      setCfg((prev) => ({ ...prev, first_packet_redundancy: prevVal }))
      notify('更新首包双发开关失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  // B08/F13: “全部关闭”仅提交轻量补丁 { toggle_all_tcp: false }，即使 /brutal/state 失败仍可安全关闭！
  const handleDisableAllTcp = async () => {
    setBusy('save')
    try {
      const resp = await apiFetch(`./api/nodes/${node.id}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify({
          expected_config_version: masterVersionRef.current || undefined,
          toggle_all_tcp: false,
        }),
      })
      if (typeof resp?.config_version === 'number') {
        setMasterVersion(resp.config_version)
      }
      notify('已保存关闭本机全部订阅 TCP 节点加速，正在同步到服务器')
      await refreshAll(false)
      onUpdated?.()
    } catch (err: any) {
      notify('关闭失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const saveConfigAndPorts = async (
    nextCfg: NodeBrutalConfig = cfg,
    nextInbDrafts: Record<number, InboundBrutalSpec> = inbDrafts,
    toggleAll?: boolean,
  ) => {
    // F13: Refuse full-config overwrite when atomic /brutal/state snapshot failed to load!
    if (!stateLoaded) {
      notify(inboundsErr || '节点配置快照尚未加载成功，请先点击「重试」后再保存，避免覆盖已有配置', 'err')
      return
    }
    const invalid = invalidPortRateMessage(nextCfg, toggleAll === undefined ? nextInbDrafts : {})
    if (invalid) {
      notify(invalid, 'err')
      return
    }
    const isDisablingAll = toggleAll === false
    const hasSharedTarget = hasSharedBrutalTarget(nextCfg, inbounds, nextInbDrafts, toggleAll)
    const needsBrutalRate = !isDisablingAll && hasSharedTarget

    if (needsBrutalRate && parsedRate === null) {
      notify(`请先填写「${node.name}」的共享 Brutal 目标带宽（${MIN_BRUTAL_RATE_MBPS}~20000 Mbps），设置好一次后本机节点以后自动共用`, 'err')
      return
    }

    const userClearedRate = !needsBrutalRate && rateInput.trim() === ''
    const rateReady = parsedRate !== null
    const allowCommitRate = needsBrutalRate || rateState.configured || rateUserTouched
    const nextRateConfigured = userClearedRate
      ? false
      : allowCommitRate && rateReady
        ? true
        : rateState.configured
    const nextRateMbps = nextRateConfigured ? (rateReady ? parsedRate : rateState.configuredMbps) : 0

    setBusy('save')
    try {
      const payload: any = {
        expected_config_version: masterVersionRef.current || undefined,
        config: {
          ...nextCfg,
          default_engine: 'brutal',
          rate_configured: nextRateConfigured,
          total_rate_mbps: nextRateMbps,
          kernel_profile: brutalInstallProfile,
          custom_ports: Array.isArray(nextCfg.custom_ports) ? nextCfg.custom_ports : [],
        },
      }
      if (typeof toggleAll === 'boolean') {
        payload.toggle_all_tcp = toggleAll
      } else {
        payload.inbound_overrides = nextInbDrafts
      }
      const resp = await apiFetch(`./api/nodes/${node.id}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify(payload),
      })
      if (resp?.config) {
        setMasterCfg(resp.config)
        setCfg({
          ...DEFAULT_BRUTAL_CFG,
          ...resp.config,
          default_engine: 'brutal',
          strategy: normalizeUiStrategy(resp.config.strategy),
          custom_ports: Array.isArray(resp.config.custom_ports) ? resp.config.custom_ports : [],
        })
      }
      if (typeof resp?.config_version === 'number') {
        setMasterVersion(resp.config_version)
      }
      notify('加速配置已保存，正在同步到服务器')
      await refreshAll(false)
      onUpdated?.()
    } catch (err: any) {
      notify('保存失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const addCustomPort = () => {
    const lp = Number(newListenPort)
    const target = newTargetAddr.trim()
    if (!Number.isInteger(lp) || lp < 1 || lp > 65535) {
      notify('请填写有效的监听端口 (1~65535)', 'err')
      return
    }
    if (!target.includes(':') || target.endsWith(':')) {
      notify('请填写完整的目标地址，例如 127.0.0.1:443', 'err')
      return
    }
    const customPortRate = Number(newPortRate)
    if (!validPortRate(customPortRate)) {
      notify(PORT_RATE_HINT, 'err')
      return
    }
    if (customPortRate === 0 && parsedRate === null) {
      notify(`请先填写「${node.name}」的共享 Brutal 目标带宽（${MIN_BRUTAL_RATE_MBPS}~20000 Mbps）或为该端口填写独立限速`, 'err')
      return
    }
    const nextRule: CustomBrutalPort = {
      id: `cp-${lp}-${Date.now().toString(36).slice(-4)}`,
      name: newPortName.trim() || `自定义端口 :${lp}`,
      enabled: true,
      listen_port: lp,
      target_addr: target,
      rate_mbps: customPortRate,
      proxy_protocol: newPortProxyProto,
    }
    const nextCfg: NodeBrutalConfig = {
      ...cfg,
      enabled: true,
      custom_ports: [...(cfg.custom_ports || []), nextRule],
    }
    setCfg(nextCfg)
    setNewPortName('')
    setNewListenPort('')
    setNewTargetAddr('127.0.0.1:')
    setNewPortRate('')
    setNewPortProxyProto(false)
    saveConfigAndPorts(nextCfg)
  }

  const removeCustomPort = (id: string) => {
    const nextCfg: NodeBrutalConfig = {
      ...cfg,
      custom_ports: (cfg.custom_ports || []).filter((p) => p.id !== id),
    }
    setCfg(nextCfg)
    saveConfigAndPorts(nextCfg)
  }

  const toggleCustomPort = (id: string) => {
    const nextCfg: NodeBrutalConfig = {
      ...cfg,
      custom_ports: (cfg.custom_ports || []).map((p) => (p.id === id ? { ...p, enabled: !p.enabled } : p)),
    }
    setCfg(nextCfg)
    saveConfigAndPorts(nextCfg)
  }

  if (loading && !status) {
    return (
      <div className="h-full min-h-[260px] flex flex-col items-center justify-center gap-2.5 m-muted">
        <Loader2 className="w-6 h-6 animate-spin" style={{ color: 'var(--m-rose)' }} />
        <span>正在检测服务器加速引擎状态...</span>
      </div>
    )
  }

  if (loadErr && !status) {
    return (
      <div className="p-4 rounded-2xl m-rose-pill flex items-center justify-between gap-3">
        <span className="text-xs font-medium">{loadErr}</span>
        <button
          type="button"
          onClick={() => refreshAll(true)}
          className="px-3 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer"
        >
          重试
        </button>
      </div>
    )
  }

  const guardBadge = (() => {
    switch (rt?.guard_state) {
      case 'protecting':
        return { text: '拥堵保护降速中', cls: 'm-rose-pill' }
      case 'recovering':
        return { text: '正在恢复提速', cls: 'm-amber-pill' }
      case 'aggressive':
        return { text: '全速运行中', cls: 'm-teal-pill' }
      default:
        return { text: '空闲待机', cls: 'm-subtle m-muted' }
    }
  })()

  const enabledTcpInboundCount = inbounds.filter((inb) => isTCPProtocol(inb.Protocol) && inbDrafts[inb.ID]?.enabled).length
  const effectiveDisplayMbps = parsedRate ?? (rateState.configured ? rateState.configuredMbps : 0)

  return (
    <div className="space-y-4" data-brutal-workbench="true">
      {/* 1. Live Telemetry Overview Bar */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-2.5 text-xs">
        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Flame className="w-3 h-3" style={{ color: 'var(--m-rose)' }} /> 加速引擎状态
          </div>
          <div
            className="font-mono font-bold truncate"
            style={{ color: status?.brutal_loaded ? 'var(--m-teal)' : 'var(--m-amber)' }}
          >
            {status?.brutal_loaded
              ? `TCP Brutal (${status.brutal_profile === 'extreme' ? '激进版' : '稳妥版'})`
              : '尚未安装引擎'}
          </div>
          <div className="text-[10px] m-muted truncate">
            内核 {status?.kernel_version?.split('-')[0] || '—'}
            {status?.arch ? ` · ${status.arch}` : ''}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Gauge className="w-3 h-3" /> 共享 Brutal 目标带宽 / 守卫
          </div>
          <div className="font-mono font-bold flex items-center gap-1.5">
            {rateState.configured ? (
              <span>
                {Math.round(rt?.effective_pool_mbps || rateState.configuredMbps)} / {rateState.configuredMbps} Mbps
              </span>
            ) : (
              <span style={{ color: 'var(--m-amber)' }}>待设置带宽</span>
            )}
          </div>
          <div className="flex items-center gap-1.5 text-[10px] flex-wrap">
            <span className={`px-1.5 py-0.5 rounded-md font-semibold ${guardBadge.cls}`}>{guardBadge.text}</span>
            {rateState.configured && (
              <span className="m-muted font-mono">增益 {((rt?.effective_cwnd_gain || cfg.cwnd_gain) / 10).toFixed(1)}×</span>
            )}
            {masterVersion > 0 && masterVersion > appliedVersion && (
              <span className="px-1.5 py-0.5 rounded-md m-amber-pill font-mono">
                {appliedVersion > 0 ? `主控已保存 v${masterVersion} · 节点已应用 v${appliedVersion}` : `等待首次同步 v${masterVersion}`}
              </span>
            )}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Network className="w-3 h-3" /> 加速端口 & 在线连接
          </div>
          <div className="font-mono font-bold">
            {rt?.active_conns || 0} 连接 · {rt?.active_groups || 0} 人在线
          </div>
          <div className="text-[10px] m-muted">
            已开 {enabledTcpInboundCount} 个订阅节点 + {(cfg.custom_ports || []).filter((p) => p.enabled).length} 个外部端口
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Activity className="w-3 h-3" /> 实时速率 / 丢包
          </div>
          <div className="font-mono font-bold" style={{ color: 'var(--m-teal)' }}>
            {(rt?.aggregate_delivery_mbps || 0).toFixed(1)} Mbps
          </div>
          <div className="text-[10px] m-muted font-mono">
            延迟 {(rt?.avg_rtt_ms || 0).toFixed(0)}ms · 丢包 {(rt?.avg_retrans_pct || 0).toFixed(1)}% · 降速 {rt?.anti_collapse_count || 0}次
            {rt?.anti_collapse_hit_count && rt.anti_collapse_hit_count > (rt.anti_collapse_count || 0)
              ? ` (命中${rt.anti_collapse_hit_count})`
              : ''}
          </div>
        </div>
      </div>

      {lastConfigErr && (
        <div className="p-2.5 rounded-xl m-rose-pill text-[11px] flex items-center gap-2">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>最近一次配置同步报错：{lastConfigErr}</span>
        </div>
      )}

      {/* 2. Unified S13 Brutal v2 Core + Built-in TC eBPF First-Packet Dual-Send */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-3.5">
        {/* Core Engine: S13 Adaptive TCP Brutal v2 */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-rose-pill flex items-center justify-center shrink-0">
                  <Flame className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">S13 自适应 TCP Brutal v2（唯一主力引擎）</div>
                  <div className="text-[10.5px] m-muted">按设定带宽稳稳发包，晚高峰丢包不降速，大下载/看 4K 拉满最狠</div>
                </div>
              </div>
              <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${status?.brutal_loaded ? 'm-teal-pill' : 'm-amber-pill'}`}>
                {status?.brutal_loaded ? `已就绪 v${status.brutal_version || '2'}` : '未安装'}
              </span>
            </div>

            {!status?.brutal_supported ? (
              <div className="p-2.5 rounded-xl m-rose-pill text-[11px] flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>{status?.brutal_unsupported_reason || '当前服务器暂不支持安装 TCP Brutal'}</span>
              </div>
            ) : (
              <div className="space-y-2">
                <div className="text-[11px] m-muted">选择加速力度：</div>
                <div className="grid grid-cols-2 gap-2">
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('standard')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'standard' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-[11px] font-bold">稳妥版（推荐）</div>
                    <div className="text-[10px] opacity-80">日常主力 · 提速又稳定</div>
                  </button>
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('extreme')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'extreme' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-[11px] font-bold">激进版（专治烂线）</div>
                    <div className="text-[10px] opacity-80">晚高峰严重丢包再用</div>
                  </button>
                </div>
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 flex-wrap pt-1">
            <button
              type="button"
              data-brutal-install-btn="true"
              disabled={!status?.brutal_supported || isTaskRunning || !!busy}
              onClick={handleInstallBrutal}
              className="flex-1 py-2 px-3 rounded-xl m-cocoa text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'brutal_install' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Download className="w-3.5 h-3.5" />}
              {status?.brutal_loaded
                ? status.brutal_profile === brutalInstallProfile
                  ? '重装 / 更新 TCP Brutal'
                  : `切换并重装为${brutalInstallProfile === 'extreme' ? '激进版' : '稳妥版'}`
                : `一键安装 TCP Brutal (${brutalInstallProfile === 'extreme' ? '激进版' : '稳妥版'})`}
            </button>
            {status?.brutal_loaded && (
              <button
                type="button"
                disabled={isTaskRunning || !!busy}
                onClick={handleUninstallBrutal}
                className="py-2 px-3 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer disabled:opacity-50"
              >
                卸载
              </button>
            )}
          </div>
        </div>

        {/* Built-in Fused Addon: TC eBPF First-Packet Dual-Send (budget-bounded, Linux >= 5.10, zero compile) */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-violet-pill flex items-center justify-center shrink-0">
                  <Sparkles className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">首包双发秒开（内置预算受控 TC eBPF · 免编译）</div>
                  <div className="text-[10.5px] m-muted">握手与前 16 KiB 首发数据范围内按预算尝试双发（目标间隔 10 ms，节点统一预算）。旧版 Skyline 冗余设置不会自动开启此项。</div>
                </div>
              </div>
              <span
                className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${
                  isLegacyAgent
                    ? 'm-amber-pill'
                    : status?.first_packet_active
                      ? status.first_packet_degraded
                        ? 'm-amber-pill'
                        : 'm-teal-pill'
                      : cfg.first_packet_redundancy
                        ? 'm-amber-pill'
                        : 'm-card m-muted'
                }`}
              >
                {isLegacyAgent
                  ? '需升级节点 Agent'
                  : status?.first_packet_active
                    ? status.first_packet_degraded
                      ? '规则同步异常'
                      : `已挂载 · ${status.first_packet_active_ports || 0} 端口`
                    : cfg.first_packet_redundancy
                      ? '已勾选（满足条件后挂载）'
                      : '未开启（默认关闭）'}
              </span>
            </div>

            <div className="p-2.5 rounded-xl m-card border m-border text-[11px] m-muted leading-relaxed space-y-1">
              <div>
                仅复制已接管端口的出口数据。节点按共享池与独立端口合计带宽的 5% 分配副本预算，各端口共用。拥堵保护时暂停数据副本。
              </div>
              {status?.first_packet_active && (
                <div className="font-mono text-[10.5px] space-y-0.5" style={{ color: 'var(--m-teal)' }}>
                  <div>
                    本次挂载以来：已双发 {status.first_packet_cloned_pkts || 0} 包（
                    {((status.first_packet_cloned_bytes || 0) / 1024).toFixed(1)} KB）
                    {status.first_packet_ifaces && status.first_packet_ifaces.length > 0
                      ? ` · 网卡 ${status.first_packet_ifaces.join(', ')}`
                      : ''}
                  </div>
                  <div className="m-muted text-[10px]">
                    超预算跳过 {status.first_packet_budget_skipped || 0} · 长度跳过 {status.first_packet_len_skipped || 0} · 解析跳过{' '}
                    {status.first_packet_parse_skipped || 0} · 复制失败 {status.first_packet_clone_errors || 0}
                  </div>
                </div>
              )}
              {brutalRuntimeNotes(status).map(note => (
                <div key={note} style={{ color: 'var(--m-amber)' }}>{note}</div>
              ))}
              {status?.first_packet_error && (
                <div className="text-[10.5px]" style={{ color: 'var(--m-rose)' }}>
                  挂载/降级说明（不影响 Brutal 主引擎运行）：{status.first_packet_error}
                </div>
              )}
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 flex-wrap pt-1">
            <label className="inline-flex items-center gap-2 text-xs font-semibold cursor-pointer">
              <input
                type="checkbox"
                disabled={isLegacyAgent || status?.first_packet_supported === false || !!busy || (status?.external_skyline_detected && !cfg.first_packet_redundancy)}
                checked={Boolean(cfg.first_packet_redundancy)}
                onChange={(e) => {
                  void handleToggleFirstPacket(e.target.checked)
                }}
              />
              <span>
                {isLegacyAgent
                  ? '旧版 Agent 不支持（请先升级节点）'
                  : cfg.first_packet_redundancy
                    ? '已请求开启首包双发'
                    : '勾选启用首包双发秒开'}
              </span>
            </label>
            <span className="text-[10.5px] m-muted">仅修改此开关，不影响其他草稿</span>
          </div>
        </div>
      </div>

      {/* Live Install / Build Progress & Terminal Output */}
      {task && task.status !== 'idle' && (
        <div className="p-3.5 rounded-2xl m-subtle border m-border space-y-2.5">
          <div className="flex items-center justify-between gap-2 flex-wrap text-xs">
            <div className="font-bold flex items-center gap-2">
              {task.status === 'running' ? (
                <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-rose)' }} />
              ) : task.status === 'done' ? (
                <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
              ) : (
                <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              )}
              <span>{task.stage || task.status}</span>
            </div>
            <span className="font-mono text-[11px] m-muted">{task.progress_pct || 0}%</span>
          </div>
          <div className="h-2 rounded-full overflow-hidden m-card border m-border">
            <div
              className="h-full transition-all duration-300"
              style={{
                width: `${Math.max(4, task.progress_pct || 0)}%`,
                background: task.status === 'error' ? 'var(--m-danger)' : 'var(--m-teal)',
              }}
            />
          </div>
          {task.logs && task.logs.length > 0 && (
            <div className="max-h-36 overflow-y-auto rounded-xl p-2.5 font-mono text-[10.5px] leading-relaxed bg-black/80 text-emerald-300">
              {task.logs.slice(-40).map((line, i) => (
                <div key={i} className="break-all">
                  {line}
                </div>
              ))}
              <div ref={logsEndRef} />
            </div>
          )}
        </div>
      )}

      {/* 3. Server Bandwidth & Smart Allocation Settings */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3.5">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="text-xs font-bold flex items-center gap-1.5">
            <Sliders className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
            本机目标带宽与加速策略
          </div>
          <button
            type="button"
            onClick={() => void refreshLiveStatusOnly()}
            className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] inline-flex items-center gap-1 cursor-pointer"
          >
            <RefreshCw className="w-3 h-3" /> 刷新实时指标
          </button>
        </div>

        {/* Plain-language auto allocation card */}
        <div
          data-brutal-unified-engine="true"
          className="p-3.5 rounded-xl m-card border border-[var(--m-teal)]/40 space-y-2"
        >
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2">
              <Sparkles className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <span className="text-xs font-bold">自动智能分速与防断网保护（开箱即用，不用手动调）</span>
            </div>
            <span
              className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${
                cfg.strategy === 'global_pool' ? 'm-amber-pill' : 'm-teal-pill'
              }`}
            >
              {cfg.strategy === 'global_pool' ? '单人独享模式' : '自动公平分速'}
            </span>
          </div>
          <p className="text-[11px] m-muted leading-relaxed m-0">
            没人抢时自动把空闲带宽全给正在下载或看高清视频的人；多人一起用时按人头公平分配，不会因为一个人满速下载就把别人卡死；线路真的堵死时会自动收力防止断网。
          </p>
          <div className="flex flex-wrap gap-1.5 text-[10px]">
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">多人公平不互抢</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">闲置带宽自动利用</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">丢包自动加力</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">堵死自动防断网</span>
          </div>
        </div>

        {/* Unconfigured Server Rate Callout */}
        {!rateState.configured && (
          <div className="p-3 rounded-xl m-card border border-[var(--m-rose)]/50 text-[11px] space-y-1.5">
            <div className="font-bold flex items-center gap-1.5" style={{ color: 'var(--m-rose)' }}>
              <Gauge className="w-3.5 h-3.5 shrink-0" />
              <span>
                {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                  ? `「${node.name}」尚未保存共享 Brutal 目标带宽：已为你预填测速结果 ${rateState.suggestedMbps} Mbps`
                  : `「${node.name}」尚未设置过共享 Brutal 目标带宽，请先填写一次`}
              </span>
            </div>
            <div className="m-muted leading-relaxed">
              每台服务器的带宽限制都不同（支持 {MIN_BRUTAL_RATE_MBPS}~20000 Mbps）。设置并保存一次后，本机共享 Brutal 节点直接共用；独立限速端口单独核算。
              {rateState.suggestedMbps < MIN_BRUTAL_RATE_MBPS && '（如果不知道带宽是多少，可以先去「网络调优」测一次速，测完这里会自动带出实测速度）'}
            </div>
            <div className="flex items-center gap-1.5 flex-wrap pt-0.5">
              {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && (
                <button
                  type="button"
                  onClick={() => {
                    setRateInput(String(rateState.suggestedMbps))
                    setRateUserTouched(true)
                  }}
                  className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-bold cursor-pointer"
                >
                  一键采用测速值 {rateState.suggestedMbps} Mbps
                </button>
              )}
              <span className="m-muted">快速填入：</span>
              {QUICK_RATE_PRESETS.map((preset) => (
                <button
                  key={preset}
                  type="button"
                  onClick={() => {
                    setRateInput(String(preset))
                    setRateUserTouched(true)
                  }}
                  className={`px-2 py-0.5 rounded-lg border text-[11px] font-mono cursor-pointer ${
                    parsedRate === preset ? 'm-cocoa border-transparent font-bold' : 'tcpfit-tab-btn m-border'
                  }`}
                >
                  {preset >= 1000 ? `${preset / 1000}G` : `${preset}M`}
                </button>
              ))}
            </div>
          </div>
        )}

        {/* Pool Numeric Controls */}
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3 text-xs">
          <div>
            <div className="flex items-center justify-between gap-1 mb-1">
              <label className="text-[11px] m-muted">共享 Brutal 目标带宽 (Mbps)</label>
              {rateState.configured ? (
                <span className="text-[10px] px-1.5 py-0.2 rounded m-teal-pill font-semibold">已设 · 免复配</span>
              ) : (
                <span className="text-[10px] px-1.5 py-0.2 rounded m-rose-pill font-semibold">待填写</span>
              )}
            </div>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                min={MIN_BRUTAL_RATE_MBPS}
                max={20000}
                placeholder="请输入带宽，如 500"
                className="m-input w-full font-mono"
                value={rateInput}
                onChange={(e) => {
                  setRateInput(e.target.value)
                  setRateUserTouched(true)
                }}
              />
            </div>
            <div className="mt-1 text-[10px] m-muted">仅约束共享池 Brutal 连接（非全机硬整形上限；单端口独立限速单独核算）</div>
            {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && (
              <button
                type="button"
                onClick={() => {
                  setRateInput(String(rateState.suggestedMbps))
                  setRateUserTouched(true)
                  notify(`已填入测速结果：${rateState.suggestedMbps} Mbps`)
                }}
                className="mt-1 text-[10px] font-semibold underline cursor-pointer"
                style={{ color: 'var(--m-teal)' }}
              >
                采用测速值 {rateState.suggestedMbps} Mbps{rateState.suggestedSource ? ` (${rateState.suggestedSource})` : ''}
              </button>
            )}
          </div>

          <div>
            <label className="block text-[11px] m-muted mb-1">单人最高限速 (0=不限)</label>
            <input
              type="number"
              min={0}
              max={20000}
              placeholder="0 = 不限速"
              className="m-input w-full font-mono"
              value={cfg.per_client_max_mbps || 0}
              onChange={(e) => setCfg((prev) => ({ ...prev, per_client_max_mbps: Math.max(0, Number(e.target.value) || 0) }))}
            />
          </div>

          <div>
            <label className="block text-[11px] m-muted mb-1">发包积极程度（丢包自动加强）</label>
            <SkinSelect
              value={String(cfg.cwnd_gain || 20)}
              onChange={(v) => setCfg((prev) => ({ ...prev, cwnd_gain: Number(v) || 20 }))}
              options={[
                { value: '15', label: '1.5× 温和标准' },
                { value: '20', label: '2.0× 推荐（丢包自动升至 3.0×）' },
                { value: '25', label: '2.5× 偏强抢速' },
                { value: '30', label: '3.0× 强力抢速' },
                { value: '40', label: '4.0× 极猛发包' },
              ]}
              className="w-full"
            />
          </div>
        </div>

        <div className="space-y-2.5 pt-2 border-t m-border">
          <div className="flex items-center justify-between gap-3 flex-wrap">
            <label className="inline-flex items-center gap-2 text-xs cursor-pointer">
              <input
                type="checkbox"
                checked={cfg.auto_protect !== false}
                onChange={(e) => setCfg((prev) => ({ ...prev, auto_protect: e.target.checked }))}
              />
              <Shield className="w-3.5 h-3.5 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <span>开启拥堵防断网保护（推荐，线路真堵死时自动稍微收力，普通丢包不误降速）</span>
            </label>
            <button
              type="button"
              data-brutal-save-btn="true"
              disabled={!!busy || !stateLoaded}
              onClick={() => saveConfigAndPorts({ ...cfg, enabled: true })}
              className="px-4 py-2 rounded-xl m-cocoa text-xs font-bold inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'save' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
              保存配置并同步
            </button>
          </div>

          <details className="text-[11px] m-muted" open={cfg.strategy === 'global_pool' || undefined}>
            <summary className="cursor-pointer select-none inline-flex items-center gap-1.5 hover:opacity-100">
              <span>高级选项：纯单人独享模式（默认关闭，仅自己一个人用时可选）</span>
            </summary>
            <div className="mt-2 p-2.5 rounded-xl m-card border m-border">
              <label className="inline-flex items-start gap-2 cursor-pointer text-xs">
                <input
                  type="checkbox"
                  data-brutal-unisolated-toggle="true"
                  className="mt-0.5"
                  checked={cfg.strategy === 'global_pool'}
                  onChange={(e) =>
                    setCfg((prev) => ({
                      ...prev,
                      strategy: e.target.checked ? 'global_pool' : 'smart_auto',
                    }))
                  }
                />
                <span>
                  <strong className="font-semibold">开启纯单人免隔离模式</strong>
                  <span className="block text-[11px] m-muted mt-0.5">
                    关闭多人公平隔离，让所有设备连接共享同一总带宽池（仍保留防断网保护）。多人合租请务必保持关闭。
                  </span>
                </span>
              </label>
            </div>
          </details>
        </div>
      </div>

      {/* 4. Managed W-UI Subscription Inbounds */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div>
            <div className="text-xs font-bold flex items-center gap-1.5">
              <Zap className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
              本机订阅节点加速开关（客户端订阅零改动）
            </div>
            <div className="text-[11px] m-muted mt-0.5">
              开启后本机节点默认共用上方设定的本机带宽
              {effectiveDisplayMbps > 0 ? `（${effectiveDisplayMbps} Mbps）` : ''}；只有想给某个节点单独限速时才需要填右侧「单节点限速」。
            </div>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              disabled={!!busy || !stateLoaded}
              onClick={() => saveConfigAndPorts({ ...cfg, enabled: true }, inbDrafts, true)}
              className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-semibold cursor-pointer disabled:opacity-50"
            >
              全部 TCP 开启
            </button>
            <button
              type="button"
              disabled={!!busy}
              onClick={handleDisableAllTcp}
              className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold cursor-pointer"
            >
              全部关闭
            </button>
          </div>
        </div>

        {inboundsErr ? (
          <div className="p-3.5 rounded-xl m-rose-pill text-xs flex items-center justify-between gap-2">
            <span>{inboundsErr}</span>
            <button
              type="button"
              onClick={() => refreshAll(false)}
              className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold cursor-pointer shrink-0"
            >
              重试
            </button>
          </div>
        ) : inbounds.length === 0 ? (
          <div className="p-4 rounded-xl m-card border m-border text-xs m-muted text-center">
            这台服务器还没有创建 TCP 订阅节点，创建后即可在这里一键开启加速。
          </div>
        ) : (
          <div className="rounded-xl m-card border m-border overflow-x-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="border-b m-border m-muted text-[11px]">
                  <th className="px-3 py-2">订阅节点</th>
                  <th className="px-3 py-2">协议 / 端口</th>
                  <th className="px-3 py-2">加速开关</th>
                  <th className="px-3 py-2">单节点限速 (可选)</th>
                  <th className="px-3 py-2">实时状态</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--m-border)]">
                {inbounds.map((inb) => {
                  const tcpOk = isTCPProtocol(inb.Protocol)
                  const draft = inbDrafts[inb.ID] || { enabled: false, engine: '', rate_mbps: 0 }
                  const metric = portMetricByKey['inbound:' + inb.Tag]
                  return (
                    <tr key={inb.ID}>
                      <td className="px-3 py-2">
                        <div className="font-semibold">{inb.Name}</div>
                        <div className="text-[10px] font-mono m-muted">{inb.Tag}</div>
                      </td>
                      <td className="px-3 py-2 font-mono">
                        <span className="px-1.5 py-0.5 rounded m-rose-pill text-[10px] font-semibold mr-1.5">
                          {inb.Protocol.toUpperCase()}
                        </span>
                        :{inb.ListenPort}
                      </td>
                      <td className="px-3 py-2">
                        {!tcpOk ? (
                          <span className="text-[10px] m-muted">自带高速协议</span>
                        ) : (
                          <button
                            type="button"
                            data-brutal-toggle-inbound={inb.ID}
                            onClick={() =>
                              setInbDrafts((prev) => ({
                                ...prev,
                                [inb.ID]: { ...(prev[inb.ID] || draft), enabled: !draft.enabled },
                              }))
                            }
                            className={`px-2.5 py-1 rounded-full text-[10.5px] font-semibold cursor-pointer ${
                              draft.enabled ? 'm-teal-pill' : 'm-subtle m-muted'
                            }`}
                          >
                            {draft.enabled ? '⚡ 已开启' : '未开启'}
                          </button>
                        )}
                      </td>
                      <td className="px-3 py-2">
                        {tcpOk ? (
                          <PortRateInput
                            label={`入站 #${inb.ID} 的独立限速（Mbps）`}
                            rate={draft.rate_mbps}
                            placeholder={effectiveDisplayMbps > 0 ? `共用 ${effectiveDisplayMbps}M` : '留空=共用本机'}
                            onChange={(rate_mbps) => setInbDrafts((prev) => ({
                              ...prev,
                              [inb.ID]: { ...(prev[inb.ID] || draft), rate_mbps },
                            }))}
                          />
                        ) : (
                          <span className="text-[10px] m-muted">—</span>
                        )}
                      </td>
                      <td className="px-3 py-2 font-mono text-[10.5px]">
                        {metric ? (
                          <div className="space-y-0.5">
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <span className={metric.engine_active === 'fallback' ? 'text-amber-500' : 'text-emerald-500 font-semibold'}>
                                {metric.engine_active.toUpperCase()} · {metric.delivery_rate_mbps.toFixed(1)}M
                              </span>
                              {metric.custom_pool && (
                                <span className="px-1 py-0.2 rounded m-amber-pill text-[9.5px]">独立池</span>
                              )}
                            </div>
                            <div className="text-[10px] m-muted">
                              {metric.active_conns}流{' · '}延迟 {metric.avg_rtt_ms.toFixed(0)}ms · 丢包 {metric.retrans_pct.toFixed(1)}%
                            </div>
                            {(metric.loopback_conns || 0) > 0 && (
                              <div className="text-[10px] text-amber-500">
                                检测到回环来源（可能经 443 共享入口），公网段未直接接管
                              </div>
                            )}
                            {metric.last_error && (
                              <div className="text-[10px] text-amber-500 truncate max-w-[220px]" title={metric.last_error}>
                                {metric.last_error}
                              </div>
                            )}
                          </div>
                        ) : draft.enabled ? (
                          <span className="m-muted">点保存后生效</span>
                        ) : (
                          <span className="m-muted">普通直连</span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {/* 5. Custom External Transparent TCP Port Wrappers */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div>
          <div className="text-xs font-bold flex items-center gap-1.5">
            <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-violet)' }} />
            外部端口加速（可选 · 给面板外的自建服务套加速）
            {!!cfg.custom_ports?.length && (
              <button
                type="button"
                disabled={!!busy || !stateLoaded}
                onClick={() => saveConfigAndPorts()}
                className="ml-auto m-cocoa px-2 py-1 rounded-lg cursor-pointer disabled:opacity-50"
              >
                保存全部配置
              </button>
            )}
          </div>
          <div className="text-[11px] m-muted mt-0.5">
            如果你在服务器上单独跑了其他程序（比如独立 Nginx / 自建代理），可以在这里加一个加速入口转发过去，不用装额外软件。
          </div>
        </div>

        {(cfg.custom_ports || []).length > 0 && (
          <div className="space-y-1.5">
            {(cfg.custom_ports || []).map((cp) => {
              const metric = portMetricByKey['custom:' + cp.id]
              return (
                <div key={cp.id} className="p-2.5 rounded-xl m-card border m-border flex items-center justify-between gap-2 flex-wrap text-xs">
                  <div className="flex items-center gap-2 flex-wrap">
                    <button
                      type="button"
                      onClick={() => toggleCustomPort(cp.id)}
                      className={`px-2 py-0.5 rounded-full text-[10px] font-semibold cursor-pointer ${
                        cp.enabled ? 'm-teal-pill' : 'm-subtle m-muted'
                      }`}
                    >
                      {cp.enabled ? '运行中' : '已停用'}
                    </button>
                    <span className="font-semibold">{cp.name}</span>
                    <span className="font-mono text-[11px] m-muted">
                      :{cp.listen_port} → {cp.target_addr}
                    </span>
                    <label className="inline-flex items-center gap-1 m-muted">
                      <PortRateInput
                        label={`端口 ${cp.listen_port} 的独立限速（Mbps）`}
                        rate={cp.rate_mbps}
                        placeholder="共用本机"
                        onChange={(rate_mbps) => setCfg((prev) => ({
                          ...prev,
                          custom_ports: prev.custom_ports?.map(p => p.id === cp.id ? { ...p, rate_mbps } : p),
                        }))}
                      />
                      Mbps
                    </label>
                    {cp.proxy_protocol && <span className="px-1.5 py-0.5 rounded m-violet-pill text-[10px]">PROXY v2</span>}
                    {metric && (
                      <span className="font-mono text-[10px]" style={{ color: 'var(--m-teal)' }}>
                        {metric.active_conns}流 · {metric.delivery_rate_mbps.toFixed(1)} Mbps
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => removeCustomPort(cp.id)}
                    className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                    title="删除自定义端口规则"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              )
            })}
          </div>
        )}

        <div className="grid grid-cols-2 sm:grid-cols-12 gap-2 items-end text-xs">
          <div className="sm:col-span-3">
            <label className="block text-[10px] m-muted mb-1">备注名称</label>
            <input
              className="m-input w-full"
              placeholder="如: 外部Reality"
              value={newPortName}
              onChange={(e) => setNewPortName(e.target.value)}
            />
          </div>
          <div className="sm:col-span-2">
            <label className="block text-[10px] m-muted mb-1">对外监听端口</label>
            <input
              type="number"
              className="m-input w-full font-mono"
              placeholder="2443"
              value={newListenPort}
              onChange={(e) => setNewListenPort(e.target.value)}
            />
          </div>
          <div className="sm:col-span-3">
            <label className="block text-[10px] m-muted mb-1">转发目标 (IP:端口)</label>
            <input
              className="m-input w-full font-mono"
              placeholder="127.0.0.1:443"
              value={newTargetAddr}
              onChange={(e) => setNewTargetAddr(e.target.value)}
            />
          </div>
          <div className="sm:col-span-2">
            <label className="block text-[10px] m-muted mb-1">单独限速（5–20000 Mbps）</label>
            <input
              type="number"
              min={0}
              max={20000}
              placeholder="留空=共用"
              className="m-input w-full font-mono"
              value={newPortRate}
              onChange={(e) => setNewPortRate(e.target.value)}
            />
          </div>
          <div className="sm:col-span-2 flex items-center gap-1.5">
            <button
              type="button"
              disabled={!!busy}
              onClick={addCustomPort}
              className="w-full py-2 px-3 rounded-xl m-cocoa text-xs font-bold inline-flex items-center justify-center gap-1 cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5" /> 添加
            </button>
          </div>
        </div>
        <label className="inline-flex items-center gap-1.5 text-[11px] m-muted cursor-pointer">
          <input
            type="checkbox"
            checked={newPortProxyProto}
            onChange={(e) => setNewPortProxyProto(e.target.checked)}
          />
          <span>透传客户端真实 IP（PROXY Protocol v2，仅目标程序支持时勾选）</span>
        </label>
      </div>
    </div>
  )
}
