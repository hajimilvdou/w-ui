import { tr } from '../../shared/language.ts'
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
  Terminal,
  X,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { SkinSelect } from '@shared/SkinSelect'
import { AccelerationReview } from './AccelerationReview'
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
import { accelerationLevels, bandwidthModes, normalizeBrutalStrategy, serverBandwidthMode } from '../pages/nodes/inboundEdit'

// --- 未采样和实测为零需区分，旧节点只在有非零读数时展示 ---
function transportStats(rtt?: number, retrans?: number, sampled?: boolean) {
  const delay = rtt ? `${rtt.toFixed(0)} ms` : tr('暂无数据', 'No data yet')
  const ratio = retrans != null && (sampled || retrans > 0) ? `${retrans.toFixed(1)}%` : tr('暂无数据', 'No data yet')
  return tr('延迟 {0} · TCP 重传率 {1}', 'Latency {0} · TCP retransmission rate {1}', delay, ratio)
}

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

// --- 已结束的历史任务默认收起。日志只在自己的窗口里滚动 ---
function BrutalTaskLog({ task }: { task: BrutalInstallTask }) {
  const running = task.status === 'running'
  const failed = task.status === 'error'
  const [open, setOpen] = useState(running)
  const output = useRef<HTMLPreElement>(null)
  const log = task.logs?.slice(-40).join('\n')
  const progress = task.progress_pct ?? 0
  const action = task.op === 'uninstall' ? tr('卸载', 'Uninstall') : task.op === 'configure' ? tr('配置', 'Configure') : tr('安装', 'Install')
  const summary = action + (running ? tr('中', 'in progress') : failed ? tr('失败', 'failed') : tr('完成', 'complete'))

  useEffect(() => {
    const el = output.current
    if (el) el.scrollTop = el.scrollHeight
  }, [open, log])

  return (
    <section className={open ? 'p-3.5 rounded-2xl m-subtle border m-border space-y-2.5' : ''}>
      <div className="flex items-center justify-between gap-2 text-[13px]">
        <span className="flex items-center gap-2 font-semibold" role="status">
          {running ? <Loader2 className="w-4 h-4 animate-spin" /> : failed ? (
            <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-danger)' }} />
          ) : <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />}
          {summary}{running && ` · ${progress}%`}
        </span>
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg tcpfit-tab-btn font-medium"
        >
          {open ? <X size={16} /> : <Terminal size={16} />}
          {open ? tr('关闭日志', 'Close log') : tr('查看日志', 'View log')}
        </button>
      </div>
      {open && (
        <>
          {running && (
            <div className="h-2 rounded-full overflow-hidden m-card border m-border">
              <div className="h-full transition-all" style={{ width: `${progress}%`, background: 'var(--m-teal)' }} />
            </div>
          )}
          {task.stage && <p className="text-xs m-muted break-words">{task.stage}</p>}
          {failed && task.error && <p className="text-sm break-words" style={{ color: 'var(--m-danger)' }}>{task.error}</p>}
          {log && (
            <pre ref={output} tabIndex={0} aria-label={tr('任务日志', 'Task log')} className="max-h-44 overflow-y-auto rounded-xl p-3 font-mono text-xs leading-relaxed bg-zinc-900 text-emerald-300 whitespace-pre-wrap break-all">
              {log}
            </pre>
          )}
        </>
      )}
    </section>
  )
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
      strategy: serverBandwidthMode(parsed?.strategy),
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

  const [refreshGuard] = useState(createLatestRequestGuard)
  const [liveStatusGuard] = useState(createLatestRequestGuard)
  const masterVersionRef = useRef(masterVersion)
  masterVersionRef.current = masterVersion

  const rateState = useMemo(() => resolveServerRateState(status, masterCfg), [status, masterCfg])
  const parsedRate = useMemo(() => parseRateMbpsInput(rateInput), [rateInput])
  const isLegacyAgent = Boolean(status && typeof status.first_packet_supported !== 'boolean')

  const sendCmd = async (action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${node.id}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || tr('Agent 执行失败', 'Agent command failed'))
    return parseOutput(res?.output)
  }

  // --- 运行中的任务由轮询负责收尾，避免较早发出的状态请求覆盖新任务 ---
  const applyHostStatus = (host: BrutalHostStatus) => {
    setStatus(host)
    setTask(current => current?.status === 'running' ? current : host.active_task ?? null)
  }

  const refreshLiveStatusOnly = async () => {
    const { id, signal } = liveStatusGuard.begin()
    try {
      const host: BrutalHostStatus = await sendCmd('brutal_detect', {}, signal)
      if (liveStatusGuard.isCurrent(id)) {
        applyHostStatus(host)
        return host
      }
    } catch {
      if (liveStatusGuard.isCurrent(id)) notify(tr('刷新加速状态失败，请稍后重试', 'Could not refresh acceleration status. Try again later.'), 'err')
    }
  }

  const refreshAll = async (showSpinner = false) => {
    const { id: reqId, signal } = refreshGuard.begin()
    liveStatusGuard.cancel()
    if (showSpinner) setLoading(true)
    setLoadErr('')
    setInboundsErr('')
    try {
      // B08: Single-transaction GET /brutal/state guarantees config, version, and inbounds come from the SAME snapshot!
      const [hostRes, stateRes] = await Promise.allSettled([
        sendCmd('brutal_detect', {}, signal) as Promise<BrutalHostStatus>,
        apiFetch<BrutalAtomicStateResponse>(`./api/nodes/${node.id}/brutal/state`, { signal }),
      ])
      if (!refreshGuard.isCurrent(reqId)) return
      if (hostRes.status === 'rejected') {
        throw hostRes.reason
      }
      const hostSt = hostRes.value
      applyHostStatus(hostSt)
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
            strategy: serverBandwidthMode(desiredCfg.strategy),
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
        setInboundsErr((stateRes.reason as any)?.message || tr('读取节点加速配置快照失败，请点击重试后再保存', 'Could not load the node\'s acceleration settings. Retry before saving.'))
      }
    } catch (err: any) {
      if (refreshGuard.isCurrent(reqId)) {
        setLoadErr(err.message || tr('无法读取服务器加速引擎状态', 'Could not read the server\'s acceleration status'))
      }
    } finally {
      if (refreshGuard.isCurrent(reqId)) {
        setLoading(false)
      }
    }
  }

  // --- 父组件按服务器 ID 重建面板，卸载时取消该服务器的请求 ---
  useEffect(() => {
    void refreshAll(true)
    return () => {
      refreshGuard.cancel()
      liveStatusGuard.cancel()
    }
  }, [node.id])

  useEffect(() => {
    if (task?.status !== 'running' || !task.task_id) return
    return pollBrutalTask(
      task.task_id,
      (signal) => sendCmd('brutal_task_status', {}, signal),
      ({ task: next, finished }) => {
        setTask(next)
        if (next.status === 'running') return
        if (finished) {
          if (next.status === 'done') notify(tr('加速引擎操作已完成', 'Acceleration task completed'))
          else notify(tr('引擎操作失败，打开日志可查看原因', 'Acceleration task failed. Check the log for details.'), 'err')
        }
        // --- 安装和卸载只改变运行状态，保留尚未保存的带宽、分速和节点设置 ---
        void refreshLiveStatusOnly()
        onUpdated?.()
      },
      1500,
    )
  }, [task?.status, task?.task_id, node.id])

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
        title: tr('安装激进版 TCP Brutal（高丢包专用）', 'Install TCP Brutal Aggressive for high packet loss'),
        message: tr('激进版适合经常丢包的线路。日常使用建议选稳妥版。确定安装激进版？', 'Use Aggressive for frequent packet loss. Standard is recommended for daily use. Install Aggressive?'),
        confirmLabel: tr('确认安装激进版', 'Install Aggressive'),
      })
      if (!ok) return
    }
    setBusy('brutal_install')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_install', { profile: brutalInstallProfile })
      setTask(st)
      notify(tr('已启动 TCP Brutal ({0}) 后台安装...', 'Installing TCP Brutal ({0}) in the background…', brutalInstallProfile === 'extreme' ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard')))
    } catch (err: any) {
      notify(tr('启动安装失败：', 'Could not start installation:') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleUninstallBrutal = async () => {
    const ok = await confirm({
      title: tr('卸载 TCP Brutal 加速引擎', 'Uninstall TCP Brutal'),
      message: tr('确认从「{0}」卸载 TCP Brutal？只移除安装清单内由 W-UI 创建的模块。已有连接占用时，需等连接结束后再卸载。', 'Uninstall TCP Brutal from “{0}”? Only modules listed as installed by W-UI will be removed. If connections are using them, wait for them to finish.', node.name),
      confirmLabel: tr('确认卸载', 'Uninstall'),
      danger: true,
    })
    if (!ok) return
    setBusy('brutal_uninstall')
    try {
      const st: BrutalInstallTask = await sendCmd('brutal_uninstall', {})
      setTask(st)
      notify(tr('正在卸载 TCP Brutal 加速引擎...', 'Uninstalling TCP Brutal…'))
    } catch (err: any) {
      notify(tr('卸载失败：', 'Uninstall failed:') + err.message, 'err')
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
      notify(nextVal ? tr('已保存开启内置首包双发，正在同步到节点', 'First-packet duplication enabled. Syncing to node…') : tr('已保存关闭内置首包双发，正在同步到节点', 'First-packet duplication disabled. Syncing to node…'))
      // F13: Refresh ONLY live status so unsaved form drafts (rateInput, cfg, inbDrafts) stay intact!
      void refreshLiveStatusOnly()
      onUpdated?.()
    } catch (err: any) {
      setCfg((prev) => ({ ...prev, first_packet_redundancy: prevVal }))
      notify(tr('更新首包双发开关失败：', 'Could not change first-packet duplication:') + err.message, 'err')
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
      notify(tr('已保存关闭本机全部订阅 TCP 节点加速，正在同步到服务器', 'Acceleration disabled for all TCP subscription nodes on this server. Syncing…'))
      await refreshAll(false)
      onUpdated?.()
    } catch (err: any) {
      notify(tr('关闭失败：', 'Could not disable:') + err.message, 'err')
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
      notify(inboundsErr || tr('节点配置快照尚未加载成功，请先点击「重试」后再保存，避免覆盖已有配置', 'Node settings haven\'t loaded. Click Retry before saving to avoid overwriting existing settings.'), 'err')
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
      notify(tr('请先填写「{0}」的共享带宽（{1}~20000 Mbps），设置好一次后本机节点以后自动共用', 'Set shared bandwidth for “{0}” ({1}–20000 Mbps). Nodes on this server will share it automatically.', node.name, MIN_BRUTAL_RATE_MBPS), 'err')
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
          strategy: serverBandwidthMode(resp.config.strategy),
          custom_ports: Array.isArray(resp.config.custom_ports) ? resp.config.custom_ports : [],
        })
      }
      if (typeof resp?.config_version === 'number') {
        setMasterVersion(resp.config_version)
      }
      notify(tr('加速配置已保存，正在同步到服务器', 'Acceleration settings saved. Syncing to server…'))
      await refreshAll(false)
      onUpdated?.()
    } catch (err: any) {
      notify(tr('保存失败：', 'Save failed:') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const addCustomPort = () => {
    const lp = Number(newListenPort)
    const target = newTargetAddr.trim()
    if (!Number.isInteger(lp) || lp < 1 || lp > 65535) {
      notify(tr('请填写有效的监听端口 (1~65535)', 'Enter a valid listening port (1–65535)'), 'err')
      return
    }
    if (!target.includes(':') || target.endsWith(':')) {
      notify(tr('请填写完整的目标地址，例如 127.0.0.1:443', 'Enter a complete destination, e.g. 127.0.0.1:443'), 'err')
      return
    }
    const customPortRate = Number(newPortRate)
    if (!validPortRate(customPortRate)) {
      notify(PORT_RATE_HINT, 'err')
      return
    }
    if (customPortRate === 0 && parsedRate === null) {
      notify(tr('请先填写「{0}」的共享带宽（{1}~20000 Mbps）或为该端口填写独立限速', 'Set shared bandwidth for “{0}” ({1}–20000 Mbps) or give this port its own speed limit.', node.name, MIN_BRUTAL_RATE_MBPS), 'err')
      return
    }
    const nextRule: CustomBrutalPort = {
      id: `cp-${lp}-${Date.now().toString(36).slice(-4)}`,
      name: newPortName.trim() || tr('自定义端口 :{0}', 'Custom port :{0}', lp),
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
        <span>{tr('正在检测服务器加速引擎状态...', 'Checking acceleration status on the server…')}</span>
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
          {tr('重试', 'Retry')}
        </button>
      </div>
    )
  }

  const guardBadge = (() => {
    switch (rt?.guard_state) {
      case 'protecting':
        return { text: tr('拥堵保护降速中', 'Slowed to prevent congestion'), cls: 'm-rose-pill' }
      case 'recovering':
        return { text: tr('正在恢复提速', 'Restoring speed'), cls: 'm-amber-pill' }
      case 'aggressive':
        return { text: tr('全速运行中', 'Full speed'), cls: 'm-teal-pill' }
      default:
        return { text: tr('空闲待机', 'Idle'), cls: 'm-subtle m-muted' }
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
            <Flame className="w-3 h-3" style={{ color: 'var(--m-rose)' }} /> {tr('加速引擎状态', 'Acceleration engine')}
          </div>
          <div
            className="font-mono font-bold truncate"
            style={{ color: status?.brutal_loaded ? 'var(--m-teal)' : 'var(--m-amber)' }}
          >
            {status?.brutal_loaded
              ? `TCP Brutal (${status.brutal_profile === 'extreme' ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard')})`
              : tr('尚未安装引擎', 'Engine not installed')}
          </div>
          <div className="text-[10px] m-muted truncate">
            {tr('内核', 'Kernel')} {status?.kernel_version?.split('-')[0] || '—'}
            {status?.arch ? ` · ${status.arch}` : ''}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Gauge className="w-3 h-3" /> {tr('当前带宽 / 目标带宽', 'Current / target bandwidth')}
          </div>
          <div className="font-mono font-bold flex items-center gap-1.5">
            {rateState.configured ? (
              <span>
                {Math.round(rt?.effective_pool_mbps || rateState.configuredMbps)} / {rateState.configuredMbps} Mbps
              </span>
            ) : (
              <span style={{ color: 'var(--m-amber)' }}>{tr('待设置带宽', 'Set bandwidth')}</span>
            )}
          </div>
          <div className="flex items-center gap-1.5 text-[10px] flex-wrap">
            <span className={`px-1.5 py-0.5 rounded-md font-semibold ${guardBadge.cls}`}>{guardBadge.text}</span>
            {rateState.configured && (
              <span className="m-muted font-mono">{tr('增益', 'Gain')} {((rt?.effective_cwnd_gain || cfg.cwnd_gain) / 10).toFixed(1)}×</span>
            )}
            {masterVersion > 0 && masterVersion > appliedVersion && (
              <span className="px-1.5 py-0.5 rounded-md m-amber-pill font-mono">
                {appliedVersion > 0 ? tr('主控已保存 v{0} · 节点已应用 v{1}', 'Panel saved v{0} · Node applied v{1}', masterVersion, appliedVersion) : tr('等待首次同步 v{0}', 'Waiting for first sync of v{0}', masterVersion)}
              </span>
            )}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Network className="w-3 h-3" /> {tr('节点与连接', 'Nodes and connections')}
          </div>
          <div className="font-mono font-bold">
            {rt?.active_conns || 0} {tr('连接 ·', 'connections ·')} {rt?.active_groups || 0} {tr('个分组', 'groups')}
          </div>
          <div className="text-[10px] m-muted">
            {tr('已开', 'Enabled')} {enabledTcpInboundCount} {tr('个订阅节点 +', 'subscription nodes +')} {(cfg.custom_ports || []).filter((p) => p.enabled).length} {tr('个外部端口', 'external ports')}
          </div>
        </div>

        <div className="tcpfit-metric-tile space-y-0.5">
          <div className="text-[10px] m-muted flex items-center gap-1">
            <Activity className="w-3 h-3" /> {tr('实时速率 / TCP 重传', 'Live speed / TCP retransmissions')}
          </div>
          <div className="font-mono font-bold" style={{ color: 'var(--m-teal)' }}>
            {(rt?.aggregate_delivery_mbps || 0).toFixed(1)} Mbps
          </div>
          <div className="text-[10px] m-muted font-mono">
            {transportStats(rt?.avg_rtt_ms, rt?.avg_retrans_pct, rt?.retrans_sampled)} {tr('· 降速 {0} 次', '· Slowdowns {0}', rt?.anti_collapse_count || 0)}
            {rt?.anti_collapse_hit_count && rt.anti_collapse_hit_count > (rt.anti_collapse_count || 0)
              ? tr(' (命中{0})', ' ({0} triggers)', rt.anti_collapse_hit_count)
              : ''}
          </div>
        </div>
      </div>

      {rt && <AccelerationReview runtime={rt} read={refreshLiveStatusOnly} disabled={!!busy || isTaskRunning || !status?.brutal_loaded} />}

      {lastConfigErr && (
        <div className="p-2.5 rounded-xl m-rose-pill text-[11px] flex items-center gap-2">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>{tr('最近一次配置同步报错：', 'Last sync error:')} {lastConfigErr}</span>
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
                  <div className="text-sm font-bold">{tr('S13 TCP Brutal 加速', 'S13 TCP Brutal acceleration')}</div>
                  <div className="text-xs m-muted">{tr('网络偶尔丢包时，尽量让下载和视频播放保持流畅。', 'Helps keep downloads and streaming smooth when packets occasionally drop.')}</div>
                </div>
              </div>
              <span className={`px-2 py-0.5 rounded-full text-xs font-semibold ${status?.brutal_loaded ? 'm-teal-pill' : 'm-amber-pill'}`}>
                {status?.brutal_loaded ? tr('已就绪 v{0}', 'Ready · v{0}', status.brutal_version || '2') : tr('未安装', 'Not installed')}
              </span>
            </div>

            {!status?.brutal_supported ? (
              <div className="p-2.5 rounded-xl m-rose-pill text-xs flex items-start gap-2">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>{status?.brutal_unsupported_reason || tr('当前服务器暂不支持安装 TCP Brutal', 'This server does not support TCP Brutal installation')}</span>
              </div>
            ) : (
              <div className="space-y-2">
                <div className="text-xs m-muted">{tr('选择安装版本', 'Choose a version')}</div>
                <div className="grid grid-cols-2 gap-2">
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('standard')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'standard' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-sm font-bold">{tr('稳妥版（推荐）', 'Standard (recommended)')}</div>
                    <div className="text-xs opacity-80">{tr('日常使用选这个', 'For daily use')}</div>
                  </button>
                  <button
                    type="button"
                    onClick={() => setBrutalInstallProfile('extreme')}
                    className={`p-2 rounded-xl text-left border transition cursor-pointer ${
                      brutalInstallProfile === 'extreme' ? 'm-cocoa border-transparent' : 'm-card m-border'
                    }`}
                  >
                    <div className="text-sm font-bold">{tr('激进版', 'Aggressive')}</div>
                    <div className="text-xs opacity-80">{tr('频繁丢包时再试', 'Try for frequent packet loss')}</div>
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
              className="flex-1 py-2 px-3 rounded-xl m-cocoa text-sm font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'brutal_install' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Download className="w-3.5 h-3.5" />}
              {status?.brutal_loaded
                ? status.brutal_profile === brutalInstallProfile
                  ? tr('重装 / 更新 TCP Brutal', 'Reinstall / update TCP Brutal')
                  : tr('切换并重装为{0}', 'Switch to {0} and reinstall', brutalInstallProfile === 'extreme' ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard'))
                : tr('一键安装 TCP Brutal ({0})', 'Install TCP Brutal ({0})', brutalInstallProfile === 'extreme' ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard'))}
            </button>
            {status?.brutal_loaded && (
              <button
                type="button"
                disabled={isTaskRunning || !!busy}
                onClick={handleUninstallBrutal}
                className="py-2 px-3 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer disabled:opacity-50"
              >
                {tr('卸载', 'Uninstall')}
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
                  <div className="text-sm font-bold">{tr('首包双发（可选）', 'First-packet duplication (optional)')}</div>
                  <div className="text-xs m-muted">{tr('连接刚开始时，把最先发出的一小段数据多发一份。网络丢包时，有机会更快打开网页。', 'Sends a second copy of the first few packets in a connection. Pages may open faster on networks with packet loss.')}</div>
                </div>
              </div>
              <span
                className={`px-2 py-0.5 rounded-full text-xs font-semibold ${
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
                  ? tr('需升级节点 Agent', 'Update the node Agent')
                  : status?.first_packet_active
                    ? status.first_packet_degraded
                      ? tr('规则同步异常', 'Rule sync error')
                      : tr('已开启 · {0} 个端口', 'Enabled · {0} ports', status.first_packet_active_ports || 0)
                    : cfg.first_packet_redundancy
                      ? tr('等待生效', 'Pending')
                      : tr('未开启', 'Off')}
              </span>
            </div>

            <div className="p-2.5 rounded-xl m-card border m-border text-xs m-muted leading-relaxed space-y-1">
              <div>
                {tr('线路稳定时，双发可能只增加用量。所有端口共用每秒副本预算，通常按加速带宽的 5% 计算，最多 10 MB/s。拥堵保护期间只重复握手包。', 'On stable routes, duplication may only increase usage. All ports share a per-second copy budget, usually 5% of accelerated bandwidth, up to 10 MB/s. During congestion protection only handshake packets are duplicated.')}
              </div>
              {status?.first_packet_active && rt?.sample && !rt.first_packet_stats_ready
                ? <p>{tr('暂时读不到副本统计。', 'Copy statistics are unavailable.')}</p>
                : status?.first_packet_active && (
                <div className="font-mono text-xs space-y-0.5" style={{ color: 'var(--m-teal)' }}>
                  <div>
                    {tr('这次开启后共多发', 'Extra packets sent since enabling:')} {status.first_packet_cloned_pkts || 0} {tr('包（', 'packets (')}
                    {((status.first_packet_cloned_bytes || 0) / 1024).toFixed(1)} KB）
                    {status.first_packet_ifaces && status.first_packet_ifaces.length > 0
                      ? tr(' · 网卡 {0}', ' · Interface {0}', status.first_packet_ifaces.join(', '))
                      : ''}
                  </div>
                  <div className="m-muted text-xs">
                    {tr('额度用完后跳过', 'Skipped over budget')} {status.first_packet_budget_skipped || 0} {tr('· 长度不符跳过', '· Skipped due to size')} {status.first_packet_len_skipped || 0} {tr('· 无法识别跳过', '· Unrecognized')}{' '}
                    {status.first_packet_parse_skipped || 0} {tr('· 复制失败', '· Copy failures')} {status.first_packet_clone_errors || 0}
                  </div>
                </div>
              )}
              {brutalRuntimeNotes(status).map(note => (
                <div key={note} style={{ color: 'var(--m-amber)' }}>{note}</div>
              ))}
              {status?.first_packet_error && (
                <div className="text-xs" style={{ color: 'var(--m-rose)' }}>
                  {tr('首包双发提示 ·', 'First-packet duplication ·')} {status.first_packet_error}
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
                  ? tr('旧版 Agent 不支持（请先升级节点）', 'Unsupported by this Agent. Update the node first.')
                  : cfg.first_packet_redundancy
                    ? tr('首包双发已勾选', 'First-packet duplication selected')
                    : tr('开启首包双发', 'Enable first-packet duplication')}
              </span>
            </label>
            <span className="text-xs m-muted">{tr('单独保存，不会提交下方的修改', 'Saved separately. Changes below won\'t be submitted.')}</span>
          </div>
        </div>
      </div>

      {/* --- 同一任务刷新不重新打开终端，新任务独立展示 --- */}
      {task && task.status !== 'idle' && <BrutalTaskLog key={task.task_id} task={task} />}

      {/* 3. Server Bandwidth & Smart Allocation Settings */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3.5">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="text-sm font-bold flex items-center gap-1.5">
            <Sliders className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
            {tr('服务器带宽与分配方式', 'Server bandwidth and sharing')}
          </div>
          <button
            type="button"
            onClick={() => void refreshLiveStatusOnly()}
            className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-xs inline-flex items-center gap-1 cursor-pointer"
          >
            <RefreshCw className="w-3 h-3" /> {tr('刷新状态', 'Refresh status')}
          </button>
        </div>

        <fieldset data-brutal-unified-engine="true" className="space-y-2.5">
          <legend className="text-sm font-semibold">{tr('服务器默认分配方式', 'Default sharing mode')}</legend>
          <div className="grid gap-2.5 sm:grid-cols-2">
            {bandwidthModes.map(({ value, label, description }) => (
              <label
                key={value}
                className={`flex items-start gap-2.5 p-3.5 rounded-xl border cursor-pointer ${
                  cfg.strategy === value ? 'm-card border-[var(--m-cocoa)]' : 'm-card m-border'
                }`}
              >
                <input
                  type="radio"
                  name="server-bandwidth-mode"
                  className="mt-1 accent-[var(--m-cocoa)]"
                  value={value}
                  checked={cfg.strategy === value}
                  onChange={() => setCfg(prev => ({ ...prev, strategy: value }))}
                />
                <span>
                  <strong className="text-sm font-semibold">{label}</strong>
                  <span className="block text-[13px] leading-relaxed mt-1 m-muted">{description}</span>
                </span>
              </label>
            ))}
          </div>
          <p className="m-muted text-[13px]">{tr('保存后，选择「跟随服务器」的节点会一起更新。单独设置过的节点保持原样。', 'Saving updates all nodes set to “Use server settings”. Nodes with their own settings keep them.')}</p>
        </fieldset>

        {/* Unconfigured Server Rate Callout */}
        {!rateState.configured && (
          <div className="p-3 rounded-xl m-card border border-[var(--m-rose)]/50 text-xs space-y-1.5">
            <div className="font-bold flex items-center gap-1.5" style={{ color: 'var(--m-rose)' }}>
              <Gauge className="w-3.5 h-3.5 shrink-0" />
              <span>
                {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                  ? tr('「{0}」还没设置共享带宽，已填入测速结果 {1} Mbps', 'No shared bandwidth set for “{0}”. Filled in the measured speed of {1} Mbps.', node.name, rateState.suggestedMbps)
                  : tr('「{0}」还没设置共享带宽', 'Shared bandwidth is not set for “{0}”', node.name)}
              </span>
            </div>
            <div className="m-muted leading-relaxed">
              {tr('请按服务器的实际带宽填写', 'Enter your server\'s actual bandwidth as a whole number from')} {MIN_BRUTAL_RATE_MBPS} {tr('到 20000 之间的整数，单位为 Mbps。', 'to 20000 Mbps.')}
              {rateState.suggestedMbps < MIN_BRUTAL_RATE_MBPS && tr('不确定时，可以在「网络调优」里查看测速结果。', 'If unsure, check the speed test in Network tuning.')}
            </div>
            <div className="flex items-center gap-1.5 flex-wrap pt-0.5">
              {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && (
                <button
                  type="button"
                  onClick={() => {
                    setRateInput(String(rateState.suggestedMbps))
                    setRateUserTouched(true)
                  }}
                  className="px-2.5 py-1 rounded-lg m-teal-pill text-sm font-bold cursor-pointer"
                >
                  {tr('一键采用测速值', 'Use speed test result')} {rateState.suggestedMbps} Mbps
                </button>
              )}
              <span className="m-muted">{tr('快速填入：', 'Quick fill:')}</span>
              {QUICK_RATE_PRESETS.map((preset) => (
                <button
                  key={preset}
                  type="button"
                  onClick={() => {
                    setRateInput(String(preset))
                    setRateUserTouched(true)
                  }}
                  className={`px-2 py-0.5 rounded-lg border text-xs font-mono cursor-pointer ${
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
              <label htmlFor="brutal-server-rate" className="text-xs m-muted">{tr('共享带宽 (Mbps)', 'Shared bandwidth (Mbps)')}</label>
              {rateState.configured ? (
                <span className="text-xs px-1.5 py-0.2 rounded m-teal-pill font-semibold">{tr('已设置', 'Set')}</span>
              ) : (
                <span className="text-xs px-1.5 py-0.2 rounded m-rose-pill font-semibold">{tr('待填写', 'Required')}</span>
              )}
            </div>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                min={MIN_BRUTAL_RATE_MBPS}
                max={20000}
                id="brutal-server-rate"
                placeholder={tr('请输入带宽，如 500', 'Enter bandwidth, e.g. 500')}
                className="m-input w-full font-mono"
                value={rateInput}
                onChange={(e) => {
                  setRateInput(e.target.value)
                  setRateUserTouched(true)
                }}
              />
            </div>
            <div className="mt-1 text-xs m-muted">{tr('未单独限速的加速节点共用这个目标，其他服务不受限制。', 'Accelerated nodes without their own limits share this target. Other services are unaffected.')}</div>
            {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && (
              <button
                type="button"
                onClick={() => {
                  setRateInput(String(rateState.suggestedMbps))
                  setRateUserTouched(true)
                  notify(tr('已填入测速结果：{0} Mbps', 'Filled in the measured speed: {0} Mbps', rateState.suggestedMbps))
                }}
                className="mt-1 text-xs font-semibold underline cursor-pointer"
                style={{ color: 'var(--m-teal)' }}
              >
                {tr('采用测速值', 'Use measured speed')} {rateState.suggestedMbps} Mbps{rateState.suggestedSource ? ` (${rateState.suggestedSource})` : ''}
              </button>
            )}
          </div>

          <div>
            <label className="block text-xs m-muted mb-1" htmlFor="brutal-client-limit">
              {cfg.strategy === 'global_pool' ? tr('共用组总限速', 'Group speed limit') : tr('每个来源 IP 限速', 'Speed limit per source IP')} (Mbps)
            </label>
            <input
              type="number"
              min={0}
              max={20000}
              placeholder={tr('0 = 不限速', '0 = unlimited')}
              className="m-input w-full font-mono"
              id="brutal-client-limit"
              value={cfg.per_client_max_mbps || 0}
              onChange={(e) => setCfg((prev) => ({ ...prev, per_client_max_mbps: Math.max(0, Number(e.target.value) || 0) }))}
            />
            <p className="mt-1 text-xs m-muted">{tr('填 0 不额外限速。公平分配时按 IP 限制，自由共用时整组共用这个上限。', 'Enter 0 for no extra limit. Fair sharing applies the limit per IP. Free sharing applies it to the whole group.')}</p>
          </div>

          <div>
            <label className="block text-xs m-muted mb-1">{tr('加速力度', 'Acceleration level')}</label>
            <SkinSelect
              value={String(cfg.cwnd_gain || 20)}
              onChange={(v) => setCfg((prev) => ({ ...prev, cwnd_gain: Number(v) || 20 }))}
              options={accelerationLevels}
              ariaLabel={tr('服务器加速力度', 'Server acceleration level')}
              className="w-full"
            />
            <p className="mt-1 text-xs m-muted">{tr('日常保持 2.0× 即可。网络丢包时会自动调整。', 'Keep 2.0× for everyday use. This adjusts automatically when packets drop.')}</p>
          </div>
        </div>

        <div className="flex items-center justify-between gap-3 flex-wrap pt-3 border-t m-border">
          <label className="inline-flex items-center gap-2 text-xs cursor-pointer">
            <input
              type="checkbox"
              checked={cfg.auto_protect !== false}
              onChange={(e) => setCfg((prev) => ({ ...prev, auto_protect: e.target.checked }))}
            />
            <Shield className="w-3.5 h-3.5 shrink-0" style={{ color: 'var(--m-teal)' }} />
            <span>{tr('拥堵保护（推荐） · 线路严重拥堵时暂时降速，通畅后自动恢复。', 'Congestion protection (recommended) · Temporarily slows traffic during severe congestion and restores speed when it clears.')}</span>
          </label>
          <button
            type="button"
            data-brutal-save-btn="true"
            disabled={!!busy || !stateLoaded}
            onClick={() => saveConfigAndPorts({ ...cfg, enabled: true })}
            className="px-4 py-2 rounded-xl m-cocoa text-sm font-bold inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
          >
            {busy === 'save' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
            {tr('保存配置并同步', 'Save and sync')}
          </button>
        </div>
      </div>

      {/* 4. Managed W-UI Subscription Inbounds */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div>
            <div className="text-xs font-bold flex items-center gap-1.5">
              <Zap className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
              {tr('选择要加速的节点', 'Choose nodes to accelerate')}
            </div>
            <div className="text-[11px] m-muted mt-0.5">
              {tr('开启后默认共用服务器带宽', 'Enabled nodes share server bandwidth by default')}
              {effectiveDisplayMbps > 0 ? `（${effectiveDisplayMbps} Mbps）` : ''}{tr('。需要单独限速时，再填写右侧的数值。', '. Enter a value on the right only if a node needs its own limit.')}
            </div>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              disabled={!!busy || !stateLoaded}
              onClick={() => saveConfigAndPorts({ ...cfg, enabled: true }, inbDrafts, true)}
              className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-semibold cursor-pointer disabled:opacity-50"
            >
              {tr('全部 TCP 开启', 'Enable all TCP')}
            </button>
            <button
              type="button"
              disabled={!!busy}
              onClick={handleDisableAllTcp}
              className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold cursor-pointer"
            >
              {tr('全部关闭', 'Disable all')}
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
              {tr('重试', 'Retry')}
            </button>
          </div>
        ) : inbounds.length === 0 ? (
          <div className="p-4 rounded-xl m-card border m-border text-xs m-muted text-center">
            {tr('这台服务器还没有创建 TCP 订阅节点，创建后即可在这里一键开启加速。', 'No TCP subscription nodes on this server yet. Create one to enable acceleration here.')}
          </div>
        ) : (
          <div className="rounded-xl m-card border m-border overflow-x-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="border-b m-border m-muted text-[11px]">
                  <th className="px-3 py-2">{tr('订阅节点', 'Subscription node')}</th>
                  <th className="px-3 py-2">{tr('协议 / 端口', 'Protocol / port')}</th>
                  <th className="px-3 py-2">{tr('加速开关', 'Acceleration')}</th>
                  <th className="px-3 py-2">{tr('单节点限速 (可选)', 'Node speed limit (optional)')}</th>
                  <th className="px-3 py-2">{tr('实时状态', 'Live status')}</th>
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
                          <span className="text-[10px] m-muted">{tr('自带高速协议', 'Built-in high-speed protocol')}</span>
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
                            {draft.enabled ? tr('⚡ 已开启', '⚡ Enabled') : tr('未开启', 'Off')}
                          </button>
                        )}
                      </td>
                      <td className="px-3 py-2">
                        {tcpOk ? (
                          <PortRateInput
                            label={tr('入站 #{0} 的独立限速（Mbps）', 'Speed limit for inbound #{0} (Mbps)', inb.ID)}
                            rate={draft.rate_mbps}
                            placeholder={effectiveDisplayMbps > 0 ? tr('共用 {0}M', 'Shared {0}M', effectiveDisplayMbps) : tr('留空=共用本机', 'Blank = shared')}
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
                                <span className="px-1 py-0.2 rounded m-amber-pill text-[9.5px]">{tr('独立池', 'Separate pool')}</span>
                              )}
                            </div>
                            <div className="text-[10px] m-muted">
                              {tr('{0} 流', '{0} flows', metric.active_conns)}{' · '}{transportStats(metric.avg_rtt_ms, metric.retrans_pct, metric.retrans_sampled)}
                            </div>
                            {(metric.loopback_conns || 0) > 0 && (
                              <div className="text-[10px] text-amber-500">
                                {tr('检测到回环来源（可能经 443 共享入口），公网段未直接接管', 'Loopback source detected, possibly via shared port 443. The public connection isn\'t handled directly.')}
                              </div>
                            )}
                            {metric.last_error && (
                              <div className="text-[10px] text-amber-500 truncate max-w-[220px]" title={metric.last_error}>
                                {metric.last_error}
                              </div>
                            )}
                          </div>
                        ) : draft.enabled ? (
                          <span className="m-muted">{tr('点保存后生效', 'Save to apply')}</span>
                        ) : (
                          <span className="m-muted">{tr('普通直连', 'Standard connection')}</span>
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
            {tr('其他服务加速（可选）', 'Accelerate other services (optional)')}
            {!!cfg.custom_ports?.length && (
              <button
                type="button"
                disabled={!!busy || !stateLoaded}
                onClick={() => saveConfigAndPorts()}
                className="ml-auto m-cocoa px-2 py-1 rounded-lg cursor-pointer disabled:opacity-50"
              >
                {tr('保存全部配置', 'Save all settings')}
              </button>
            )}
          </div>
          <div className="text-[11px] m-muted mt-0.5">
            {tr('只用面板里的节点时，跳过这里。其他服务需要加速时，填写一个空闲端口和要转发到的地址。', 'Skip this if you only use panel nodes. To accelerate another service, enter an unused port and the forwarding address.')}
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
                      {cp.enabled ? tr('运行中', 'Running') : tr('已停用', 'Disabled')}
                    </button>
                    <span className="font-semibold">{cp.name}</span>
                    <span className="font-mono text-[11px] m-muted">
                      :{cp.listen_port} → {cp.target_addr}
                    </span>
                    <label className="inline-flex items-center gap-1 m-muted">
                      <PortRateInput
                        label={tr('端口 {0} 的独立限速（Mbps）', 'Speed limit for port {0} (Mbps)', cp.listen_port)}
                        rate={cp.rate_mbps}
                        placeholder={tr('共用本机', 'Shared bandwidth')}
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
                        {tr('{0} 流', '{0} flows', metric.active_conns)} · {metric.delivery_rate_mbps.toFixed(1)} Mbps
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => removeCustomPort(cp.id)}
                    className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                    title={tr('删除自定义端口规则', 'Delete custom port rule')}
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
            <label className="block text-[10px] m-muted mb-1">{tr('备注名称', 'Label')}</label>
            <input
              className="m-input w-full"
              placeholder={tr('如: 外部Reality', 'e.g. External Reality')}
              value={newPortName}
              onChange={(e) => setNewPortName(e.target.value)}
            />
          </div>
          <div className="sm:col-span-2">
            <label className="block text-[10px] m-muted mb-1">{tr('对外监听端口', 'Public listening port')}</label>
            <input
              type="number"
              className="m-input w-full font-mono"
              placeholder="2443"
              value={newListenPort}
              onChange={(e) => setNewListenPort(e.target.value)}
            />
          </div>
          <div className="sm:col-span-3">
            <label className="block text-[10px] m-muted mb-1">{tr('转发目标 (IP:端口)', 'Forward to (IP:port)')}</label>
            <input
              className="m-input w-full font-mono"
              placeholder="127.0.0.1:443"
              value={newTargetAddr}
              onChange={(e) => setNewTargetAddr(e.target.value)}
            />
          </div>
          <div className="sm:col-span-2">
            <label className="block text-[10px] m-muted mb-1">{tr('单独限速（5–20000 Mbps）', 'Speed limit (5–20000 Mbps)')}</label>
            <input
              type="number"
              min={0}
              max={20000}
              placeholder={tr('留空=共用', 'Blank = shared')}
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
              <Plus className="w-3.5 h-3.5" /> {tr('添加', 'Add')}
            </button>
          </div>
        </div>
        <label className="inline-flex items-center gap-1.5 text-[11px] m-muted cursor-pointer">
          <input
            type="checkbox"
            checked={newPortProxyProto}
            onChange={(e) => setNewPortProxyProto(e.target.checked)}
          />
          <span>{tr('把访客的真实 IP 发给目标服务（仅支持 PROXY Protocol v2 时勾选）', 'Forward the visitor\'s real IP to the destination (requires PROXY Protocol v2)')}</span>
        </label>
      </div>
    </div>
  )
}
