import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity,
  AlertTriangle,
  Archive,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  Download,
  Gauge,
  HardDrive,
  LayoutDashboard,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldCheck,
  Sliders,
  Square,
  Trash2,
  Wrench,
  X,
  Zap,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { SkinSelect, SkinSelectOption } from '@shared/SkinSelect'
import { NodeSummary, ToastFn } from '../types'

interface TuningParam {
  key: string
  value: string
  category: string
  label: string
  note: string
}

interface DerivedPlan {
  role: string
  bw_mbps: number
  rtt_ms: number
  ram_mb: number
  bdp_bytes: number
  buf_max_bytes: number
  buf_max_reason: string
  buf_default_bytes: number
  tcp_mem_pages: [number, number, number]
  congestion_control: string
  enable_initcwnd: boolean
  params: TuningParam[]
}

interface MachineProfile {
  iface: string
  driver: string
  rx_queues: number
  link_mbps: number
  kernel: string
  virt: string
  cores: number
  ram_mb: number
  swap_total_mb: number
  swap_used_mb: number
  swap_owned_by_wui: boolean
  cc_available: string[]
  bbr_available: boolean
  active_qdisc: string
  shaper_rate_mbit: number
  initcwnd: number
  initrwnd: number
  boot_retrans_pct: number
  out_segs: number
  retrans_segs: number
  has_tc: boolean
  has_ip: boolean
  has_iperf3: boolean
  is_root: boolean
  low_ram_warning: boolean
  qdisc_persisted: boolean
  route_persisted: boolean
}

interface ArchiveSummary {
  id: string
  name: string
  created_at: string
  role?: string
  bw_mbps?: number
  rtt_ms?: number
  shaper_rate_mbit: number
  initcwnd: number
  congestion_control: string
  rmem_max: string
  is_factory: boolean
  is_current: boolean
}

interface BenchResult {
  engine: string
  streams: number
  duration_sec: number
  goodput_mbps: number
  retrans: number
  segs_out?: number
  loss_pct: number
  rtt_ms: number
  bytes_sent: number
  verdict: string
}

interface SweepPoint {
  rate_mbit: number
  phase: string
  goodput_mbps: number
  retrans: number
  loss_pct: number
  rtt_ms: number
  clean: boolean
  verdict: string
}

interface TaskState {
  task_id?: string
  mode?: string
  status: 'idle' | 'running' | 'done' | 'error' | 'canceled'
  stage?: string
  progress_pct?: number
  peer_label?: string
  engine?: string
  started_at?: string
  finished_at?: string
  traffic_mb?: number
  logs?: string[]
  error?: string
  unshaped_probe?: BenchResult
  verify_single?: BenchResult
  verify_multi?: BenchResult
  sweep_points?: SweepPoint[]
  loss_threshold_pct?: number
  policer_detected?: boolean
  inflection_mbit?: number
  recommended_shape_mbit?: number
  applied_shape_mbit?: number
  derived?: DerivedPlan
  summary?: string
  saved_archive_id?: string
}

interface PublicPeer {
  id: string
  region: string
  label: string
  host: string
  port: number
  rtt_ms: number
  online: boolean
  kind: string
}

interface TcpFitStatus {
  applied: boolean
  backup_exists: boolean
  current: Record<string, string>
  profile: MachineProfile
  derived: DerivedPlan
  skipped_keys?: string[]
  archives?: ArchiveSummary[]
  active_task?: TaskState
}

export type WorkbenchTab = 'overview' | 'auto' | 'tune' | 'sweep' | 'verify' | 'archives'

export interface TcpFitWorkbenchProps {
  node: NodeSummary
  allNodes: NodeSummary[]
  notify: ToastFn
  onClose?: () => void
  onUpdated?: () => void
  initialTab?: WorkbenchTab
}

const ROLE_OPTIONS: SkinSelectOption[] = [
  { value: 'proxy', label: '代理高并发 (proxy)', description: '默认缓冲 1 MB，适合代理转发 / 多连接节点', badge: '推荐' },
  { value: 'mixed', label: '综合均衡 (mixed)', description: '默认缓冲 2 MB，兼顾网页、流媒体与并发' },
  { value: 'bulk', label: '大流传输 (bulk)', description: '默认缓冲按 BDP 放大至 1~8 MB，适合大文件同步' },
]

const DURATION_OPTIONS: SkinSelectOption[] = [
  { value: '4', label: '4 秒 / 档 (省流快速)' },
  { value: '6', label: '6 秒 / 档 (TCPFit 标准)' },
  { value: '8', label: '8 秒 / 档 (高精度)' },
]

const SWAP_SIZE_OPTIONS: SkinSelectOption[] = [
  { value: '1', label: '1 GB Swap (512MB~1GB 内存机推荐)' },
  { value: '2', label: '2 GB Swap (多服务小内存推荐)' },
  { value: '4', label: '4 GB Swap (重负载防 OOM)' },
]

const CATEGORY_LABELS: Record<string, string> = {
  all: '全部 (31)',
  congestion: '拥塞控制',
  buffer: 'BDP 缓冲',
  queue: '窗口与队列',
  connection: '启动与恢复',
  memory: '连接与内存',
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

function calcPreview(role: string, bwMbps: number, rttMs: number, ramMB: number) {
  const bw = Math.max(10, Math.min(40000, bwMbps || 1000))
  const rtt = Math.max(1, Math.min(2000, rttMs || 150))
  const ram = Math.max(256, ramMB || 1024)
  const bdp = bw * 125 * rtt
  const pg = Math.floor((ram * 1024) / 4)
  const low = Math.max(4096, Math.floor(pg / 16))
  const press = Math.max(8192, Math.floor(pg / 8))
  const max = Math.max(16384, Math.floor(pg / 4))
  const target = bdp * 2 + 2_097_152
  const cap = Math.max(4_194_304, Math.min(268_435_456, ram * 32768))
  const bufMax = Math.max(4_194_304, Math.min(target, cap))
  let reason = '2 × BDP + 2 MB 余量'
  if (target < 4_194_304) reason = '触底保护 (4 MB 下限)'
  else if (target > cap) reason = `按 RAM/32 内存安全封顶 (${Math.round(cap / 1048576)} MB)`
  let bufDef = 1_048_576
  if (role === 'mixed') bufDef = 2_097_152
  else if (role === 'bulk') bufDef = Math.max(1_048_576, Math.min(8_388_608, bdp))
  if (bufDef > bufMax) bufDef = bufMax
  const estTrafficGB = Math.round(((bw * 10 * 10 * 0.65) / 8 / 1000) * 100) / 100
  return { bdp, bufMax, bufDef, reason, low, press, max, estTrafficGB }
}

function fmtMB(bytes: number | string | undefined): string {
  const n = Number(bytes || 0)
  if (!n || Number.isNaN(n)) return '—'
  return `${(n / 1048576).toFixed(n < 4 * 1048576 ? 2 : 1)} MB`
}

function verdictPillClass(lossPct?: number): string {
  const v = lossPct ?? 0
  if (v <= 0.05) return 'm-teal-pill'
  if (v <= 0.25) return 'm-amber-pill'
  return 'm-rose-pill'
}

export const TcpFitWorkbenchModal: React.FC<TcpFitWorkbenchProps> = ({
  node,
  allNodes,
  notify,
  onClose,
  onUpdated,
  initialTab = 'overview',
}) => {
  const confirm = useConfirm()
  const [tab, setTab] = useState<WorkbenchTab>(initialTab)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState('')
  const [status, setStatus] = useState<TcpFitStatus | null>(null)
  const [loadError, setLoadError] = useState('')

  // Base tune inputs (RTT tucked cleanly inside optional advanced drawer; defaults to tcpfit's 150ms)
  const [role, setRole] = useState('proxy')
  const [bwInput, setBwInput] = useState('1000')
  const [rttInput, setRttInput] = useState('150')
  const [enableInitCWND, setEnableInitCWND] = useState(true)
  const [showAdvancedTune, setShowAdvancedTune] = useState(false)
  const [paramCategory, setParamCategory] = useState('all')

  // Shaping & Swap inputs
  const [shapeRateInput, setShapeRateInput] = useState('500')
  const [swapGB, setSwapGB] = useState('1')

  // Archives inputs
  const [saveLabel, setSaveLabel] = useState('')
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameText, setRenameText] = useState('')
  const [purgeSwapOnRollback, setPurgeSwapOnRollback] = useState(false)

  // Peer selection: ALWAYS default to 18 public iperf3 peers (single-VPS friendly, matching tcpfit!)
  const siblingNodes = useMemo(
    () => allNodes.filter((n) => n.id !== node.id && n.online),
    [allNodes, node.id]
  )
  const [peerSource, setPeerSource] = useState<'public' | 'wui_node' | 'custom'>('public')
  const [peerNodeId, setPeerNodeId] = useState<string>(() => (siblingNodes[0] ? String(siblingNodes[0].id) : ''))
  const [publicPeers, setPublicPeers] = useState<PublicPeer[]>([])
  const [probingPeers, setProbingPeers] = useState(false)
  const [selectedPublicPeer, setSelectedPublicPeer] = useState('auto')
  const [customHost, setCustomHost] = useState('')
  const [customPort, setCustomPort] = useState('5201')
  const [stepDuration, setStepDuration] = useState('6')
  const [sweepCeiling, setSweepCeiling] = useState('')
  const [applySweepResult, setApplySweepResult] = useState(true)
  const [forceSweepInAuto, setForceSweepInAuto] = useState(false)
  const [task, setTask] = useState<TaskState | null>(null)
  const pollTimerRef = useRef<number | null>(null)

  const sendNodeCmd = async (action: string, payload: any = {}) => {
    const res = await apiFetch(`./api/nodes/${node.id}/cmd`, {
      method: 'POST',
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) {
      throw new Error(res.error || `执行 ${action} 失败`)
    }
    return parseOutput(res?.output)
  }

  const refreshStatus = async (syncInputs = false) => {
    try {
      setLoadError('')
      const data: TcpFitStatus = await sendNodeCmd('detect_network', {})
      setStatus(data)
      if (data?.active_task && data.active_task.status !== 'idle') {
        setTask(data.active_task)
      }
      if (syncInputs && data?.derived) {
        setRole(data.derived.role || 'proxy')
        setBwInput(String(data.derived.bw_mbps || 1000))
        setRttInput(String(data.derived.rtt_ms || 150))
        setEnableInitCWND(data.derived.enable_initcwnd !== false)
        if (data.profile?.shaper_rate_mbit > 0) {
          setShapeRateInput(String(data.profile.shaper_rate_mbit))
        }
      }
    } catch (err: any) {
      setLoadError(err.message || '无法连接节点 Agent 获取内核参数')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    setLoading(true)
    refreshStatus(true)
    return () => {
      if (pollTimerRef.current !== null) {
        window.clearTimeout(pollTimerRef.current)
        pollTimerRef.current = null
      }
    }
  }, [node.id])

  useEffect(() => {
    if (!onClose) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  useEffect(() => {
    if (siblingNodes.length > 0 && !siblingNodes.some((s) => String(s.id) === peerNodeId)) {
      setPeerNodeId(String(siblingNodes[0].id))
    }
  }, [siblingNodes, peerNodeId])

  useEffect(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current)
      pollTimerRef.current = null
    }
    if (!task || task.status !== 'running') return
    let active = true
    const poll = async () => {
      if (!active) return
      try {
        const next: TaskState = await sendNodeCmd('tcpfit_task_status', {})
        if (!active) return
        setTask(next)
        if (next && next.status !== 'running') {
          if (next.status === 'done') {
            notify(next.summary || 'TCPFit 任务已完成')
            if (next.recommended_shape_mbit && next.recommended_shape_mbit > 0) {
              setShapeRateInput(String(next.recommended_shape_mbit))
            }
          } else if (next.status === 'error') {
            notify('任务执行失败: ' + (next.error || '未知错误'), 'err')
          } else if (next.status === 'canceled') {
            notify('已安全取消任务并恢复原队列状态')
          }
          refreshStatus(false)
          onUpdated?.()
          return
        }
      } catch {
        // retry next tick
      }
      if (active) {
        pollTimerRef.current = window.setTimeout(poll, 1200)
      }
    }
    pollTimerRef.current = window.setTimeout(poll, 1200)
    return () => {
      active = false
      if (pollTimerRef.current !== null) {
        window.clearTimeout(pollTimerRef.current)
        pollTimerRef.current = null
      }
    }
  }, [task?.status, task?.task_id, node.id])

  const preview = useMemo(
    () => calcPreview(role, Number(bwInput) || 1000, Number(rttInput) || 150, status?.profile?.ram_mb || 1024),
    [role, bwInput, rttInput, status?.profile?.ram_mb]
  )

  const handleApplyBaseTune = async () => {
    setBusy('tune')
    try {
      const out = await sendNodeCmd('tune_network', {
        role,
        bw_mbps: Math.max(10, Number(bwInput) || 1000),
        rtt_ms: Math.max(1, Number(rttInput) || 150),
        enable_initcwnd: enableInitCWND,
      })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(`已为「${node.name}」应用 TCPFit 31 项基础调优！`)
      onUpdated?.()
    } catch (err: any) {
      notify('应用调优失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleRollback = async () => {
    const ok = await confirm({
      title: '回滚至 0000 出厂状态',
      message: `确定移除「${node.name}」的 TCPFit 内核调优、出向限速整形及路由 initcwnd 配置，并恢复原始 sysctl 备份？${
        purgeSwapOnRollback ? '（同时删除由 W-UI 创建的 Swap 文件）' : ''
      }`,
      confirmLabel: '确认回滚',
      danger: true,
    })
    if (!ok) return
    setBusy('rollback')
    try {
      const out = await sendNodeCmd('rollback_network', { purge_swap: purgeSwapOnRollback })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(`「${node.name}」已无损回滚至出厂配置`)
      onUpdated?.()
    } catch (err: any) {
      notify('回滚失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleShape = async (off: boolean) => {
    const rate = Math.max(1, Math.min(40000, Number(shapeRateInput) || 0))
    if (!off && rate <= 0) {
      notify('请输入有效的整形速率 (Mbit)', 'err')
      return
    }
    setBusy(off ? 'shape_off' : 'shape')
    try {
      const out = await sendNodeCmd('shape_network', off ? { off: true } : { rate_mbit: rate })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(out?.output || (off ? '已移除出向整形并恢复纯 FQ' : `已应用 ${rate} Mbit HTB+FQ 出向整形`))
      onUpdated?.()
    } catch (err: any) {
      notify('整形配置失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleHardenSwap = async () => {
    setBusy('swap')
    try {
      const out = await sendNodeCmd('harden_swap', { size_gb: Number(swapGB) || 1 })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(out?.output || '低内存 Swap 加固完成')
    } catch (err: any) {
      notify('Swap 创建失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleInstallIperf3 = async () => {
    setBusy('iperf3')
    try {
      const out = await sendNodeCmd('install_iperf3', {})
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(out?.output || 'iperf3 安装成功')
    } catch (err: any) {
      notify('安装 iperf3 失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleProbePublicPeers = async () => {
    setProbingPeers(true)
    try {
      const out = await sendNodeCmd('tcpfit_peers', {})
      const list: PublicPeer[] = out?.peers || []
      setPublicPeers(list)
      const fastest = list.find((p) => p.online)
      if (fastest) {
        setSelectedPublicPeer(fastest.id)
        notify(`已并行探测 18 个公共节点，最快：${fastest.label} (${fastest.rtt_ms} ms)`)
      } else {
        notify('18 个公共 iperf3 节点暂不可达，可改用自定义主机或集群节点', 'err')
      }
    } catch (err: any) {
      notify('探测公共节点失败: ' + err.message, 'err')
    } finally {
      setProbingPeers(false)
    }
  }

  const handleStartTask = async (mode: 'probe' | 'sweep' | 'verify' | 'auto') => {
    const body: any = {
      mode,
      role,
      rtt_ms: Number(rttInput) || 0,
      max_bw_mbps: Number(sweepCeiling) || 0,
      duration_sec: Number(stepDuration) || 6,
      apply_result: mode === 'auto' ? true : applySweepResult,
      force_sweep: forceSweepInAuto,
    }
    if (peerSource === 'public') {
      body.peer_kind = 'iperf3'
      if (selectedPublicPeer && selectedPublicPeer !== 'auto') {
        const picked = publicPeers.find((p) => p.id === selectedPublicPeer)
        if (picked) {
          body.peer_host = picked.host
          body.peer_port = picked.port
          body.peer_label = `${picked.label} (${picked.rtt_ms}ms)`
        }
      }
      // If selectedPublicPeer === 'auto', backend automatically installs iperf3 if missing & picks fastest of 18 public peers!
    } else if (peerSource === 'wui_node') {
      if (!peerNodeId) {
        notify('当前没有其他在线 W-UI 节点，请使用默认的「18 个公共 iperf3」', 'err')
        return
      }
      body.peer_node_id = Number(peerNodeId)
    } else {
      if (!customHost.trim()) {
        notify('请输入自定义 iperf3 服务端主机或 IP', 'err')
        return
      }
      body.peer_kind = 'iperf3'
      body.peer_host = customHost.trim()
      body.peer_port = Number(customPort) || 5201
      body.peer_label = `${customHost.trim()}:${Number(customPort) || 5201}`
    }

    setBusy(`task_${mode}`)
    try {
      const res = await apiFetch(`./api/nodes/${node.id}/tcpfit/run`, {
        method: 'POST',
        body: JSON.stringify(body),
      })
      const st: TaskState = parseOutput(res?.output)
      setTask(st)
      notify(`已启动 TCPFit ${mode.toUpperCase()} 任务，正在实时采集数据...`)
    } catch (err: any) {
      notify('启动任务失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleCancelTask = async () => {
    setBusy('cancel')
    try {
      const st: TaskState = await sendNodeCmd('tcpfit_task_cancel', {})
      setTask(st)
      notify('已发送取消指令，正在恢复原队列配置...')
    } catch (err: any) {
      notify('取消失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleArchiveOp = async (op: 'save' | 'restore' | 'rename' | 'delete', id = '', name = '') => {
    if (op === 'delete') {
      const ok = await confirm({
        title: `删除存档 #${id}`,
        message: '删除后无法恢复该历史配置快照，确定继续？',
        confirmLabel: '确认删除',
        danger: true,
      })
      if (!ok) return
    }
    if (op === 'restore') {
      const ok = await confirm({
        title: `恢复存档 #${id}`,
        message: `将「${node.name}」的内核参数、出向整形与路由配置切换至存档 #${id}，确定继续？`,
        confirmLabel: '确认恢复',
      })
      if (!ok) return
    }
    setBusy(`arch_${op}_${id}`)
    try {
      const out = await sendNodeCmd('tcpfit_archives', {
        op,
        id,
        name: name || saveLabel.trim(),
        role,
        bw_mbps: Number(bwInput) || 1000,
        rtt_ms: Number(rttInput) || 150,
      })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      if (op === 'save') setSaveLabel('')
      if (op === 'rename') {
        setRenamingId(null)
        setRenameText('')
      }
      notify(out?.message || '存档操作已完成')
      onUpdated?.()
    } catch (err: any) {
      notify('存档操作失败: ' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const filteredParams = useMemo(() => {
    const list = status?.derived?.params || []
    if (paramCategory === 'all') return list
    return list.filter((p) => p.category === paramCategory)
  }, [status?.derived?.params, paramCategory])

  const skippedSet = useMemo(() => new Set(status?.skipped_keys || []), [status?.skipped_keys])
  const prof = status?.profile
  const isRunning = task?.status === 'running'

  const publicPeerOptions: SkinSelectOption[] = useMemo(() => {
    const autoOpt: SkinSelectOption = {
      value: 'auto',
      label: '自动优选 18 个公共 iperf3 节点中最快节点',
      badge: '推荐',
      description: '单台服务器开箱即用，未装 iperf3 时自动补装',
    }
    const probed = publicPeers.map((p) => ({
      value: p.id,
      label: `[${p.region}] ${p.label}`,
      badge: p.online ? `${p.rtt_ms} ms` : '离线',
      description: `${p.host}:${p.port}`,
      disabled: !p.online,
    }))
    return [autoOpt, ...probed]
  }, [publicPeers])

  const siblingOptions: SkinSelectOption[] = useMemo(
    () =>
      siblingNodes.map((n) => ({
        value: String(n.id),
        label: `${n.name} (${n.public_ipv4 || n.public_host || '已在线'})`,
        badge: 'Go TCP_INFO',
        description: '两台 W-UI 节点免装 iperf3 零依赖互测',
      })),
    [siblingNodes]
  )

  // Shared Peer Selector (Default = 18 Public iperf3 Peers!)
  const renderPeerSelector = () => (
    <div className="p-4 rounded-2xl m-subtle space-y-3 border m-border">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="text-xs font-bold flex items-center gap-1.5">
          <Activity className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
          测速对端选择
        </div>
        <div className="tcpfit-segment text-[11px]">
          <button
            type="button"
            data-peer-source="public"
            onClick={() => setPeerSource('public')}
            className={`px-2.5 py-1 font-medium cursor-pointer transition ${
              peerSource === 'public' ? 'm-cocoa' : 'm-muted hover:opacity-85'
            }`}
          >
            18 个公共 iperf3
          </button>
          <button
            type="button"
            data-peer-source="wui_node"
            onClick={() => setPeerSource('wui_node')}
            className={`px-2.5 py-1 font-medium cursor-pointer transition ${
              peerSource === 'wui_node' ? 'm-cocoa' : 'm-muted hover:opacity-85'
            }`}
          >
            W-UI 集群节点 ({siblingNodes.length})
          </button>
          <button
            type="button"
            data-peer-source="custom"
            onClick={() => setPeerSource('custom')}
            className={`px-2.5 py-1 font-medium cursor-pointer transition ${
              peerSource === 'custom' ? 'm-cocoa' : 'm-muted hover:opacity-85'
            }`}
          >
            自定义主机
          </button>
        </div>
      </div>

      {peerSource === 'public' && (
        <div className="space-y-2.5">
          <div className="flex items-center gap-2 flex-wrap">
            <div className="flex-1 min-w-[240px]">
              <SkinSelect
                value={selectedPublicPeer}
                onChange={setSelectedPublicPeer}
                options={publicPeerOptions}
                className="w-full"
                ariaLabel="公共 iperf3 节点"
              />
            </div>
            <button
              type="button"
              disabled={probingPeers}
              onClick={handleProbePublicPeers}
              className="px-3.5 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
            >
              {probingPeers ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RefreshCw className="w-3.5 h-3.5" />}
              {probingPeers ? '探测延迟中...' : '查看 18 节点延迟'}
            </button>
          </div>
          <div className="text-[11px] m-muted flex items-center justify-between gap-2 flex-wrap">
            <span>
              默认使用全球 18 个公共 iperf3 节点（Leaseweb / Clouvider），单机开箱即用；{prof?.has_iperf3 ? '本机已就绪 iperf3。' : '启动测速时若未安装 iperf3 将自动安装。'}
            </span>
            {!prof?.has_iperf3 && (
              <button
                type="button"
                disabled={busy === 'iperf3'}
                onClick={handleInstallIperf3}
                className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
              >
                {busy === 'iperf3' ? <Loader2 className="w-3 h-3 animate-spin" /> : <Download className="w-3 h-3" />}
                提前安装 iperf3
              </button>
            )}
          </div>
        </div>
      )}

      {peerSource === 'wui_node' && (
        <div className="space-y-2">
          {siblingNodes.length > 0 ? (
            <SkinSelect
              value={peerNodeId}
              onChange={setPeerNodeId}
              options={siblingOptions}
              className="w-full"
              placeholder="选择另一台在线 W-UI 服务器作为测速接收端..."
              ariaLabel="测速对端 W-UI 节点"
            />
          ) : (
            <div className="text-xs m-muted p-3 rounded-xl tcpfit-metric-tile">
              当前仅有一台在线服务器。请直接使用默认的「18 个公共 iperf3」测速对端即可。
            </div>
          )}
          <div className="text-[11px] m-muted">
            多机用户可选集群内另一台 W-UI 服务器：内置 Go <code className="font-mono">TCP_INFO</code> 加密临时接收端（39980~39989），免装 iperf3 且不受公共节点限流影响。
          </div>
        </div>
      )}

      {peerSource === 'custom' && (
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
          <input
            value={customHost}
            onChange={(e) => setCustomHost(e.target.value)}
            placeholder="自建 iperf3 主机域名或 IP"
            className="sm:col-span-2 px-3 py-2 rounded-xl m-input text-xs font-mono"
          />
          <input
            type="number"
            value={customPort}
            onChange={(e) => setCustomPort(e.target.value)}
            placeholder="端口 (5201)"
            className="px-3 py-2 rounded-xl m-input text-xs font-mono"
          />
        </div>
      )}
    </div>
  )

  const renderSweepChart = (points: SweepPoint[], threshold: number, inflection?: number, recommended?: number) => {
    const shaped = points.filter((p) => p.rate_mbit > 0 && p.phase !== 'recheck')
    if (shaped.length === 0) return null
    const sorted = [...shaped].sort((a, b) => a.rate_mbit - b.rate_mbit)
    const W = 620
    const H = 185
    const padL = 46
    const padR = 46
    const padT = 18
    const padB = 30
    const plotW = W - padL - padR
    const plotH = H - padT - padB
    const maxMbps = Math.max(100, ...sorted.map((p) => Math.max(p.rate_mbit, p.goodput_mbps)))
    const maxLoss = Math.max(threshold * 2.5, 0.5, ...sorted.map((p) => p.loss_pct))

    const xOf = (idx: number) =>
      sorted.length === 1 ? padL + plotW / 2 : padL + (idx / (sorted.length - 1)) * plotW
    const yMbps = (v: number) => padT + plotH - (Math.min(v, maxMbps) / maxMbps) * plotH
    const yLoss = (v: number) => padT + plotH - (Math.min(v, maxLoss) / maxLoss) * plotH

    const linePath = sorted
      .map((p, i) => `${i === 0 ? 'M' : 'L'} ${xOf(i).toFixed(1)} ${yMbps(p.goodput_mbps).toFixed(1)}`)
      .join(' ')
    const threshY = yLoss(threshold)

    return (
      <div className="p-3.5 rounded-2xl m-subtle border m-border space-y-2">
        <div className="flex items-center justify-between text-[11px] flex-wrap gap-2">
          <span className="font-semibold">限速器拐点曲线（吞吐 Mbps vs 重传丢包 %）</span>
          <div className="flex items-center gap-3 m-muted">
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-0.5 inline-block" style={{ background: 'var(--m-teal)' }} /> 实测吞吐
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-rose)' }} /> 丢包重传%
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-0.5 inline-block border-t border-dashed" style={{ borderColor: 'var(--m-amber)' }} /> 拐点阈值 ({threshold}%)
            </span>
          </div>
        </div>
        <svg viewBox={`0 0 ${W} ${H}`} className="w-full h-auto block">
          {[0, 0.25, 0.5, 0.75, 1].map((r) => {
            const y = padT + plotH * (1 - r)
            return (
              <g key={r}>
                <line x1={padL} y1={y} x2={W - padR} y2={y} stroke="var(--m-border)" strokeDasharray="3 3" opacity={0.65} />
                <text x={padL - 6} y={y + 3} textAnchor="end" fontSize="9.5" fill="var(--m-muted)">
                  {Math.round(maxMbps * r)}M
                </text>
                <text x={W - padR + 6} y={y + 3} textAnchor="start" fontSize="9.5" fill="var(--m-muted)">
                  {(maxLoss * r).toFixed(2)}%
                </text>
              </g>
            )
          })}
          <line x1={padL} y1={threshY} x2={W - padR} y2={threshY} stroke="var(--m-amber)" strokeWidth={1.2} strokeDasharray="5 4" />
          {sorted.map((p, i) => {
            const cx = xOf(i)
            const barH = Math.max(2, padT + plotH - yLoss(p.loss_pct))
            const barColor = p.clean ? 'var(--m-teal)' : 'var(--m-rose)'
            return (
              <g key={`${p.rate_mbit}-${i}`}>
                <rect x={cx - 8} y={padT + plotH - barH} width={16} height={barH} rx={3} fill={barColor} opacity={0.35} />
                <text x={cx} y={H - 8} textAnchor="middle" fontSize="9.5" fill="var(--m-muted)">
                  {p.rate_mbit}M
                </text>
              </g>
            )
          })}
          <path d={linePath} fill="none" stroke="var(--m-teal)" strokeWidth={2.2} strokeLinecap="round" strokeLinejoin="round" />
          {sorted.map((p, i) => {
            const cx = xOf(i)
            const cy = yMbps(p.goodput_mbps)
            const isInf = inflection && p.rate_mbit === inflection
            const isRec = recommended && Math.abs(p.rate_mbit - recommended) <= 15
            return (
              <g key={`pt-${i}`}>
                <circle
                  cx={cx}
                  cy={cy}
                  r={isInf || isRec ? 5 : 3.5}
                  fill={p.clean ? 'var(--m-teal)' : 'var(--m-rose)'}
                  stroke="var(--m-card)"
                  strokeWidth={1.5}
                />
                {isInf && (
                  <text x={cx} y={cy - 8} textAnchor="middle" fontSize="9.5" fontWeight="700" fill="var(--m-rose)">
                    拐点 {p.rate_mbit}M
                  </text>
                )}
              </g>
            )
          })}
        </svg>
      </div>
    )
  }

  const renderLiveTaskPanel = () => {
    if (!task || task.status === 'idle') return null
    return (
      <div className="space-y-3 pt-1">
        <div className="p-3.5 rounded-2xl m-subtle border m-border space-y-2">
          <div className="flex items-center justify-between gap-2 flex-wrap text-xs">
            <div className="font-semibold flex items-center gap-1.5">
              {task.status === 'running' ? (
                <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-cocoa)' }} />
              ) : task.status === 'done' ? (
                <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
              ) : (
                <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              )}
              <span>{task.stage || task.status}</span>
            </div>
            <div className="flex items-center gap-2 text-[11px] m-muted font-mono">
              <span>对端: {task.peer_label || '—'}</span>
              <span>·</span>
              <span>已耗: {(task.traffic_mb || 0).toFixed(1)} MB</span>
              <span>·</span>
              <span>{task.progress_pct || 0}%</span>
            </div>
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
          {task.summary && <div className="p-2.5 rounded-xl m-teal-pill text-xs font-medium">{task.summary}</div>}
          {task.error && <div className="p-2.5 rounded-xl m-rose-pill text-xs font-medium">{task.error}</div>}
        </div>

        {task.sweep_points &&
          task.sweep_points.length > 0 &&
          renderSweepChart(
            task.sweep_points,
            task.loss_threshold_pct || 0.15,
            task.inflection_mbit,
            task.recommended_shape_mbit
          )}

        {task.sweep_points && task.sweep_points.length > 0 && (
          <div className="rounded-2xl m-subtle border m-border overflow-x-auto">
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="border-b m-border m-muted text-[11px]">
                  <th className="px-3 py-2">档位</th>
                  <th className="px-3 py-2">阶段</th>
                  <th className="px-3 py-2">实测吞吐</th>
                  <th className="px-3 py-2">重传数</th>
                  <th className="px-3 py-2">丢包率</th>
                  <th className="px-3 py-2">RTT</th>
                  <th className="px-3 py-2">结论</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--m-border)] font-mono">
                {task.sweep_points.map((pt, idx) => (
                  <tr key={idx}>
                    <td className="px-3 py-1.5 font-semibold">
                      {pt.rate_mbit === 0 ? '无整形' : `${pt.rate_mbit} Mbit`}
                    </td>
                    <td className="px-3 py-1.5 font-sans m-muted">{pt.phase}</td>
                    <td className="px-3 py-1.5">{pt.goodput_mbps.toFixed(1)} Mbps</td>
                    <td className="px-3 py-1.5">{pt.retrans}</td>
                    <td className="px-3 py-1.5" style={{ color: pt.clean ? 'var(--m-teal)' : 'var(--m-rose)' }}>
                      {pt.loss_pct.toFixed(3)}%
                    </td>
                    <td className="px-3 py-1.5">{pt.rtt_ms > 0 ? `${pt.rtt_ms.toFixed(1)}ms` : '—'}</td>
                    <td className="px-3 py-1.5 font-sans">
                      <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${verdictPillClass(pt.loss_pct)}`}>
                        {pt.verdict}
                      </span>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        {task.logs && task.logs.length > 0 && (
          <pre className="p-3 rounded-xl bg-[#181615] text-[#ebe5de] text-[11px] font-mono max-h-36 overflow-y-auto whitespace-pre-wrap skin-dark-scroll">
            {task.logs.join('\n')}
          </pre>
        )}
      </div>
    )
  }

  return (
    <div className="fixed inset-0 z-50 bg-black/50 backdrop-blur-sm flex items-center justify-center p-3 sm:p-4">
      {/* FIXED HEIGHT & WIDTH MODAL: switching any tab never causes layout jumping or resizing! */}
      <div
        className="m-card tcpfit-modal w-full max-w-5xl h-[82vh] max-h-[800px] min-h-[580px] flex flex-col p-5 sm:p-6 text-[13px]"
        data-tcpfit-workbench="true"
      >
        {/* Header */}
        <div className="flex items-start justify-between gap-3 pb-3.5 border-b m-border shrink-0">
          <div className="space-y-1">
            <div className="flex items-center gap-2 flex-wrap">
              <div className="w-8 h-8 rounded-xl m-teal-pill flex items-center justify-center shrink-0">
                <Gauge className="w-4 h-4" />
              </div>
              <div className="text-base font-bold tracking-tight">TCPFit 服务器调优 · {node.name}</div>
              {status?.applied ? (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">
                  已应用 TCPFit 调优
                </span>
              ) : (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-amber-pill font-semibold">
                  尚未调优
                </span>
              )}
              {prof && prof.shaper_rate_mbit > 0 && (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-violet-pill font-semibold">
                  出向整形 {prof.shaper_rate_mbit} Mbit
                </span>
              )}
              {isRunning && (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-amber-pill font-semibold inline-flex items-center gap-1">
                  <Loader2 className="w-3 h-3 animate-spin" />
                  运行中 ({task?.progress_pct || 0}%)
                </span>
              )}
            </div>
            <div className="text-xs m-muted">
              参考 Kylin010/tcpfit：按每台机器实测 BDP 与限速器拐点推导参数，自动保存 0000 出厂基线，随时无损回滚。
            </div>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              onClick={() => refreshStatus(false)}
              title="刷新检测状态"
              className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer"
            >
              <RefreshCw className={`w-4 h-4 ${loading ? 'animate-spin' : ''}`} />
            </button>
            {onClose && (
              <button
                type="button"
                onClick={onClose}
                aria-label="关闭调优工作台"
                className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            )}
          </div>
        </div>

        {/* Clean 6-Tab Navigation matching Kylin010/tcpfit's separated server-tuning functions */}
        <div className="flex items-center gap-1.5 py-3 overflow-x-auto shrink-0 tcpfit-tab-bar">
          {(
            [
              ['overview', '状态总览', LayoutDashboard],
              ['auto', '一键调优 (推荐)', Zap],
              ['tune', '基础调优', Sliders],
              ['sweep', '拐点与整形', Wrench],
              ['verify', '端口验证', ShieldCheck],
              ['archives', `存档与加固 (${status?.archives?.length || 0})`, Archive],
            ] as Array<[WorkbenchTab, string, React.ComponentType<{ className?: string }>]>
          ).map(([id, label, Icon]) => (
            <button
              key={id}
              type="button"
              data-tcpfit-tab={id}
              onClick={() => setTab(id)}
              className={`px-3.5 py-1.5 rounded-xl text-xs font-semibold inline-flex items-center gap-1.5 whitespace-nowrap cursor-pointer transition ${
                tab === id ? 'm-cocoa' : 'tcpfit-tab-btn'
              }`}
            >
              <Icon className="w-3.5 h-3.5" />
              {label}
            </button>
          ))}
        </div>

        {/* Fixed-flex Scrollable Body */}
        <div className="flex-1 min-h-0 overflow-y-auto pr-0.5 space-y-4">
          {loading ? (
            <div className="h-full flex flex-col items-center justify-center gap-2.5 m-muted">
              <Loader2 className="w-6 h-6 animate-spin" style={{ color: 'var(--m-cocoa)' }} />
              <span>正在探测服务器网卡、内存、拥塞算法、qdisc 与路由参数...</span>
            </div>
          ) : loadError ? (
            <div className="p-4 rounded-2xl m-rose-pill flex items-center justify-between gap-3">
              <span className="text-xs font-medium">{loadError}</span>
              <button
                type="button"
                onClick={() => refreshStatus(true)}
                className="px-3 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer"
              >
                重试
              </button>
            </div>
          ) : (
            <>
              {/* ============== TAB 1: STATUS OVERVIEW (PURE READ-ONLY) ============== */}
              {tab === 'overview' && prof && (
                <div className="space-y-4">
                  {/* 6 Hardware & Network Profile Tiles */}
                  <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5 text-xs">
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted flex items-center gap-1">
                        <Activity className="w-3 h-3" /> 出口网卡
                      </div>
                      <div className="font-mono font-bold truncate">{prof.iface}</div>
                      <div className="text-[10px] m-muted truncate">
                        {prof.driver} · {prof.rx_queues}Q{prof.link_mbps > 0 ? ` · ${prof.link_mbps}M` : ''}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted flex items-center gap-1">
                        <Cpu className="w-3 h-3" /> 内核与虚拟化
                      </div>
                      <div className="font-mono font-bold truncate">{prof.kernel.split('-')[0]}</div>
                      <div className="text-[10px] m-muted truncate">
                        {prof.cores} vCPU · {prof.virt}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted flex items-center gap-1">
                        <HardDrive className="w-3 h-3" /> 内存与 Swap
                      </div>
                      <div className="font-mono font-bold">{prof.ram_mb} MB</div>
                      <div className="text-[10px]" style={{ color: prof.low_ram_warning ? 'var(--m-amber)' : 'var(--m-muted)' }}>
                        Swap {prof.swap_total_mb > 0 ? `${prof.swap_total_mb} MB` : '未开启'}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">拥塞 / 队列</div>
                      <div
                        className="font-mono font-bold truncate"
                        style={{ color: status?.current?.['net.ipv4.tcp_congestion_control'] === 'bbr' ? 'var(--m-teal)' : 'var(--m-amber)' }}
                      >
                        {status?.current?.['net.ipv4.tcp_congestion_control'] || '—'} · {prof.active_qdisc}
                      </div>
                      <div className="text-[10px] m-muted">{prof.bbr_available ? '内核支持 BBR' : '仅支持 cubic'}</div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">出向整形 / 首窗</div>
                      <div className="font-mono font-bold truncate">
                        {prof.shaper_rate_mbit > 0 ? `${prof.shaper_rate_mbit} Mbit` : '无整形 (纯 FQ)'}
                      </div>
                      <div className="text-[10px] m-muted">initcwnd {prof.initcwnd > 0 ? prof.initcwnd : '默认(10)'}</div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">开机累计重传率</div>
                      <div
                        className="font-mono font-bold"
                        style={{ color: prof.boot_retrans_pct > 1.5 ? 'var(--m-rose)' : prof.boot_retrans_pct > 0.5 ? 'var(--m-amber)' : 'var(--m-teal)' }}
                      >
                        {prof.boot_retrans_pct.toFixed(3)}%
                      </div>
                      <div className="text-[10px] m-muted truncate">
                        {prof.retrans_segs.toLocaleString()} / {prof.out_segs.toLocaleString()}
                      </div>
                    </div>
                  </div>

                  {/* Quick Recommendation Strip */}
                  <div className="p-4 rounded-2xl m-subtle border m-border flex items-center justify-between gap-3 flex-wrap">
                    <div className="space-y-0.5">
                      <div className="text-xs font-bold flex items-center gap-1.5">
                        {status?.applied ? (
                          <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                        ) : (
                          <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
                        )}
                        {status?.applied
                          ? `当前已启用 TCPFit 调优（${status.current?.['net.ipv4.tcp_congestion_control'] || 'bbr'} + ${prof.active_qdisc}，单连接缓冲上限 ${fmtMB(status.current?.['net.core.rmem_max'])}）`
                          : '这台服务器尚未进行 TCPFit 调优，建议根据需要选择调优方式：'}
                      </div>
                      <div className="text-[11px] m-muted">
                        不想等待选「基础调优」（约 3 秒立即可用）；追求极限带宽与零限速器丢包选「一键调优」（实测口子与拐点）。
                      </div>
                    </div>
                    <div className="flex items-center gap-2 shrink-0 flex-wrap">
                      <button
                        type="button"
                        onClick={() => setTab('tune')}
                        className="px-3.5 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Sliders className="w-3.5 h-3.5" />
                        去基础调优 (3 秒)
                      </button>
                      <button
                        type="button"
                        onClick={() => setTab('auto')}
                        className="px-4 py-1.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Zap className="w-3.5 h-3.5" />
                        去一键自动调优 (推荐)
                      </button>
                    </div>
                  </div>

                  {prof.low_ram_warning && (
                    <div className="p-3 rounded-xl m-amber-pill flex items-center justify-between gap-2 flex-wrap text-xs">
                      <span className="flex items-center gap-1.5 font-medium">
                        <AlertTriangle className="w-4 h-4 shrink-0" />
                        低内存提醒：本机仅 {prof.ram_mb} MB RAM 且无 Swap，建议前往「存档与加固」添加 1~2 GB Swap 防止 OOM。
                      </span>
                      <button
                        type="button"
                        onClick={() => setTab('archives')}
                        className="px-3 py-1 rounded-lg m-cocoa text-[11px] font-semibold cursor-pointer"
                      >
                        去加固 Swap
                      </button>
                    </div>
                  )}

                  {/* Pure Read-Only 31-Key Current Sysctl Inspection */}
                  <div className="space-y-2.5">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-1 flex-wrap">
                        {Object.entries(CATEGORY_LABELS).map(([k, lbl]) => (
                          <button
                            key={k}
                            type="button"
                            onClick={() => setParamCategory(k)}
                            className={`px-2.5 py-1 rounded-lg text-[11px] font-medium cursor-pointer ${
                              paramCategory === k ? 'm-cocoa' : 'tcpfit-tab-btn'
                            }`}
                          >
                            {lbl}
                          </button>
                        ))}
                      </div>
                      <span className="text-[11px] m-muted">
                        {status?.backup_exists ? '0000 出厂基线已备份' : '首次调优将自动备份 0000 出厂基线'}
                      </span>
                    </div>

                    <div className="rounded-2xl m-subtle border m-border overflow-hidden">
                      <div className="divide-y divide-[var(--m-border)]">
                        {filteredParams.map((p) => {
                          const cur = (status?.current?.[p.key] || '—').replace(/\s+/g, ' ')
                          const isSkipped = skippedSet.has(p.key)
                          const matched = !isSkipped && cur === p.value
                          return (
                            <div key={p.key} className="px-3.5 py-2 flex items-center justify-between gap-3 text-xs">
                              <div className="min-w-0">
                                <div className="font-medium flex items-center gap-1.5 flex-wrap">
                                  <span>{p.label}</span>
                                  <code className="text-[10px] font-mono m-muted">{p.key}</code>
                                </div>
                                <div className="text-[11px] m-muted truncate">{p.note}</div>
                              </div>
                              <div className="text-right font-mono shrink-0">
                                {isSkipped ? (
                                  <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill">内核不支持已跳过</span>
                                ) : (
                                  <div className="flex flex-col items-end">
                                    <span style={{ color: matched ? 'var(--m-teal)' : 'var(--m-amber)' }} className="font-semibold">
                                      {cur}
                                    </span>
                                    {!matched && <span className="text-[10px] m-muted">推荐: {p.value}</span>}
                                  </div>
                                )}
                              </div>
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  </div>
                </div>
              )}

              {/* ============== TAB 2: AUTO-TUNE (RECOMMENDED ONE-CLICK PIPELINE) ============== */}
              {tab === 'auto' && (
                <div className="space-y-4">
                  <div className="p-3.5 rounded-2xl m-teal-pill text-xs flex items-center justify-between gap-3 flex-wrap">
                    <span className="font-medium">
                      对应 <code className="font-mono">tcpfit</code> 菜单「1. 一键调优」：自动探顶实测带宽 → 按实测 BDP 写入 31 项参数 → 检测机房硬限速拐点并按需整形 → 复验测速 → 自动存档。
                    </span>
                  </div>

                  {renderPeerSelector()}

                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">机器用途 (Role)</div>
                      <SkinSelect value={role} onChange={setRole} options={ROLE_OPTIONS} size="sm" className="w-full" ariaLabel="机器用途" />
                    </div>
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">单档测速时长</div>
                      <SkinSelect value={stepDuration} onChange={setStepDuration} options={DURATION_OPTIONS} size="sm" className="w-full" ariaLabel="单档时长" />
                    </div>
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">名义带宽上限 Mbps (留空自动实测)</div>
                      <input
                        type="number"
                        min={20}
                        max={40000}
                        value={sweepCeiling}
                        onChange={(e) => setSweepCeiling(e.target.value)}
                        placeholder="留空则先无整形现场实测"
                        className="w-full px-3 py-1.5 rounded-xl m-input text-xs font-mono"
                      />
                    </div>
                  </div>

                  <div className="flex items-center justify-between gap-3 flex-wrap text-xs">
                    <label className="inline-flex items-center gap-1.5 cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={forceSweepInAuto}
                        onChange={(e) => setForceSweepInAuto(e.target.checked)}
                        className="accent-[var(--m-cocoa)]"
                      />
                      <span>即使初始重传极低也强制执行全档位拐点扫描</span>
                    </label>
                    <span className="text-[11px] m-muted">
                      若触发拐点扫描预计消耗 ~{preview.estTrafficGB} GB 流量；随时可取消并自动恢复队列
                    </span>
                  </div>

                  <div className="flex items-center gap-2.5 flex-wrap">
                    {!isRunning ? (
                      <>
                        <button
                          type="button"
                          data-tcpfit-run-auto="true"
                          disabled={!!busy}
                          onClick={() => handleStartTask('auto')}
                          className="px-5 py-2.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          {busy === 'task_auto' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                          开始一键全自动调优
                        </button>
                        <button
                          type="button"
                          data-tcpfit-run-probe="true"
                          disabled={!!busy}
                          onClick={() => handleStartTask('probe')}
                          className="px-4 py-2.5 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          <Activity className="w-3.5 h-3.5" style={{ color: 'var(--m-violet)' }} />
                          仅探测真实带宽 (Probe)
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        disabled={busy === 'cancel'}
                        onClick={handleCancelTask}
                        className="px-4 py-2.5 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Square className="w-3.5 h-3.5" />
                        安全取消并立即恢复原队列
                      </button>
                    )}
                  </div>

                  {renderLiveTaskPanel()}
                </div>
              )}

              {/* ============== TAB 3: BASE TUNING ONLY (INSTANT ~3s) ============== */}
              {tab === 'tune' && (
                <div className="space-y-4">
                  <div className="p-3.5 rounded-2xl m-subtle border m-border text-xs m-muted">
                    对应 <code className="font-mono">tcpfit</code> 菜单「2. 基础调优」：不做耗时测速，仅根据本机内存与所选口子带宽立即计算并写入 31 项内核参数（BBR + FQ + BDP 缓冲 + initcwnd=32），约 3 秒生效。
                  </div>

                  <div className="p-4 rounded-2xl m-subtle border m-border space-y-4">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                      <div className="space-y-1.5">
                        <div className="text-xs font-semibold">1. 机器用途 (Role)</div>
                        <SkinSelect value={role} onChange={setRole} options={ROLE_OPTIONS} className="w-full" ariaLabel="机器用途" />
                      </div>
                      <div className="space-y-1.5">
                        <div className="text-xs font-semibold flex items-center justify-between gap-2">
                          <span>2. 机器口子带宽 (Mbps)</span>
                          <span className="flex gap-1">
                            {[200, 500, 1000, 2500].map((v) => (
                              <button
                                key={v}
                                type="button"
                                onClick={() => setBwInput(String(v))}
                                className="px-2 py-0.5 rounded-md tcpfit-tab-btn text-[10px] font-mono cursor-pointer"
                              >
                                {v}M
                              </button>
                            ))}
                          </span>
                        </div>
                        <input
                          type="number"
                          min={10}
                          max={40000}
                          value={bwInput}
                          onChange={(e) => setBwInput(e.target.value)}
                          className="w-full px-3 py-2 rounded-xl m-input text-xs font-mono"
                        />
                      </div>
                    </div>

                    {/* Clean 8-Skin-Adapted Metric Preview Tiles (.tcpfit-metric-tile) */}
                    <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 text-xs">
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">理论 BDP 缓冲基线</div>
                        <div className="font-mono font-bold text-base" style={{ color: 'var(--m-teal)' }}>
                          {fmtMB(preview.bdp)}
                        </div>
                        <div className="text-[10px] m-muted font-mono">{preview.bdp.toLocaleString()} B</div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">单连接缓冲上限 (rmem_max)</div>
                        <div className="font-mono font-bold text-base" style={{ color: 'var(--m-cocoa)' }}>
                          {fmtMB(preview.bufMax)}
                        </div>
                        <div className="text-[10px] m-muted truncate" title={preview.reason}>
                          {preview.reason}
                        </div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">默认缓冲 (rmem_default)</div>
                        <div className="font-mono font-bold text-base">{fmtMB(preview.bufDef)}</div>
                        <div className="text-[10px] m-muted">按 {role} 并发模型推导</div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">tcp_mem 全局内存页</div>
                        <div className="font-mono font-bold text-xs pt-1">
                          {preview.low} / {preview.press} / {preview.max}
                        </div>
                        <div className="text-[10px] m-muted">RAM/16 · RAM/8 · RAM/4</div>
                      </div>
                    </div>

                    {/* Optional Collapsible Advanced Section (hides RTT jargon from normal users!) */}
                    <div className="border-t m-border pt-3">
                      <button
                        type="button"
                        onClick={() => setShowAdvancedTune((v) => !v)}
                        className="inline-flex items-center gap-1.5 text-xs font-medium m-muted hover:opacity-100 cursor-pointer"
                      >
                        {showAdvancedTune ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
                        高级微调选项（普通用户保持默认即可：自动按 150ms 跨国链路 + 首包窗口 32 计算）
                      </button>
                      {showAdvancedTune && (
                        <div className="mt-3 grid grid-cols-1 md:grid-cols-2 gap-3 p-3 rounded-xl tcpfit-metric-tile text-xs">
                          <div className="space-y-1">
                            <div className="text-[11px] font-semibold">跨国链路参考延迟 RTT (ms)</div>
                            <input
                              type="number"
                              min={1}
                              max={2000}
                              value={rttInput}
                              onChange={(e) => setRttInput(e.target.value)}
                              className="w-full px-3 py-1.5 rounded-xl m-input text-xs font-mono"
                            />
                            <div className="text-[10px] m-muted">
                              仅用于公式 BDP = 带宽 × RTT 计算最大窗口。tcpfit 源码默认 150ms，美西/日新跨国线路无需修改。
                            </div>
                          </div>
                          <div className="flex flex-col justify-center gap-1.5">
                            <label className="inline-flex items-center gap-2 cursor-pointer select-none font-medium">
                              <input
                                type="checkbox"
                                checked={enableInitCWND}
                                onChange={(e) => setEnableInitCWND(e.target.checked)}
                                className="accent-[var(--m-cocoa)]"
                              />
                              <span>开启默认路由 <code className="font-mono">initcwnd=32 / initrwnd=32</code></span>
                            </label>
                            <div className="text-[10px] m-muted">
                              将 TCP 初始拥塞窗口从默认 10 提升至 32，显著加快网页首屏与短视频起播速度。
                            </div>
                          </div>
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              )}

              {/* ============== TAB 4: POLICER SWEEP & MANUAL HTB+FQ SHAPING ============== */}
              {tab === 'sweep' && (
                <div className="space-y-4">
                  {/* Policer Sweep Section */}
                  <div className="space-y-3">
                    {renderPeerSelector()}
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
                      <div className="space-y-1">
                        <div className="text-[11px] m-muted font-medium">单档测速时长</div>
                        <SkinSelect value={stepDuration} onChange={setStepDuration} options={DURATION_OPTIONS} size="sm" className="w-full" ariaLabel="单档时长" />
                      </div>
                      <div className="space-y-1">
                        <div className="text-[11px] m-muted font-medium">扫描上限 Mbps (留空自动探顶)</div>
                        <input
                          type="number"
                          min={20}
                          max={40000}
                          value={sweepCeiling}
                          onChange={(e) => setSweepCeiling(e.target.value)}
                          placeholder="留空则先无整形探顶"
                          className="w-full px-3 py-1.5 rounded-xl m-input text-xs font-mono"
                        />
                      </div>
                    </div>
                    <div className="flex items-center justify-between gap-2 flex-wrap text-xs">
                      <label className="inline-flex items-center gap-1.5 cursor-pointer select-none">
                        <input
                          type="checkbox"
                          checked={applySweepResult}
                          onChange={(e) => setApplySweepResult(e.target.checked)}
                          className="accent-[var(--m-cocoa)]"
                        />
                        <span>扫出限速器拐点后自动应用并持久化 HTB+FQ 整形</span>
                      </label>
                      {!isRunning ? (
                        <button
                          type="button"
                          data-tcpfit-run-sweep="true"
                          disabled={!!busy}
                          onClick={() => handleStartTask('sweep')}
                          className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          {busy === 'task_sweep' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5" />}
                          开始拐点扫描 (Sweep)
                        </button>
                      ) : (
                        <button
                          type="button"
                          onClick={handleCancelTask}
                          className="px-4 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          <Square className="w-3.5 h-3.5" /> 取消并恢复队列
                        </button>
                      )}
                    </div>
                    {renderLiveTaskPanel()}
                  </div>

                  {/* Manual HTB + FQ Egress Shaping */}
                  <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div>
                        <div className="text-xs font-bold flex items-center gap-1.5">
                          <Wrench className="w-3.5 h-3.5" style={{ color: 'var(--m-violet)' }} />
                          手动 HTB + FQ 出向限速整形（绕开上游硬限速器丢包）
                        </div>
                        <div className="text-[11px] m-muted mt-0.5">
                          在发包离卡前平滑限速 pacing，支持多队列 mq 保护与 systemd 开机持久化。
                        </div>
                      </div>
                      <span className={`px-2.5 py-1 rounded-full text-[11px] font-semibold ${prof?.shaper_rate_mbit ? 'm-violet-pill' : 'm-teal-pill'}`}>
                        当前：{prof?.shaper_rate_mbit ? `HTB+FQ ${prof.shaper_rate_mbit} Mbit` : `纯 ${prof?.active_qdisc || 'fq'} (无限速)`}
                      </span>
                    </div>

                    <div className="flex items-end gap-3 flex-wrap">
                      <div className="w-44 space-y-1">
                        <div className="text-[11px] m-muted">目标出向速率 (Mbit)</div>
                        <input
                          type="number"
                          min={1}
                          max={40000}
                          value={shapeRateInput}
                          onChange={(e) => setShapeRateInput(e.target.value)}
                          className="w-full px-3 py-2 rounded-xl m-input text-xs font-mono"
                        />
                      </div>
                      <div className="flex items-center gap-1.5 flex-wrap pb-0.5">
                        {[100, 200, 300, 500, 800, 1000].map((v) => (
                          <button
                            key={v}
                            type="button"
                            onClick={() => setShapeRateInput(String(v))}
                            className="px-2.5 py-1.5 rounded-xl tcpfit-tab-btn text-[11px] font-mono cursor-pointer"
                          >
                            {v}M
                          </button>
                        ))}
                      </div>
                    </div>

                    <div className="text-[11px] m-muted font-mono">
                      自动推导：burst = cburst = {Math.max(32768, (Number(shapeRateInput) || 1) * 500).toLocaleString()} B · quantum = 1514 · leaf fq maxrate {Number(shapeRateInput) || 0}mbit
                    </div>

                    <div className="flex items-center gap-2.5 flex-wrap pt-1">
                      <button
                        type="button"
                        data-tcpfit-apply-shape="true"
                        disabled={!!busy || isRunning || !prof?.has_tc}
                        onClick={() => handleShape(false)}
                        className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'shape' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                        应用并持久化 HTB+FQ 整形
                      </button>
                      <button
                        type="button"
                        data-tcpfit-clear-shape="true"
                        disabled={!!busy || isRunning || !prof?.has_tc}
                        onClick={() => handleShape(true)}
                        className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'shape_off' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" />}
                        移除整形（恢复纯 FQ）
                      </button>
                    </div>
                  </div>
                </div>
              )}

              {/* ============== TAB 5: PORT CAPABILITY VERIFY ============== */}
              {tab === 'verify' && (
                <div className="space-y-4">
                  {renderPeerSelector()}

                  <div className="flex items-center justify-between gap-3 flex-wrap">
                    <div className="text-xs m-muted">
                      不改动当前配置，实测「单流 (1 Stream)」与「四流并发 (4 Streams)」的真实吞吐与丢包重传率。
                    </div>
                    {!isRunning ? (
                      <button
                        type="button"
                        data-tcpfit-run-verify="true"
                        disabled={!!busy}
                        onClick={() => handleStartTask('verify')}
                        className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'task_verify' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
                        开始端口能力验证 (1流 + 4流)
                      </button>
                    ) : (
                      <button
                        type="button"
                        onClick={handleCancelTask}
                        className="px-4 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Square className="w-3.5 h-3.5" /> 停止验证
                      </button>
                    )}
                  </div>

                  {isRunning && (
                    <div className="p-3 rounded-xl m-subtle border m-border text-xs flex items-center justify-between">
                      <span className="inline-flex items-center gap-2 font-medium">
                        <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-cocoa)' }} />
                        {task?.stage || '正在验证端口吞吐与重传...'}
                      </span>
                      <span className="font-mono m-muted">{task?.progress_pct || 0}%</span>
                    </div>
                  )}

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
                    {[
                      { title: '单流能力 (1 Stream)', sub: '决定单连接 4K 播放 / 单线程下载上限', data: task?.verify_single },
                      { title: '四流并发 (4 Streams)', sub: '决定多人共用与满口子极限吞吐', data: task?.verify_multi },
                    ].map(({ title, sub, data }) => {
                      const attainment =
                        data && prof?.shaper_rate_mbit && prof.shaper_rate_mbit > 0
                          ? Math.min(100, Math.round((data.goodput_mbps / prof.shaper_rate_mbit) * 100))
                          : null
                      return (
                        <div key={title} className="p-4 rounded-2xl m-subtle border m-border space-y-3">
                          <div className="flex items-start justify-between gap-2">
                            <div>
                              <div className="text-xs font-bold">{title}</div>
                              <div className="text-[11px] m-muted">{sub}</div>
                            </div>
                            {data && (
                              <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${verdictPillClass(data.loss_pct)}`}>
                                {data.verdict}
                              </span>
                            )}
                          </div>
                          {data ? (
                            <div className="grid grid-cols-2 gap-2.5 font-mono text-xs">
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">有效吞吐</div>
                                <div className="text-lg font-bold mt-0.5" style={{ color: 'var(--m-teal)' }}>
                                  {data.goodput_mbps.toFixed(1)} <span className="text-xs font-normal">Mbps</span>
                                </div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">重传 / 丢包率</div>
                                <div className="text-lg font-bold mt-0.5" style={{ color: data.loss_pct > 0.25 ? 'var(--m-rose)' : 'var(--m-text)' }}>
                                  {data.loss_pct.toFixed(3)}%
                                </div>
                                <div className="text-[10px] m-muted">{data.retrans} retrans</div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">实测平均 RTT</div>
                                <div className="font-bold mt-0.5">{data.rtt_ms > 0 ? `${data.rtt_ms.toFixed(1)} ms` : '—'}</div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">整形达标率 / 引擎</div>
                                <div className="font-bold mt-0.5">
                                  {attainment !== null ? `${attainment}%` : data.engine === 'native_tcp_info' ? 'TCP_INFO' : 'iperf3'}
                                </div>
                              </div>
                            </div>
                          ) : (
                            <div className="py-8 text-center text-xs m-muted">尚未运行验证，点击上方按钮开始实测</div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                </div>
              )}

              {/* ============== TAB 6: ARCHIVES, SWAP HARDEN & ROLLBACK ============== */}
              {tab === 'archives' && (
                <div className="space-y-4">
                  {/* Save / Rollback Bar */}
                  <div className="p-4 rounded-2xl m-subtle border m-border flex items-center justify-between gap-3 flex-wrap">
                    <div className="flex items-center gap-2 flex-1 min-w-[240px]">
                      <input
                        value={saveLabel}
                        onChange={(e) => setSaveLabel(e.target.value)}
                        placeholder="输入存档名称（如 晚高峰-300M、纯FQ满速）..."
                        className="flex-1 px-3 py-2 rounded-xl m-input text-xs"
                      />
                      <button
                        type="button"
                        data-tcpfit-save-archive="true"
                        disabled={!!busy}
                        onClick={() => handleArchiveOp('save')}
                        className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer shrink-0"
                      >
                        {busy.startsWith('arch_save') ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
                        保存当前状态
                      </button>
                    </div>
                    <div className="flex items-center gap-3 flex-wrap">
                      {prof?.swap_owned_by_wui && (
                        <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer select-none m-muted">
                          <input
                            type="checkbox"
                            checked={purgeSwapOnRollback}
                            onChange={(e) => setPurgeSwapOnRollback(e.target.checked)}
                            className="accent-[var(--m-cocoa)]"
                          />
                          <span>回滚时一并清理 W-UI Swap</span>
                        </label>
                      )}
                      <button
                        type="button"
                        disabled={!!busy}
                        onClick={handleRollback}
                        className="px-3.5 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <RotateCcw className="w-3.5 h-3.5" />
                        一键出厂回滚 (0000)
                      </button>
                    </div>
                  </div>

                  {/* Archive List */}
                  <div className="space-y-2">
                    {(status?.archives || []).length === 0 ? (
                      <div className="p-6 rounded-2xl m-subtle border m-border text-center text-xs m-muted">
                        尚无调优存档。首次调优后会自动生成受保护的 <code className="font-mono">0000</code> 出厂基线。
                      </div>
                    ) : (
                      (status?.archives || []).map((arch) => (
                        <div
                          key={arch.id}
                          className="p-3.5 rounded-2xl m-subtle border m-border flex items-center justify-between gap-3 flex-wrap text-xs"
                        >
                          <div className="space-y-1 min-w-0">
                            <div className="flex items-center gap-2 flex-wrap">
                              <span className="font-mono font-bold px-2 py-0.5 rounded-lg tcpfit-tab-btn">#{arch.id}</span>
                              {renamingId === arch.id ? (
                                <div className="inline-flex items-center gap-1.5">
                                  <input
                                    value={renameText}
                                    onChange={(e) => setRenameText(e.target.value)}
                                    className="px-2 py-1 rounded-lg m-input text-xs w-44"
                                    autoFocus
                                  />
                                  <button
                                    type="button"
                                    onClick={() => handleArchiveOp('rename', arch.id, renameText)}
                                    className="px-2.5 py-1 rounded-lg m-cocoa text-[11px] font-semibold cursor-pointer"
                                  >
                                    保存
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setRenamingId(null)}
                                    className="px-2 py-1 rounded-lg tcpfit-tab-btn text-[11px] cursor-pointer"
                                  >
                                    取消
                                  </button>
                                </div>
                              ) : (
                                <span className="font-bold">{arch.name}</span>
                              )}
                              {arch.is_factory && (
                                <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-semibold">出厂基线 · 受保护</span>
                              )}
                              {arch.is_current && (
                                <span className="px-2 py-0.5 rounded-full text-[10px] m-teal-pill font-semibold">当前生效</span>
                              )}
                            </div>
                            <div className="text-[11px] m-muted font-mono flex items-center gap-2.5 flex-wrap">
                              <span>算法: {arch.congestion_control || '—'}</span>
                              <span>缓冲: {fmtMB(arch.rmem_max)}</span>
                              <span>整形: {arch.shaper_rate_mbit > 0 ? `${arch.shaper_rate_mbit} Mbit` : '无整形'}</span>
                              <span>initcwnd: {arch.initcwnd > 0 ? arch.initcwnd : '默认'}</span>
                              <span>时间: {arch.created_at ? new Date(arch.created_at).toLocaleString() : '—'}</span>
                            </div>
                          </div>

                          <div className="flex items-center gap-1.5 shrink-0">
                            <button
                              type="button"
                              disabled={!!busy}
                              onClick={() => handleArchiveOp('restore', arch.id)}
                              className="px-3 py-1.5 rounded-xl m-cocoa text-[11px] font-semibold cursor-pointer"
                            >
                              恢复此档
                            </button>
                            {!arch.is_factory && (
                              <>
                                <button
                                  type="button"
                                  disabled={!!busy}
                                  onClick={() => {
                                    setRenamingId(arch.id)
                                    setRenameText(arch.name)
                                  }}
                                  className="px-2.5 py-1.5 rounded-xl tcpfit-tab-btn text-[11px] cursor-pointer"
                                >
                                  重命名
                                </button>
                                <button
                                  type="button"
                                  disabled={!!busy}
                                  onClick={() => handleArchiveOp('delete', arch.id)}
                                  className="p-1.5 rounded-xl tcpfit-tab-btn text-red-500 cursor-pointer"
                                  title="删除存档"
                                >
                                  <Trash2 className="w-3.5 h-3.5" />
                                </button>
                              </>
                            )}
                          </div>
                        </div>
                      ))
                    )}
                  </div>

                  {/* Low-RAM Swap Hardening + Host Toolchain */}
                  <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div>
                        <div className="text-xs font-bold flex items-center gap-1.5">
                          <HardDrive className="w-3.5 h-3.5" style={{ color: 'var(--m-amber)' }} />
                          低内存防 OOM Swap 加固与组件检查
                        </div>
                        <div className="text-[11px] m-muted mt-0.5">
                          当前 Swap：{prof?.swap_total_mb || 0} MB（已用 {prof?.swap_used_mb || 0} MB） · tc: {prof?.has_tc ? '就绪' : '缺失'} · iperf3: {prof?.has_iperf3 ? '已安装' : '测速时自动安装'}
                        </div>
                      </div>
                      {!prof?.has_iperf3 && (
                        <button
                          type="button"
                          disabled={busy === 'iperf3'}
                          onClick={handleInstallIperf3}
                          className="px-3 py-1.5 rounded-xl tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                        >
                          {busy === 'iperf3' ? <Loader2 className="w-3 h-3 animate-spin" /> : <Download className="w-3 h-3" />}
                          手动安装 iperf3
                        </button>
                      )}
                    </div>
                    <div className="flex items-center gap-2.5 flex-wrap">
                      <div className="w-72">
                        <SkinSelect value={swapGB} onChange={setSwapGB} options={SWAP_SIZE_OPTIONS} size="sm" className="w-full" ariaLabel="Swap 大小" />
                      </div>
                      <button
                        type="button"
                        disabled={!!busy}
                        onClick={handleHardenSwap}
                        className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'swap' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
                        创建 Swap / 应用 swappiness=10
                      </button>
                    </div>
                  </div>
                </div>
              )}
            </>
          )}
        </div>

        {/* Sticky Footer for Base Tune tab (always locked in place, zero jumping) */}
        {!loading && !loadError && tab === 'tune' && (
          <div className="flex items-center justify-between gap-2.5 flex-wrap pt-3.5 mt-3 border-t m-border shrink-0">
            <button
              type="button"
              disabled={!!busy || isRunning}
              onClick={handleRollback}
              className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
            >
              {busy === 'rollback' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" />}
              回滚至 0000 出厂状态
            </button>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setTab('auto')}
                className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
              >
                <Zap className="w-3.5 h-3.5" style={{ color: 'var(--m-amber)' }} />
                改用全自动实测调优
              </button>
              <button
                type="button"
                data-tcpfit-apply-base="true"
                disabled={!!busy || isRunning}
                onClick={handleApplyBaseTune}
                className="px-5 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
              >
                {busy === 'tune' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                应用基础调优 (3 秒生效)
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
