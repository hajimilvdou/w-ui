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
import { createLatestRequestGuard, isTCPProtocol, pollBrutalTask } from '../pages/drool/brutalTask'
import { normalizeBrutalStrategy } from '../pages/nodes/inboundEdit'

const DEFAULT_BRUTAL_CFG: NodeBrutalConfig = {
  enabled: false,
  default_engine: 'brutal',
  strategy: 'smart_auto',
  auto_protect: true,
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
  const [newPortRate, setNewPortRate] = useState('0')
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
      if (hostSt?.brutal_profile === 'extreme') {
        setBrutalInstallProfile('extreme')
      }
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
          notify('引擎操作失败：' + (next.error || '请查看下方日志'), 'err')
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
        title: '编译极限高丢包补偿版 TCP Brutal v2',
        message:
          '极限抢占版将内核 MIN_ACK_RATE_PERCENT 从 80% 放宽至 55%（最高 1.82x 丢包补偿，专治 25%~40% 晚高峰极端丢包）。确定编译安装？',
        confirmLabel: '确认编译极限版',
      })
      if (!ok) return
    }
    setBusy('brutal_install')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_install', { profile: brutalInstallProfile })
      setTask(st)
      notify(`已启动 TCP Brutal v2 (${brutalInstallProfile === 'extreme' ? '极限抢占版' : '标准原版'}) 后台编译安装...`)
    } catch (err: any) {
      notify('启动安装失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleUninstallBrutal = async () => {
    const ok = await confirm({
      title: '卸载 TCP Brutal 内核模块',
      message: `确认从「${node.name}」卸载 tcp-brutal 模块？卸载后已接管端口将自动回退系统默认拥塞控制（不断连）。`,
      confirmLabel: '确认卸载',
      danger: true,
    })
    if (!ok) return
    setBusy('brutal_uninstall')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_uninstall', {})
      setTask(st)
      notify('正在卸载 TCP Brutal 内核模块...')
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
      notify('已启动 Skyline Speeder (skyline_cc eBPF) 安装任务...')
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
      notify(out?.output || 'Skyline Speeder 运行参数已热更新')
    } catch (err: any) {
      notify('调整 Skyline 参数失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleUninstallSkyline = async () => {
    const ok = await confirm({
      title: '卸载 Skyline Speeder',
      message: `确认卸载「${node.name}」上的 Skyline Speeder 并恢复安装前的拥塞控制？`,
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
    toggleAll?: boolean
  ) => {
    setBusy('save')
    try {
      const payload: any = {
        config: {
          ...nextCfg,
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
      notify('TCP 狂暴加速策略与透明端口配置已保存，等待节点同步')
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
    setNewPortRate('0')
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
        <span>正在探测 TCP Brutal v2 / Skyline Speeder 内核能力与透明接管端口...</span>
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
        return { text: '防自崩回调中', cls: 'm-rose-pill' }
      case 'recovering':
        return { text: '向上探顶中', cls: 'm-amber-pill' }
      case 'aggressive':
        return { text: '满血暴力压榨', cls: 'm-teal-pill' }
      default:
        return { text: '待机监听中', cls: 'm-subtle m-muted' }
    }
  })()

  const enabledTcpInboundCount = inbounds.filter((inb) => isTCPProtocol(inb.Protocol) && inbDrafts[inb.ID]?.enabled).length

  return (
    <div className="space-y-4" data-brutal-workbench="true">
      {/* 1. Live Telemetry Overview Bar */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-2.5 text-xs">
        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Flame className="w-3 h-3" style={{ color: 'var(--m-rose)' }} /> 加速内核状态
          </div>
          <div className="font-mono font-bold truncate" style={{ color: status?.brutal_loaded || status?.skyline_active ? 'var(--m-teal)' : 'var(--m-amber)' }}>
            {status?.brutal_loaded
              ? `Brutal v${status.brutal_version || '2'} ${status.brutal_profile === 'extreme' ? '(极限55%)' : '(标准80%)'}`
              : status?.skyline_active
                ? 'Skyline eBPF 激活'
                : '尚未安装内核引擎'}
          </div>
          <div className="text-[10px] m-muted truncate">
            {status?.kernel_version?.split('-')[0] || '—'} · 队列 {status?.active_qdisc || '—'}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Gauge className="w-3 h-3" /> 暴力共享池 / 守卫
          </div>
          <div className="font-mono font-bold flex items-center gap-1.5">
            <span>
              {Math.round(rt?.effective_pool_mbps || cfg.total_rate_mbps)} / {cfg.total_rate_mbps} Mbps
            </span>
          </div>
          <div className="flex items-center gap-1.5 text-[10px] flex-wrap">
            <span className={`px-1.5 py-0.5 rounded-md font-semibold ${guardBadge.cls}`}>{guardBadge.text}</span>
            <span className="m-muted font-mono">
              增益 {((rt?.effective_cwnd_gain || cfg.cwnd_gain) / 10).toFixed(1)}x
              {rt?.current_tick_ms ? ` · ${rt.current_tick_ms}ms` : ''}
            </span>
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Network className="w-3 h-3" /> 透明接管端口 & 连接
          </div>
          <div className="font-mono font-bold">
            {rt?.active_conns || 0} 活跃连接 · {rt?.active_groups || 0} 组
            {((rt?.demanding_groups || 0) > 0 || (rt?.app_limited_groups || 0) > 0) && (
              <span className="ml-1 text-[10px] font-normal m-muted">
                ({rt?.demanding_groups || 0}重载/{rt?.app_limited_groups || 0}轻流)
              </span>
            )}
          </div>
          <div className="text-[10px] m-muted">
            已接管 {enabledTcpInboundCount} 订阅端口 + {(cfg.custom_ports || []).filter((p) => p.enabled).length} 自定义端口
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Activity className="w-3 h-3" /> 实时交付 / 重传补偿
          </div>
          <div className="font-mono font-bold" style={{ color: 'var(--m-teal)' }}>
            {(rt?.aggregate_delivery_mbps || 0).toFixed(1)} Mbps
          </div>
          <div className="text-[10px] m-muted font-mono">
            RTT {(rt?.avg_rtt_ms || 0).toFixed(0)}ms · 重传 {(rt?.avg_retrans_pct || 0).toFixed(1)}% · 防崩 {rt?.anti_collapse_count || 0}次
          </div>
        </div>
      </div>

      {/* 2. Dual-Engine Kernel Management */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-3.5">
        {/* Engine A: TCP Brutal v2 DKMS */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-rose-pill flex items-center justify-center shrink-0">
                  <Flame className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">TCP Brutal v2 内核引擎（主力 · Linux ≥ 5.10）</div>
                  <div className="text-[10px] m-muted">单边发包暴力加速 · 支持内核 group_id 共享时钟</div>
                </div>
              </div>
              <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${status?.brutal_loaded ? 'm-teal-pill' : 'm-amber-pill'}`}>
                {status?.brutal_loaded
                  ? `已就绪 v${status.brutal_version || '2'}${status.brutal_v2 ? ' · v2分组' : ''}`
                  : '未安装'}
              </span>
            </div>

            {!status?.brutal_supported ? (
              <div className="p-2.5 rounded-xl m-rose-pill text-[11px] flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>{status?.brutal_unsupported_reason || '当前内核环境不支持加载 TCP Brutal'}</span>
              </div>
            ) : (
              <div className="space-y-2">
                <div className="text-[11px] m-muted">内核丢包补偿编译档位：</div>
                <div className="grid grid-cols-2 gap-2">
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('standard')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'standard' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-[11px] font-bold">标准原版 (80%)</div>
                    <div className="text-[10px] opacity-80">最高 1.25× 补偿 · 稳健耐操</div>
                  </button>
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('extreme')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'extreme' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-[11px] font-bold">极限抢占版 (55%)</div>
                    <div className="text-[10px] opacity-80">最高 1.82× 补偿 · 专治烂线</div>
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
                  ? '重装 / 更新 Brutal v2'
                  : `重编切换为${brutalInstallProfile === 'extreme' ? '极限版' : '标准版'}`
                : `一键安装 Brutal v2 (${brutalInstallProfile === 'extreme' ? '极限版' : '标准版'})`}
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

        {/* Engine B: Skyline Speeder eBPF (Linux >= 6.12 + BTF) */}
        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="w-7 h-7 rounded-xl m-violet-pill flex items-center justify-center shrink-0">
                  <Sparkles className="w-4 h-4" />
                </span>
                <div>
                  <div className="text-xs font-bold">Skyline Speeder eBPF（次世代 · Linux ≥ 6.12）</div>
                  <div className="text-[10px] m-muted">免填速率自适应 · 握手与前 64KiB 10ms 双发秒开</div>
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
                {status?.skyline_active ? 'skyline_cc 已激活' : status?.skyline_supported ? '高内核已解锁' : '待升级内核'}
              </span>
            </div>

            {!status?.skyline_supported ? (
              <div className="p-2.5 rounded-xl m-card border m-border text-[11px] m-muted flex items-start gap-2">
                <Cpu className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-violet)' }} />
                <span>{status?.skyline_unsupported_reason || '需要 Linux ≥ 6.12 + BTF 才能解锁 Skyline Speeder'}</span>
              </div>
            ) : (
              <div className="space-y-2">
                <div className="grid grid-cols-2 gap-2 items-center">
                  <div>
                    <div className="text-[10px] m-muted mb-1">激进预设</div>
                    <SkinSelect
                      value={skylinePreset}
                      onChange={(v) => setSkylinePreset(v as any)}
                      options={[
                        { value: 'aggressive', label: '激进抢占 (4.0x)' },
                        { value: 'high_loss', label: '高丢包跨境 (3.5x)' },
                        { value: 'default', label: '默认均衡 (3.0x)' },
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
                    <span>首包 64KiB 10ms 双发</span>
                  </label>
                </div>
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
                  应用预设并启用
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

      {/* 3. Unified Adaptive Fused Scheduling Engine & Pool Settings */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3.5">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="text-xs font-bold flex items-center gap-1.5">
            <Sliders className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
            自适应融合调速引擎与总池参数（支持零断流热更新）
          </div>
          <button
            type="button"
            onClick={() => refreshAll(false)}
            className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] inline-flex items-center gap-1 cursor-pointer"
          >
            <RefreshCw className="w-3 h-3" /> 刷新实时指标
          </button>
        </div>

        {/* Unified Fused Engine Banner (Replaces legacy 3-mode picker) */}
        <div
          data-brutal-unified-engine="true"
          className="p-3.5 rounded-xl m-card border border-[var(--m-teal)]/40 space-y-2"
        >
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2">
              <Sparkles className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <span className="text-xs font-bold">内核队列感知自适应融合引擎（已全局统一，无需手动切换模式）</span>
            </div>
            <span
              className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${
                cfg.strategy === 'global_pool' ? 'm-amber-pill' : 'm-teal-pill'
              }`}
            >
              {cfg.strategy === 'global_pool' ? '高级：单人免隔离共享池' : 'S13 默认全能模式'}
            </span>
          </div>
          <p className="text-[11px] m-muted leading-relaxed m-0">
            实时读取 Linux 内核 <span className="font-mono">TCP_INFO</span> 发送队列积压（<span className="font-mono">Notsent_bytes</span> + 在途窗口饱和度），自动区分「真满载大流量」与「保活 / 语音 / 4K 中低速流」，将闲置带宽无损回收给高速连接，同时按客户端 IP 隔离防止多线程下载饿死他人。
          </p>
          <div className="flex flex-wrap gap-1.5 text-[10px]">
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">按 IP 内核时钟防饿死</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">250 / 350 / 500ms 自适应周期</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">内核队列弹性回收</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">3 档丢包自动提增益 (2.0×→3.0×)</span>
            <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">三触发防自崩护栏</span>
          </div>
        </div>

        {/* Pool Numeric Controls */}
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 text-xs">
          <div>
            <label className="block text-[11px] m-muted mb-1">整机暴力总池上限 (Mbps)</label>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                min={10}
                max={20000}
                className="m-input w-full font-mono"
                value={cfg.total_rate_mbps}
                onChange={(e) => setCfg((prev) => ({ ...prev, total_rate_mbps: Math.max(10, Number(e.target.value) || 200) }))}
              />
            </div>
            {status?.suggested_rate_mbps && status.suggested_rate_mbps >= 10 && (
              <button
                type="button"
                onClick={() => {
                  setCfg((prev) => ({ ...prev, total_rate_mbps: status.suggested_rate_mbps! }))
                  notify(`已填入 ${status.suggested_rate_source} 带宽：${status.suggested_rate_mbps} Mbps`)
                }}
                className="mt-1 text-[10px] font-semibold underline cursor-pointer"
                style={{ color: 'var(--m-teal)' }}
              >
                引用实测值 {status.suggested_rate_mbps} Mbps ({status.suggested_rate_source})
              </button>
            )}
          </div>

          <div>
            <label className="block text-[11px] m-muted mb-1">单客户端峰值上限 (0=独享满池)</label>
            <input
              type="number"
              min={0}
              max={20000}
              className="m-input w-full font-mono"
              value={cfg.per_client_max_mbps || 0}
              onChange={(e) => setCfg((prev) => ({ ...prev, per_client_max_mbps: Math.max(0, Number(e.target.value) || 0) }))}
            />
          </div>

          <div>
            <label className="block text-[11px] m-muted mb-1">基础窗口增益（丢包自动升档）</label>
            <SkinSelect
              value={String(cfg.cwnd_gain || 20)}
              onChange={(v) => setCfg((prev) => ({ ...prev, cwnd_gain: Number(v) || 20 }))}
              options={[
                { value: '15', label: '1.5× 标准官方' },
                { value: '20', label: '2.0× 推荐（自动升至 2.5×/3.0×）' },
                { value: '25', label: '2.5× 强力起步' },
                { value: '30', label: '3.0× 极度暴躁' },
                { value: '40', label: '4.0× 核弹满窗' },
              ]}
              className="w-full"
            />
          </div>

          <div>
            <label className="block text-[11px] m-muted mb-1">节点默认加速引擎</label>
            <SkinSelect
              value={cfg.default_engine || 'brutal'}
              onChange={(v) => setCfg((prev) => ({ ...prev, default_engine: v as any }))}
              options={[
                { value: 'brutal', label: 'TCP Brutal v2 (全兼容)' },
                { value: 'skyline', label: status?.skyline_active ? 'Skyline Speeder eBPF' : 'Skyline (未激活则回退Brutal)' },
                { value: 'auto', label: '自动优先可用引擎' },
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
              <span>启用三触发防自崩守卫（自动识别拥塞崩塌、ISP 浅缓存硬限速与大缓存超配膨胀，20% 高丢包零误杀）</span>
            </label>
            <button
              type="button"
              data-brutal-save-btn="true"
              disabled={!!busy}
              onClick={() => saveConfigAndPorts({ ...cfg, enabled: true })}
              className="px-4 py-2 rounded-xl m-cocoa text-xs font-bold inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'save' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
              保存策略并同步
            </button>
          </div>

          <details className="text-[11px] m-muted" open={cfg.strategy === 'global_pool' || undefined}>
            <summary className="cursor-pointer select-none inline-flex items-center gap-1.5 hover:opacity-100">
              <span>高级选项：单人免隔离模式（默认关闭，仅纯单人独享场景可选）</span>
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
                  <strong className="font-semibold">开启单人免隔离共享池（group_id=1）</strong>
                  <span className="block text-[11px] m-muted mt-0.5">
                    关闭按客户端 IP 的公平隔离，所有连接共用同一内核虚拟时钟（仍保留三触发防自崩与 3 档丢包增益）。适合纯单人独享服务器且多设备多公网 IP 同时跑满的场景；多人共用请务必保持关闭。
                  </span>
                </span>
              </label>
            </div>
          </details>
        </div>
      </div>

      {/* 4. Transparent Port Takeover — Managed W-UI Subscription Inbounds */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div>
            <div className="text-xs font-bold flex items-center gap-1.5">
              <Zap className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
              本机订阅节点 · 透明端口接管（客户端零改动，完整保留真实 IP）
            </div>
            <div className="text-[11px] m-muted mt-0.5">
              勾选任意 TCP 节点即可由 W-UI Agent 零拷贝透明接管加速；VLESS Reality / AnyTLS / Trojan / VMess / SS2022 全支持。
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
            该服务器尚未创建订阅入站节点，创建 TCP 节点后即可在此一键勾选接管。
          </div>
        ) : (
          <div className="rounded-xl m-card border m-border overflow-x-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="border-b m-border m-muted text-[11px]">
                  <th className="px-3 py-2">订阅节点</th>
                  <th className="px-3 py-2">协议 / 端口</th>
                  <th className="px-3 py-2">透明接管</th>
                  <th className="px-3 py-2">指定引擎</th>
                  <th className="px-3 py-2">独立限速 (Mbps)</th>
                  <th className="px-3 py-2">实时运行态</th>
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
                          <span className="text-[10px] m-muted">原生 QUIC Brutal</span>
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
                            {draft.enabled ? '⚡ 已接管' : '未接管'}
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
                              { value: '', label: '跟随服务器默认' },
                              { value: 'brutal', label: 'TCP Brutal v2' },
                              { value: 'skyline', label: 'Skyline eBPF' },
                            ]}
                            className="w-36"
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
                            placeholder="0=跟总池"
                            value={draft.rate_mbps || 0}
                            onChange={(e) =>
                              setInbDrafts((prev) => ({
                                ...prev,
                                [inb.ID]: { ...(prev[inb.ID] || draft), rate_mbps: Math.max(0, Number(e.target.value) || 0) },
                              }))
                            }
                            className="m-input w-24 font-mono py-1"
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
                              {metric.active_conns}流 · RTT {metric.avg_rtt_ms.toFixed(0)}ms · 丢包 {metric.retrans_pct.toFixed(1)}%
                            </div>
                          </div>
                        ) : draft.enabled ? (
                          <span className="m-muted">待保存生效</span>
                        ) : (
                          <span className="m-muted">直连 (系统 CC)</span>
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

      {/* 5. Custom External Transparent TCP Port Wrappers (Built-in "Custome" Transparent Port Feature) */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div>
          <div className="text-xs font-bold flex items-center gap-1.5">
            <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-violet)' }} />
            外部自定义透明端口接管（无需第三方外挂进程）
          </div>
          <div className="text-[11px] m-muted mt-0.5">
            将本机未纳管的外部服务（如独立 Nginx / Caddy / 其他代理端口）套一层透明 Brutal 入口端口并零拷贝转发。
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
                      <span className="px-1.5 py-0.5 rounded m-subtle text-[10px] m-muted">跟随总池</span>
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
            <label className="block text-[10px] m-muted mb-1">公网监听端口</label>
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
            <label className="block text-[10px] m-muted mb-1">限速(0=总池)</label>
            <input
              type="number"
              min={0}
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
          <span>向转发目标发送 PROXY Protocol v2 头部（仅在目标服务支持 proxy_protocol 时勾选）</span>
        </label>
      </div>
    </div>
  )
}
