import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Cpu,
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
  createLatestRequestGuard,
  isTCPProtocol,
  parseRateMbpsInput,
  pollBrutalTask,
  resolveServerRateState,
} from '../pages/drool/brutalTask'
import { normalizeBrutalStrategy } from '../pages/nodes/inboundEdit'

const QUICK_RATE_PRESETS = [100, 200, 500, 1000, 2500]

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
  skyline_preset: 'aggressive',
  skyline_redundancy: true,
  custom_ports: [],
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
    engine: spec?.engine || '',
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

  // Node-level config draft
  const [cfg, setCfg] = useState<NodeBrutalConfig>(() => {
    try {
      const parsed = JSON.parse(node.brutal_config_json || '{}')
      return {
        ...DEFAULT_BRUTAL_CFG,
        ...parsed,
        strategy: normalizeUiStrategy(parsed?.strategy),
        custom_ports: Array.isArray(parsed?.custom_ports) ? parsed.custom_ports : [],
      }
    } catch {
      return { ...DEFAULT_BRUTAL_CFG }
    }
  })

  // Dedicated rate input text so unconfigured servers start blank (or pre-filled from speed test) instead of silently showing 200
  const [rateInput, setRateInput] = useState('')

  // Kernel build intensity profile selector
  const [brutalInstallProfile, setBrutalInstallProfile] = useState<'standard' | 'extreme'>('standard')
  const [skylinePreset, setSkylinePreset] = useState<'default' | 'aggressive' | 'high_loss'>('aggressive')
  const [skylineRedundancy, setSkylineRedundancy] = useState(true)

  // Node inbounds for per-port transparent takeover
  const [inbounds, setInbounds] = useState<BrutalInboundItem[]>([])
  const [inboundsLoaded, setInboundsLoaded] = useState(false)
  const [inboundsErr, setInboundsErr] = useState('')
  const [inbDrafts, setInbDrafts] = useState<Record<number, InboundBrutalSpec>>({})

  // New custom external port form
  const [newPortName, setNewPortName] = useState('')
  const [newListenPort, setNewListenPort] = useState('')
  const [newTargetAddr, setNewTargetAddr] = useState('127.0.0.1:')
  const [newPortRate, setNewPortRate] = useState('')
  const [newPortProxyProto, setNewPortProxyProto] = useState(false)

  const refreshGuardRef = useRef(createLatestRequestGuard())
  const logsEndRef = useRef<HTMLDivElement | null>(null)
  const activeNodeIdRef = useRef(node.id)
  const mountedRef = useRef(true)
  activeNodeIdRef.current = node.id

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      refreshGuardRef.current.cancel()
    }
  }, [])

  const rateState = useMemo(() => resolveServerRateState(status), [status])
  const parsedRate = useMemo(() => parseRateMbpsInput(rateInput), [rateInput])
  const isArmHost = Boolean(status?.arch && status.arch !== 'amd64')

  const sendCmd = async (action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${node.id}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || 'Agent 执行失败')
    return parseOutput(res?.output)
  }

  const refreshAll = async (showSpinner = false) => {
    const targetNodeId = node.id
    const { id: reqId, signal } = refreshGuardRef.current.begin()
    if (showSpinner) setLoading(true)
    setLoadErr('')
    setInboundsErr('')
    try {
      const [hostRes, inbRes] = await Promise.allSettled([
        sendCmd('brutal_detect', {}, signal) as Promise<BrutalHostStatus>,
        apiFetch<BrutalInboundItem[]>(`./api/inbounds?view=brutal&node_id=${targetNodeId}`, { signal }),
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
      if (hostSt?.config) {
        setCfg((prev) => ({
          ...DEFAULT_BRUTAL_CFG,
          ...hostSt.config,
          strategy: normalizeUiStrategy(hostSt.config?.strategy),
          custom_ports: Array.isArray(hostSt.config?.custom_ports) ? hostSt.config!.custom_ports! : prev.custom_ports || [],
        }))
        if (hostSt.config.skyline_preset) setSkylinePreset(hostSt.config.skyline_preset)
        if (typeof hostSt.config.skyline_redundancy === 'boolean') setSkylineRedundancy(hostSt.config.skyline_redundancy)
      }
      setRateInput(resolveServerRateState(hostSt).initialInput)

      if (inbRes.status === 'fulfilled') {
        const mine = Array.isArray(inbRes.value) ? inbRes.value : []
        setInbounds(mine)
        setInboundsLoaded(true)
        setInboundsErr('')
        const drafts: Record<number, InboundBrutalSpec> = {}
        mine.forEach((it) => {
          drafts[it.ID] = normalizeInboundSpec(it.tcpBrutal)
        })
        setInbDrafts(drafts)
      } else {
        setInboundsLoaded(false)
        setInboundsErr((inbRes.reason as any)?.message || '读取节点入站列表失败，请重试')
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
    setInboundsLoaded(false)
    setInboundsErr('')
    setRateInput('')
    refreshAll(true)
    return () => {
      refreshGuardRef.current.cancel()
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
          if (next.status !== 'running') {
            await refreshAll(false)
            if (active && mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated?.()
          }
          return
        }
        if (!finished) return
        if (next.status === 'done') {
          notify(next.stage || '加速引擎操作已完成')
        } else if (next.status === 'error') {
          notify('引擎操作失败（已自动清理残留）：' + (next.error || '请查看下方日志'), 'err')
        }
        await refreshAll(false)
        if (active && mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated?.()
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
      message: `确认从「${node.name}」卸载 TCP Brutal？卸载后节点会自动恢复普通网络发送，不会断连。`,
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

  const handleInstallSkyline = async () => {
    setBusy('skyline_install')
    try {
      const st: BrutalInstallTask = await sendCmd('skyline_install', {
        preset: skylinePreset,
        redundancy: skylineRedundancy,
      })
      setTask(st)
      notify(
        isArmHost
          ? '已启动 Skyline Speeder 安装（ARM 芯片需本机编译约 3~8 分钟，失败会自动清理残留）...'
          : '已启动 Skyline Speeder 安装任务...',
      )
    } catch (err: any) {
      notify('安装 Skyline 失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleConfigureSkyline = async (action: 'enable' | 'drain' | '') => {
    setBusy('skyline_cfg')
    try {
      const out = await sendCmd('skyline_configure', {
        action,
        preset: skylinePreset,
        redundancy: skylineRedundancy,
      })
      if (out?.status) setStatus(out.status)
      notify(out?.output || 'Skyline 参数已生效')
    } catch (err: any) {
      notify('调整 Skyline 参数失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleUninstallSkyline = async () => {
    const ok = await confirm({
      title: '卸载 Skyline Speeder',
      message: `确认卸载「${node.name}」上的 Skyline Speeder 并恢复原网络配置？`,
      confirmLabel: '确认卸载',
      danger: true,
    })
    if (!ok) return
    setBusy('skyline_uninstall')
    try {
      const st: BrutalInstallTask = await sendCmd('skyline_uninstall', {})
      setTask(st)
      notify('正在卸载 Skyline Speeder...')
    } catch (err: any) {
      notify('卸载失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const saveConfigAndPorts = async (
    nextCfg: NodeBrutalConfig = cfg,
    nextInbDrafts: Record<number, InboundBrutalSpec> = inbDrafts,
    toggleAll?: boolean,
  ) => {
    const isDisablingAll = toggleAll === false
    const needsBrutalRate =
      !isDisablingAll &&
      (nextCfg.default_engine !== 'skyline' ||
        Object.values(nextInbDrafts).some((d) => d?.enabled && d.engine === 'brutal'))

    if (needsBrutalRate && parsedRate === null) {
      notify(`请先填写「${node.name}」的服务器带宽上限（10~20000 Mbps），设置好一次后本机节点以后自动共用`, 'err')
      return
    }

    const rateReady = parsedRate !== null
    setBusy('save')
    try {
      const payload: any = {
        config: {
          ...nextCfg,
          rate_configured: rateReady ? true : rateState.configured,
          total_rate_mbps: rateReady ? parsedRate : rateState.configured ? rateState.configuredMbps : 0,
          kernel_profile: brutalInstallProfile,
          skyline_preset: skylinePreset,
          skyline_redundancy: skylineRedundancy,
        },
      }
      if (typeof toggleAll === 'boolean') {
        payload.toggle_all_tcp = toggleAll
      } else if (inboundsLoaded) {
        payload.inbound_overrides = nextInbDrafts
      }
      await apiFetch(`./api/nodes/${node.id}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify(payload),
      })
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
    if (cfg.default_engine !== 'skyline' && parsedRate === null) {
      notify(`请先填写「${node.name}」的服务器带宽上限（10~20000 Mbps）后再添加加速端口`, 'err')
      return
    }
    const nextRule: CustomBrutalPort = {
      id: `cp-${lp}-${Date.now().toString(36).slice(-4)}`,
      name: newPortName.trim() || `自定义端口 :${lp}`,
      enabled: true,
      listen_port: lp,
      target_addr: target,
      rate_mbps: Math.max(0, Number(newPortRate) || 0),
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
  const defaultEngineLabel =
    cfg.default_engine === 'skyline'
      ? '跟本机默认 (Skyline)'
      : cfg.default_engine === 'auto'
        ? '跟本机默认 (自动)'
        : '跟本机默认 (Brutal)'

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
            style={{ color: status?.brutal_loaded || status?.skyline_active ? 'var(--m-teal)' : 'var(--m-amber)' }}
          >
            {status?.brutal_loaded
              ? `TCP Brutal (${status.brutal_profile === 'extreme' ? '激进版' : '稳妥版'})`
              : status?.skyline_active
                ? 'Skyline 已激活'
                : '尚未安装引擎'}
          </div>
          <div className="text-[10px] m-muted truncate">
            内核 {status?.kernel_version?.split('-')[0] || '—'}
            {status?.arch ? ` · ${status.arch}` : ''}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Gauge className="w-3 h-3" /> 本机带宽上限 / 状态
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
            延迟 {(rt?.avg_rtt_ms || 0).toFixed(0)}ms · 丢包 {(rt?.avg_retrans_pct || 0).toFixed(1)}% · 保护 {rt?.anti_collapse_count || 0}次
          </div>
        </div>
      </div>

      {/* 2. Dual-Engine Kernel Management */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-3.5">
        {/* Engine A: TCP Brutal */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-rose-pill flex items-center justify-center shrink-0">
                  <Flame className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">TCP Brutal（主力推荐 · 什么机器都能装）</div>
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

        {/* Engine B: Skyline Speeder */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-violet-pill flex items-center justify-center shrink-0">
                  <Sparkles className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">Skyline Speeder（高内核尝鲜 · 免填速率）</div>
                  <div className="text-[10.5px] m-muted">不用填带宽自己探速，新连接开头双发抢跑，网页/短视频秒开更跟手</div>
                </div>
              </div>
              <span
                className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${
                  status?.skyline_active
                    ? 'm-teal-pill'
                    : status?.skyline_supported
                      ? 'm-violet-pill'
                      : 'm-card m-muted'
                }`}
              >
                {status?.skyline_active ? '已激活' : status?.skyline_supported ? '新内核可用' : '需 6.12+ 内核'}
              </span>
            </div>

            {!status?.skyline_supported ? (
              <div className="p-2.5 rounded-xl m-card border m-border text-[11px] m-muted flex items-start gap-2">
                <Cpu className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-violet)' }} />
                <span>{status?.skyline_unsupported_reason || '需要 Linux 6.12 以上新内核才能安装 Skyline Speeder'}</span>
              </div>
            ) : (
              <div className="space-y-2">
                <div className="grid grid-cols-2 gap-2 items-center">
                  <div>
                    <div className="text-[10px] m-muted mb-1">抢速力度</div>
                    <SkinSelect
                      value={skylinePreset}
                      onChange={(v) => setSkylinePreset(v as any)}
                      options={[
                        { value: 'aggressive', label: '激进提速（推荐）' },
                        { value: 'high_loss', label: '跨境抗丢包' },
                        { value: 'default', label: '温和均衡' },
                      ]}
                      className="w-full"
                    />
                  </div>
                  <label className="flex items-center gap-2 p-2 rounded-xl m-card border m-border cursor-pointer mt-3.5 text-[11px]">
                    <input
                      type="checkbox"
                      checked={skylineRedundancy}
                      onChange={(e) => setSkylineRedundancy(e.target.checked)}
                    />
                    <span>网页首包双发秒开</span>
                  </label>
                </div>
                {isArmHost && !status?.skyline_installed && (
                  <div className="text-[10.5px] px-2.5 py-1.5 rounded-lg m-amber-pill">
                    检测到 ARM 服务器：官方暂无预编译包，首次安装会本机源码编译约 3~8 分钟，失败会自动清理残留。
                  </div>
                )}
              </div>
            )}
          </div>

          <div className="flex items-center gap-2 flex-wrap pt-1">
            {!status?.skyline_installed ? (
              <button
                type="button"
                disabled={!status?.skyline_supported || isTaskRunning || !!busy}
                onClick={handleInstallSkyline}
                className="flex-1 py-2 px-3 rounded-xl m-cocoa text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer disabled:opacity-45"
              >
                {busy === 'skyline_install' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Download className="w-3.5 h-3.5" />}
                {status?.skyline_supported ? '一键安装 Skyline Speeder' : '需升级内核 ≥ 6.12 解锁'}
              </button>
            ) : (
              <>
                <button
                  type="button"
                  disabled={isTaskRunning || !!busy}
                  onClick={() => handleConfigureSkyline('enable')}
                  className="flex-1 py-2 px-3 rounded-xl m-cocoa text-xs font-bold cursor-pointer disabled:opacity-50"
                >
                  应用参数并启用
                </button>
                <button
                  type="button"
                  disabled={isTaskRunning || !!busy}
                  onClick={() => handleConfigureSkyline('drain')}
                  className="py-2 px-3 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer disabled:opacity-50"
                >
                  平滑暂停
                </button>
                <button
                  type="button"
                  disabled={isTaskRunning || !!busy}
                  onClick={handleUninstallSkyline}
                  className="py-2 px-3 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer disabled:opacity-50"
                >
                  卸载
                </button>
              </>
            )}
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
            本机带宽上限与加速策略（改完马上生效，不断线）
          </div>
          <button
            type="button"
            onClick={() => refreshAll(false)}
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
                {rateState.suggestedMbps >= 10
                  ? `「${node.name}」尚未保存带宽上限：已为你预填测速结果 ${rateState.suggestedMbps} Mbps`
                  : `「${node.name}」尚未设置过带宽上限，请先填写一次`}
              </span>
            </div>
            <div className="m-muted leading-relaxed">
              每台服务器的带宽限制都不同。设置并保存一次后，这台机器上所有节点以后直接共用，无需二次设置。
              {rateState.suggestedMbps < 10 && '（如果不知道带宽是多少，可以先去「网络调优」测一次速，测完这里会自动带出实测速度）'}
            </div>
            <div className="flex items-center gap-1.5 flex-wrap pt-0.5">
              {rateState.suggestedMbps >= 10 && (
                <button
                  type="button"
                  onClick={() => setRateInput(String(rateState.suggestedMbps))}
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
                  onClick={() => setRateInput(String(preset))}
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
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 text-xs">
          <div>
            <div className="flex items-center justify-between gap-1 mb-1">
              <label className="text-[11px] m-muted">本机总带宽上限 (Mbps)</label>
              {rateState.configured ? (
                <span className="text-[10px] px-1.5 py-0.2 rounded m-teal-pill font-semibold">已设 · 免复配</span>
              ) : (
                <span className="text-[10px] px-1.5 py-0.2 rounded m-rose-pill font-semibold">待填写</span>
              )}
            </div>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                min={10}
                max={20000}
                placeholder="请输入带宽，如 500"
                className="m-input w-full font-mono"
                value={rateInput}
                onChange={(e) => setRateInput(e.target.value)}
              />
            </div>
            {rateState.suggestedMbps >= 10 && (
              <button
                type="button"
                onClick={() => {
                  setRateInput(String(rateState.suggestedMbps))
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

          <div>
            <label className="block text-[11px] m-muted mb-1">本机默认加速引擎</label>
            <SkinSelect
              value={cfg.default_engine || 'brutal'}
              onChange={(v) => setCfg((prev) => ({ ...prev, default_engine: v as any }))}
              options={[
                { value: 'brutal', label: 'TCP Brutal（主力全兼容）' },
                { value: 'skyline', label: status?.skyline_active ? 'Skyline Speeder（免填速率）' : 'Skyline（未装时自动用 Brutal）' },
                { value: 'auto', label: '自动选用已装引擎' },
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
              disabled={!!busy}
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
              disabled={!!busy}
              onClick={() => saveConfigAndPorts({ ...cfg, enabled: true }, inbDrafts, true)}
              className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-semibold cursor-pointer"
            >
              全部 TCP 开启
            </button>
            <button
              type="button"
              disabled={!!busy}
              onClick={() => saveConfigAndPorts(cfg, inbDrafts, false)}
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
                  <th className="px-3 py-2">加速引擎</th>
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
                          <SkinSelect
                            value={draft.engine || ''}
                            onChange={(v) =>
                              setInbDrafts((prev) => ({
                                ...prev,
                                [inb.ID]: { ...(prev[inb.ID] || draft), engine: v as any },
                              }))
                            }
                            options={[
                              { value: '', label: defaultEngineLabel },
                              { value: 'brutal', label: '强制用 TCP Brutal' },
                              { value: 'skyline', label: '强制用 Skyline' },
                            ]}
                            className="w-44"
                          />
                        ) : (
                          <span className="text-[10px] m-muted">—</span>
                        )}
                      </td>
                      <td className="px-3 py-2">
                        {tcpOk ? (
                          <input
                            type="number"
                            min={0}
                            max={20000}
                            placeholder={effectiveDisplayMbps > 0 ? `共用 ${effectiveDisplayMbps}M` : '留空=共用本机'}
                            value={draft.rate_mbps ? String(draft.rate_mbps) : ''}
                            onChange={(e) => {
                              const v = e.target.value.trim()
                              setInbDrafts((prev) => ({
                                ...prev,
                                [inb.ID]: {
                                  ...(prev[inb.ID] || draft),
                                  rate_mbps: v ? Math.max(0, Number(v) || 0) : 0,
                                },
                              }))
                            }}
                            className="m-input w-28 font-mono py-1"
                          />
                        ) : (
                          <span className="text-[10px] m-muted">—</span>
                        )}
                      </td>
                      <td className="px-3 py-2 font-mono text-[10.5px]">
                        {metric ? (
                          <div className="space-y-0.5">
                            <span className={metric.engine_active === 'fallback' ? 'text-amber-500' : 'text-emerald-500 font-semibold'}>
                              {metric.engine_active.toUpperCase()} · {metric.delivery_rate_mbps.toFixed(1)}M
                            </span>
                            <div className="text-[10px] m-muted">
                              {metric.active_conns}流 · 延迟 {metric.avg_rtt_ms.toFixed(0)}ms · 丢包 {metric.retrans_pct.toFixed(1)}%
                            </div>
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
                    {cp.rate_mbps ? (
                      <span className="px-1.5 py-0.5 rounded m-amber-pill text-[10px] font-mono">{cp.rate_mbps} Mbps</span>
                    ) : (
                      <span className="px-1.5 py-0.5 rounded m-subtle text-[10px] m-muted">共用本机总带宽</span>
                    )}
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
            <label className="block text-[10px] m-muted mb-1">单独限速 (留空=共用)</label>
            <input
              type="number"
              min={0}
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
