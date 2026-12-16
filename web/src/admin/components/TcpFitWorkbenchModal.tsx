import { tr } from '../../shared/language.ts'
import React, { useEffect, useMemo, useState } from 'react'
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
import { shapeFields, swapFields, tuneFields } from './tcpFitInputs'
import { useTcpFitTask } from './useTcpFitTask'
import type { TcpFitTask } from './tcpFitTask'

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

interface TaskState extends TcpFitTask {
  mode?: string
  progress_pct?: number
  peer_label?: string
  engine?: string
  started_at?: string
  finished_at?: string
  traffic_mb?: number
  logs?: string[]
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
  { value: 'proxy', label: tr('代理高并发 (proxy)', 'High concurrency (proxy)'), description: tr('默认缓冲 1 MB，适合代理转发 / 多连接节点', '1 MB default buffer for proxies and nodes with many connections'), badge: tr('推荐', 'Recommended') },
  { value: 'mixed', label: tr('综合均衡 (mixed)', 'Balanced (mixed)'), description: tr('默认缓冲 2 MB，兼顾网页、流媒体与并发', '2 MB default buffer for browsing, streaming and concurrent connections') },
  { value: 'bulk', label: tr('大流传输 (bulk)', 'Large transfers (bulk)'), description: tr('默认缓冲按 BDP 放大至 1~8 MB，适合大文件同步', 'Default buffer scales with BDP from 1 to 8 MB for large file transfers') },
]

const DURATION_OPTIONS: SkinSelectOption[] = [
  { value: '4', label: tr('4 秒 / 档 (省流快速)', '4 s per step (quick, less data)') },
  { value: '6', label: tr('6 秒 / 档 (TCPFit 标准)', '6 s per step (TCPFit standard)') },
  { value: '8', label: tr('8 秒 / 档 (高精度)', '8 s per step (high precision)') },
]

const SWAP_SIZE_OPTIONS: SkinSelectOption[] = [
  { value: '1', label: tr('1 GB Swap (512MB~1GB 内存机推荐)', '1 GB swap (512 MB to 1 GB RAM)') },
  { value: '2', label: tr('2 GB Swap (多服务小内存推荐)', '2 GB swap (low RAM, multiple services)') },
  { value: '4', label: tr('4 GB Swap (重负载防 OOM)', '4 GB swap (heavy loads)') },
]

const CATEGORY_LABELS: Record<string, string> = {
  all: tr('全部 (31)', 'All (31)'),
  congestion: tr('拥塞控制', 'Congestion control'),
  buffer: tr('BDP 缓冲', 'BDP buffers'),
  queue: tr('窗口与队列', 'Windows and queues'),
  connection: tr('启动与恢复', 'Startup and recovery'),
  memory: tr('连接与内存', 'Connections and memory'),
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
  let reason = tr('2 × BDP + 2 MB 余量', '2 × BDP + 2 MB headroom')
  if (target < 4_194_304) reason = tr('触底保护 (4 MB 下限)', 'Minimum buffer (4 MB)')
  else if (target > cap) reason = tr('按 RAM/32 内存安全封顶 ({0} MB)', 'Capped at RAM/32 ({0} MB)', Math.round(cap / 1048576))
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

export const TcpFitWorkbenchModal: React.FC<TcpFitWorkbenchProps> = (props) => (
  <Workbench key={props.node.id} {...props} />
)

const Workbench: React.FC<TcpFitWorkbenchProps> = ({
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
  const sendNodeCmd = async (action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${node.id}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) {
      throw new Error(res.error || tr('执行 {0} 失败', '{0} failed', action))
    }
    return parseOutput(res?.output)
  }

  const tracking = useTcpFitTask<TaskState>(sendNodeCmd, notify, (next) => {
    if (next.status === 'done' && next.recommended_shape_mbit && next.recommended_shape_mbit > 0) {
      setShapeRateInput(String(next.recommended_shape_mbit))
    }
    void refreshStatus(false)
    onUpdated?.()
  })
  const { task } = tracking

  const refreshStatus = async (syncInputs = false) => {
    const current = tracking.beginRefresh()
    try {
      setLoadError('')
      const data: TcpFitStatus = await sendNodeCmd('detect_network', {})
      if (!current()) return
      setStatus(data)
      tracking.update(data?.active_task)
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
      if (current()) setLoadError(err.message || tr('无法连接节点 Agent 获取内核参数', 'Could not reach the node Agent to read kernel settings'))
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    setLoading(true)
    void refreshStatus(true)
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

  const preview = useMemo(
    () => calcPreview(role, Number(bwInput) || 1000, Number(rttInput) || 150, status?.profile?.ram_mb || 1024),
    [role, bwInput, rttInput, status?.profile?.ram_mb]
  )

  const handleApplyBaseTune = async () => {
    setBusy('tune')
    try {
      const out = await sendNodeCmd('tune_network', {
        role,
        ...tuneFields(bwInput, rttInput),
        enable_initcwnd: enableInitCWND,
      })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(tr('已为「{0}」应用 TCPFit 31 项基础调优！', 'Applied 31 TCPFit settings to “{0}”.', node.name))
      onUpdated?.()
    } catch (err: any) {
      notify(tr('应用调优失败: ', 'Could not apply tuning: ') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleRollback = async () => {
    const ok = await confirm({
      title: tr('回滚至 0000 出厂状态', 'Restore factory baseline 0000'),
      message: tr('确定移除「{0}」的 TCPFit 内核调优、出向限速整形及路由 initcwnd 配置，并恢复原始 sysctl 备份？{1}', 'Remove TCPFit kernel tuning, outbound shaping and route initcwnd settings from “{0}” and restore the original sysctl backup? {1}', node.name, purgeSwapOnRollback ? tr('（同时删除由 W-UI 创建的 Swap 文件）', '(Also deletes the swap file created by W-UI)') : ''),
      confirmLabel: tr('确认回滚', 'Roll back'),
      danger: true,
    })
    if (!ok || !tracking.active.current) return
    setBusy('rollback')
    try {
      const out = await sendNodeCmd('rollback_network', { purge_swap: purgeSwapOnRollback })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(tr('「{0}」已无损回滚至出厂配置', 'Restored original settings on “{0}”', node.name))
      onUpdated?.()
    } catch (err: any) {
      notify(tr('回滚失败: ', 'Rollback failed: ') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleShape = async (off: boolean) => {
    setBusy(off ? 'shape_off' : 'shape')
    try {
      const fields = shapeFields(off, shapeRateInput)
      const out = await sendNodeCmd('shape_network', fields)
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(out?.output || (off ? tr('已移除出向整形并恢复纯 FQ', 'Outbound shaping removed. Restored FQ only.') : tr('已应用 {0} Mbit HTB+FQ 出向整形', 'Applied HTB+FQ outbound shaping at {0} Mbit', fields.rate_mbit)))
      onUpdated?.()
    } catch (err: any) {
      notify(tr('整形配置失败: ', 'Shaping failed: ') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleHardenSwap = async () => {
    setBusy('swap')
    try {
      const out = await sendNodeCmd('harden_swap', swapFields(swapGB))
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      notify(out?.output || tr('低内存 Swap 加固完成', 'Swap configured for low memory'))
    } catch (err: any) {
      notify(tr('Swap 创建失败: ', 'Could not create swap: ') + err.message, 'err')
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
      notify(out?.output || tr('iperf3 安装成功', 'iperf3 installed'))
    } catch (err: any) {
      notify(tr('安装 iperf3 失败: ', 'Could not install iperf3: ') + err.message, 'err')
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
        notify(tr('已并行探测 18 个公共节点，最快：{0} ({1} ms)', 'Checked 18 public servers in parallel. Fastest: {0} ({1} ms)', fastest.label, fastest.rtt_ms))
      } else {
        notify(tr('18 个公共 iperf3 节点暂不可达，可改用自定义主机或集群节点', 'All 18 public iperf3 servers are unavailable. Try a custom host or another cluster node.'), 'err')
      }
    } catch (err: any) {
      notify(tr('探测公共节点失败: ', 'Could not check public servers: ') + err.message, 'err')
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
        notify(tr('当前没有其他在线 W-UI 节点，请使用默认的「18 个公共 iperf3」', 'No other W-UI nodes are online. Use the default 18 public iperf3 servers.'), 'err')
        return
      }
      body.peer_node_id = Number(peerNodeId)
    } else {
      if (!customHost.trim()) {
        notify(tr('请输入自定义 iperf3 服务端主机或 IP', 'Enter the hostname or IP of your iperf3 server'), 'err')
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
      if (!tracking.started(st)) return
      notify(tr('已启动 TCPFit {0} 任务，正在实时采集数据...', 'TCPFit {0} started. Collecting live data…', mode.toUpperCase()))
    } catch (err: any) {
      notify(tr('启动任务失败: ', 'Could not start task: ') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleCancelTask = async () => {
    setBusy('cancel')
    try {
      await tracking.cancel()
    } finally {
      setBusy('')
    }
  }

  const handleArchiveOp = async (op: 'save' | 'restore' | 'rename' | 'delete', id = '', name = '') => {
    if (op === 'delete') {
      const ok = await confirm({
        title: tr('删除存档 #{0}', 'Delete snapshot #{0}', id),
        message: tr('删除后无法恢复该历史配置快照，确定继续？', 'This snapshot cannot be recovered once deleted. Continue?'),
        confirmLabel: tr('确认删除', 'Delete'),
        danger: true,
      })
      if (!ok || !tracking.active.current) return
    }
    if (op === 'restore') {
      const ok = await confirm({
        title: tr('恢复存档 #{0}', 'Restore snapshot #{0}', id),
        message: tr('将「{0}」的内核参数、出向整形与路由配置切换至存档 #{1}，确定继续？', 'Restore kernel settings, outbound shaping and routes on “{0}” from snapshot #{1}?', node.name, id),
        confirmLabel: tr('确认恢复', 'Restore'),
      })
      if (!ok || !tracking.active.current) return
    }
    setBusy(`arch_${op}_${id}`)
    try {
      const out = await sendNodeCmd('tcpfit_archives', {
        op,
        id,
        ...(op === 'save' && { name: saveLabel.trim(), role, ...tuneFields(bwInput, rttInput) }),
        ...(op === 'rename' && { name: name.trim() }),
      })
      if (out?.status) setStatus(out.status)
      else await refreshStatus(false)
      if (op === 'save') setSaveLabel('')
      if (op === 'rename') {
        setRenamingId(null)
        setRenameText('')
      }
      notify(out?.message || tr('存档操作已完成', 'Snapshot operation completed'))
      onUpdated?.()
    } catch (err: any) {
      notify(tr('存档操作失败: ', 'Snapshot operation failed: ') + err.message, 'err')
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
      label: tr('自动优选 18 个公共 iperf3 节点中最快节点', 'Automatically choose the fastest of 18 public iperf3 servers'),
      badge: tr('推荐', 'Recommended'),
      description: tr('单台服务器开箱即用，未装 iperf3 时自动补装', 'Works with a single server. Installs iperf3 if needed.'),
    }
    const probed = publicPeers.map((p) => ({
      value: p.id,
      label: `[${p.region}] ${p.label}`,
      badge: p.online ? `${p.rtt_ms} ms` : tr('离线', 'Offline'),
      description: `${p.host}:${p.port}`,
      disabled: !p.online,
    }))
    return [autoOpt, ...probed]
  }, [publicPeers])

  const siblingOptions: SkinSelectOption[] = useMemo(
    () =>
      siblingNodes.map((n) => ({
        value: String(n.id),
        label: `${n.name} (${n.public_ipv4 || n.public_host || tr('已在线', 'Online')})`,
        badge: 'Go TCP_INFO',
        description: tr('两台 W-UI 节点免装 iperf3 零依赖互测', 'Test between two W-UI nodes without installing iperf3'),
      })),
    [siblingNodes]
  )

  // Shared Peer Selector (Default = 18 Public iperf3 Peers!)
  const renderPeerSelector = () => (
    <div className="p-4 rounded-2xl m-subtle space-y-3 border m-border">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="text-xs font-bold flex items-center gap-1.5">
          <Activity className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
          {tr('测速对端选择', 'Choose a test peer')}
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
            {tr('18 个公共 iperf3', '18 public iperf3 servers')}
          </button>
          <button
            type="button"
            data-peer-source="wui_node"
            onClick={() => setPeerSource('wui_node')}
            className={`px-2.5 py-1 font-medium cursor-pointer transition ${
              peerSource === 'wui_node' ? 'm-cocoa' : 'm-muted hover:opacity-85'
            }`}
          >
            {tr('W-UI 集群节点 (', 'W-UI cluster node (')}{siblingNodes.length})
          </button>
          <button
            type="button"
            data-peer-source="custom"
            onClick={() => setPeerSource('custom')}
            className={`px-2.5 py-1 font-medium cursor-pointer transition ${
              peerSource === 'custom' ? 'm-cocoa' : 'm-muted hover:opacity-85'
            }`}
          >
            {tr('自定义主机', 'Custom host')}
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
                ariaLabel={tr('公共 iperf3 节点', 'Public iperf3 servers')}
              />
            </div>
            <button
              type="button"
              disabled={probingPeers}
              onClick={handleProbePublicPeers}
              className="px-3.5 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
            >
              {probingPeers ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RefreshCw className="w-3.5 h-3.5" />}
              {probingPeers ? tr('探测延迟中...', 'Checking latency…') : tr('查看 18 节点延迟', 'View latency for 18 servers')}
            </button>
          </div>
          <div className="text-[11px] m-muted flex items-center justify-between gap-2 flex-wrap">
            <span>
              {tr('默认使用全球 18 个公共 iperf3 节点（Leaseweb / Clouvider），单机开箱即用；', 'By default, 18 public iperf3 servers worldwide (Leaseweb / Clouvider) are available for single-server setups.')} {prof?.has_iperf3 ? tr('本机已就绪 iperf3。', 'iperf3 is ready on this server.') : tr('启动测速时若未安装 iperf3 将自动安装。', 'If needed, iperf3 will be installed when the test starts.')}
            </span>
            {!prof?.has_iperf3 && (
              <button
                type="button"
                disabled={busy === 'iperf3'}
                onClick={handleInstallIperf3}
                className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold inline-flex items-center gap-1 cursor-pointer"
              >
                {busy === 'iperf3' ? <Loader2 className="w-3 h-3 animate-spin" /> : <Download className="w-3 h-3" />}
                {tr('提前安装 iperf3', 'Install iperf3 now')}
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
              placeholder={tr('选择另一台在线 W-UI 服务器作为测速接收端...', 'Choose another online W-UI server as the receiver…')}
              ariaLabel={tr('测速对端 W-UI 节点', 'W-UI test peer')}
            />
          ) : (
            <div className="text-xs m-muted p-3 rounded-xl tcpfit-metric-tile">
              {tr('当前仅有一台在线服务器。请直接使用默认的「18 个公共 iperf3」测速对端即可。', 'Only one server is online. Use the default 18 public iperf3 servers for this test.')}
            </div>
          )}
          <div className="text-[11px] m-muted">
            {tr('多机用户可选集群内另一台 W-UI 服务器：内置 Go', 'With multiple servers, you can use another W-UI server in the cluster. The built-in Go')} <code className="font-mono">TCP_INFO</code> {tr('加密临时接收端（39980~39989），免装 iperf3 且不受公共节点限流影响。', 'receiver uses temporary encrypted connections (39980–39989) without iperf3 or public server rate limits.')}
          </div>
        </div>
      )}

      {peerSource === 'custom' && (
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
          <input
            value={customHost}
            onChange={(e) => setCustomHost(e.target.value)}
            placeholder={tr('自建 iperf3 主机域名或 IP', 'Your iperf3 hostname or IP')}
            className="sm:col-span-2 px-3 py-2 rounded-xl m-input text-xs font-mono"
          />
          <input
            type="number"
            value={customPort}
            onChange={(e) => setCustomPort(e.target.value)}
            placeholder={tr('端口 (5201)', 'Port (5201)')}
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
          <span className="font-semibold">{tr('限速器拐点曲线（吞吐 Mbps vs 重传丢包 %）', 'Rate limit threshold (throughput in Mbps vs retransmission %)')}</span>
          <div className="flex items-center gap-3 m-muted">
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-0.5 inline-block" style={{ background: 'var(--m-teal)' }} /> {tr('实测吞吐', 'Measured throughput')}
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ background: 'var(--m-rose)' }} /> {tr('丢包重传%', 'Retransmissions %')}
            </span>
            <span className="inline-flex items-center gap-1">
              <span className="w-2.5 h-0.5 inline-block border-t border-dashed" style={{ borderColor: 'var(--m-amber)' }} /> {tr('拐点阈值 (', 'Threshold (')}{threshold}%)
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
                    {tr('拐点', 'Knee point')} {p.rate_mbit}M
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
              <span>{tr('对端:', 'Peer:')} {task.peer_label || '—'}</span>
              <span>·</span>
              <span>{tr('已耗:', 'Used:')} {(task.traffic_mb || 0).toFixed(1)} MB</span>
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
                  <th className="px-3 py-2">{tr('档位', 'Step')}</th>
                  <th className="px-3 py-2">{tr('阶段', 'Stage')}</th>
                  <th className="px-3 py-2">{tr('实测吞吐', 'Measured throughput')}</th>
                  <th className="px-3 py-2">{tr('重传数', 'Retransmissions')}</th>
                  <th className="px-3 py-2">{tr('丢包率', 'Packet loss')}</th>
                  <th className="px-3 py-2">RTT</th>
                  <th className="px-3 py-2">{tr('结论', 'Result')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--m-border)] font-mono">
                {task.sweep_points.map((pt, idx) => (
                  <tr key={idx}>
                    <td className="px-3 py-1.5 font-semibold">
                      {pt.rate_mbit === 0 ? tr('无整形', 'No shaping') : `${pt.rate_mbit} Mbit`}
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
              <div className="text-base font-bold tracking-tight">{tr('TCPFit 服务器调优 ·', 'TCPFit server tuning ·')} {node.name}</div>
              {status?.applied ? (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">
                  {tr('已应用 TCPFit 调优', 'TCPFit applied')}
                </span>
              ) : (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-amber-pill font-semibold">
                  {tr('尚未调优', 'Not tuned')}
                </span>
              )}
              {prof && prof.shaper_rate_mbit > 0 && (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-violet-pill font-semibold">
                  {tr('出向整形', 'Outbound shaping')} {prof.shaper_rate_mbit} Mbit
                </span>
              )}
              {isRunning && (
                <span className="px-2.5 py-0.5 rounded-full text-[11px] m-amber-pill font-semibold inline-flex items-center gap-1">
                  <Loader2 className="w-3 h-3 animate-spin" />
                  {tr('运行中 (', 'Running (')}{task?.progress_pct || 0}%)
                </span>
              )}
            </div>
            <div className="text-xs m-muted">
              {tr('参考 Kylin010/tcpfit：按每台机器实测 BDP 与限速器拐点推导参数，自动保存 0000 出厂基线，随时无损回滚。', 'Based on Kylin010/tcpfit. Uses each server\'s measured BDP and rate limit threshold to tune settings. Saves the original baseline as 0000 for rollback.')}
            </div>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              onClick={() => refreshStatus(false)}
              title={tr('刷新检测状态', 'Refresh status')}
              className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer"
            >
              <RefreshCw className={`w-4 h-4 ${loading ? 'animate-spin' : ''}`} />
            </button>
            {onClose && (
              <button
                type="button"
                onClick={onClose}
                aria-label={tr('关闭调优工作台', 'Close tuning panel')}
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
              ['overview', tr('状态总览', 'Overview'), LayoutDashboard],
              ['auto', tr('一键调优 (推荐)', 'Auto tune (recommended)'), Zap],
              ['tune', tr('基础调优', 'Basic tuning'), Sliders],
              ['sweep', tr('拐点与整形', 'Threshold and shaping'), Wrench],
              ['verify', tr('端口验证', 'Port checks'), ShieldCheck],
              ['archives', tr('存档与加固 ({0})', 'Snapshots & swap ({0})', status?.archives?.length || 0), Archive],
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
              <span>{tr('正在探测服务器网卡、内存、拥塞算法、qdisc 与路由参数...', 'Checking network interfaces, memory, congestion control, queues and routes…')}</span>
            </div>
          ) : loadError ? (
            <div className="p-4 rounded-2xl m-rose-pill flex items-center justify-between gap-3">
              <span className="text-xs font-medium">{loadError}</span>
              <button
                type="button"
                onClick={() => refreshStatus(true)}
                className="px-3 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer"
              >
                {tr('重试', 'Retry')}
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
                        <Activity className="w-3 h-3" /> {tr('出口网卡', 'Outbound interface')}
                      </div>
                      <div className="font-mono font-bold truncate">{prof.iface}</div>
                      <div className="text-[10px] m-muted truncate">
                        {prof.driver} · {prof.rx_queues}Q{prof.link_mbps > 0 ? ` · ${prof.link_mbps}M` : ''}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted flex items-center gap-1">
                        <Cpu className="w-3 h-3" /> {tr('内核与虚拟化', 'Kernel and virtualization')}
                      </div>
                      <div className="font-mono font-bold truncate">{prof.kernel.split('-')[0]}</div>
                      <div className="text-[10px] m-muted truncate">
                        {prof.cores} vCPU · {prof.virt}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted flex items-center gap-1">
                        <HardDrive className="w-3 h-3" /> {tr('内存与 Swap', 'Memory and swap')}
                      </div>
                      <div className="font-mono font-bold">{prof.ram_mb} MB</div>
                      <div className="text-[10px]" style={{ color: prof.low_ram_warning ? 'var(--m-amber)' : 'var(--m-muted)' }}>
                        Swap {prof.swap_total_mb > 0 ? `${prof.swap_total_mb} MB` : tr('未开启', 'Off')}
                      </div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">{tr('拥塞 / 队列', 'Congestion / queue')}</div>
                      <div
                        className="font-mono font-bold truncate"
                        style={{ color: status?.current?.['net.ipv4.tcp_congestion_control'] === 'bbr' ? 'var(--m-teal)' : 'var(--m-amber)' }}
                      >
                        {status?.current?.['net.ipv4.tcp_congestion_control'] || '—'} · {prof.active_qdisc}
                      </div>
                      <div className="text-[10px] m-muted">{prof.bbr_available ? tr('内核支持 BBR', 'Kernel supports BBR') : tr('仅支持 cubic', 'Cubic only')}</div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">{tr('出向整形 / 首窗', 'Outbound shaping / initial window')}</div>
                      <div className="font-mono font-bold truncate">
                        {prof.shaper_rate_mbit > 0 ? `${prof.shaper_rate_mbit} Mbit` : tr('无整形 (纯 FQ)', 'No shaping (FQ only)')}
                      </div>
                      <div className="text-[10px] m-muted">initcwnd {prof.initcwnd > 0 ? prof.initcwnd : tr('默认(10)', 'Default (10)')}</div>
                    </div>
                    <div className="tcpfit-metric-tile space-y-0.5">
                      <div className="text-[10px] m-muted">{tr('开机累计重传率', 'Retransmission rate since boot')}</div>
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
                          ? tr('当前已启用 TCPFit 调优（{0} + {1}，单连接缓冲上限 {2}）', 'TCPFit active ({0} + {1}, buffer limit per connection {2})', status.current?.['net.ipv4.tcp_congestion_control'] || 'bbr', prof.active_qdisc, fmtMB(status.current?.['net.core.rmem_max']))
                          : tr('这台服务器尚未进行 TCPFit 调优，建议根据需要选择调优方式：', 'TCPFit has not been applied. Choose how to tune this server.')}
                      </div>
                      <div className="text-[11px] m-muted">
                        {tr('不想等待选「基础调优」（约 3 秒立即可用）；追求极限带宽与零限速器丢包选「一键调优」（实测口子与拐点）。', 'Basic tuning takes about 3 seconds. Auto tune measures bandwidth and the rate limit threshold to reduce packet loss.')}
                      </div>
                    </div>
                    <div className="flex items-center gap-2 shrink-0 flex-wrap">
                      <button
                        type="button"
                        onClick={() => setTab('tune')}
                        className="px-3.5 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Sliders className="w-3.5 h-3.5" />
                        {tr('去基础调优 (3 秒)', 'Basic tuning (3 seconds)')}
                      </button>
                      <button
                        type="button"
                        onClick={() => setTab('auto')}
                        className="px-4 py-1.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Zap className="w-3.5 h-3.5" />
                        {tr('去一键自动调优 (推荐)', 'Auto tune (recommended)')}
                      </button>
                    </div>
                  </div>

                  {prof.low_ram_warning && (
                    <div className="p-3 rounded-xl m-amber-pill flex items-center justify-between gap-2 flex-wrap text-xs">
                      <span className="flex items-center gap-1.5 font-medium">
                        <AlertTriangle className="w-4 h-4 shrink-0" />
                        {tr('低内存提醒：本机仅', 'Low memory: this server has only')} {prof.ram_mb} {tr('MB RAM 且无 Swap，建议前往「存档与加固」添加 1~2 GB Swap 防止 OOM。', 'MB RAM and no swap. Add 1–2 GB of swap in Snapshots & swap to avoid running out of memory.')}
                      </span>
                      <button
                        type="button"
                        onClick={() => setTab('archives')}
                        className="px-3 py-1 rounded-lg m-cocoa text-[11px] font-semibold cursor-pointer"
                      >
                        {tr('去加固 Swap', 'Set up swap')}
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
                        {status?.backup_exists ? tr('0000 出厂基线已备份', 'Original baseline 0000 saved') : tr('首次调优将自动备份 0000 出厂基线', 'The first tuning run will save the original baseline as 0000')}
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
                                  <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill">{tr('内核不支持已跳过', 'Skipped: unsupported by kernel')}</span>
                                ) : (
                                  <div className="flex flex-col items-end">
                                    <span style={{ color: matched ? 'var(--m-teal)' : 'var(--m-amber)' }} className="font-semibold">
                                      {cur}
                                    </span>
                                    {!matched && <span className="text-[10px] m-muted">{tr('推荐:', 'Recommended:')} {p.value}</span>}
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
                      {tr('对应', 'Matches')} <code className="font-mono">tcpfit</code> {tr('菜单「1. 一键调优」：自动探顶实测带宽 → 按实测 BDP 写入 31 项参数 → 检测机房硬限速拐点并按需整形 → 复验测速 → 自动存档。', '“1. Auto tune”: measure bandwidth → apply 31 settings based on measured BDP → detect rate limits and apply shaping as needed → retest → save a snapshot.')}
                    </span>
                  </div>

                  {renderPeerSelector()}

                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">{tr('机器用途 (Role)', 'Server role')}</div>
                      <SkinSelect value={role} onChange={setRole} options={ROLE_OPTIONS} size="sm" className="w-full" ariaLabel={tr('机器用途', 'Server usage')} />
                    </div>
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">{tr('单档测速时长', 'Test duration per step')}</div>
                      <SkinSelect value={stepDuration} onChange={setStepDuration} options={DURATION_OPTIONS} size="sm" className="w-full" ariaLabel={tr('单档时长', 'Time per step')} />
                    </div>
                    <div className="space-y-1">
                      <div className="text-[11px] m-muted font-medium">{tr('名义带宽上限 Mbps (留空自动实测)', 'Nominal bandwidth in Mbps (blank for automatic)')}</div>
                      <input
                        type="number"
                        min={20}
                        max={40000}
                        value={sweepCeiling}
                        onChange={(e) => setSweepCeiling(e.target.value)}
                        placeholder={tr('留空则先无整形现场实测', 'Leave blank to measure without shaping first')}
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
                      <span>{tr('即使初始重传极低也强制执行全档位拐点扫描', 'Scan all rates even if initial retransmissions are very low')}</span>
                    </label>
                    <span className="text-[11px] m-muted">
                      {tr('若触发拐点扫描预计消耗 ~', 'A full scan may use about')} {preview.estTrafficGB} {tr('GB 流量。取消会清理临时队列，已应用的设置会保留。', 'GB of traffic. Canceling clears temporary queues but keeps applied settings.')}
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
                          {tr('开始一键全自动调优', 'Start auto tuning')}
                        </button>
                        <button
                          type="button"
                          data-tcpfit-run-probe="true"
                          disabled={!!busy}
                          onClick={() => handleStartTask('probe')}
                          className="px-4 py-2.5 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          <Activity className="w-3.5 h-3.5" style={{ color: 'var(--m-violet)' }} />
                          {tr('仅探测真实带宽 (Probe)', 'Measure bandwidth only (Probe)')}
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        disabled={busy === 'cancel' || !task?.task_id}
                        onClick={handleCancelTask}
                        className="px-4 py-2.5 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Square className="w-3.5 h-3.5" />
                        {tr('取消调优任务', 'Cancel tuning')}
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
                    {tr('对应', 'Matches')} <code className="font-mono">tcpfit</code> {tr('菜单「2. 基础调优」：不做耗时测速，仅根据本机内存与所选口子带宽立即计算并写入 31 项内核参数（BBR + FQ + BDP 缓冲 + initcwnd=32），约 3 秒生效。', '“2. Basic tuning” skips speed tests and uses RAM and bandwidth to apply 31 kernel settings (BBR + FQ + BDP buffers + initcwnd=32) in about 3 seconds.')}
                  </div>

                  <div className="p-4 rounded-2xl m-subtle border m-border space-y-4">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                      <div className="space-y-1.5">
                        <div className="text-xs font-semibold">{tr('1. 机器用途 (Role)', '1. Server role')}</div>
                        <SkinSelect value={role} onChange={setRole} options={ROLE_OPTIONS} className="w-full" ariaLabel={tr('机器用途', 'Server usage')} />
                      </div>
                      <div className="space-y-1.5">
                        <div className="text-xs font-semibold flex items-center justify-between gap-2">
                          <span>{tr('2. 机器口子带宽 (Mbps)', '2. Server bandwidth (Mbps)')}</span>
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
                        <div className="text-[11px] m-muted">{tr('理论 BDP 缓冲基线', 'Theoretical BDP buffer')}</div>
                        <div className="font-mono font-bold text-base" style={{ color: 'var(--m-teal)' }}>
                          {fmtMB(preview.bdp)}
                        </div>
                        <div className="text-[10px] m-muted font-mono">{preview.bdp.toLocaleString()} B</div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">{tr('单连接缓冲上限 (rmem_max)', 'Buffer limit per connection (rmem_max)')}</div>
                        <div className="font-mono font-bold text-base" style={{ color: 'var(--m-cocoa)' }}>
                          {fmtMB(preview.bufMax)}
                        </div>
                        <div className="text-[10px] m-muted truncate" title={preview.reason}>
                          {preview.reason}
                        </div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">{tr('默认缓冲 (rmem_default)', 'Default buffer (rmem_default)')}</div>
                        <div className="font-mono font-bold text-base">{fmtMB(preview.bufDef)}</div>
                        <div className="text-[10px] m-muted">{tr('按', 'Based on the')} {role} {tr('并发模型推导', 'concurrency model')}</div>
                      </div>
                      <div className="tcpfit-metric-tile space-y-0.5">
                        <div className="text-[11px] m-muted">{tr('tcp_mem 全局内存页', 'Global tcp_mem pages')}</div>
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
                        {tr('高级微调选项（普通用户保持默认即可：自动按 150ms 跨国链路 + 首包窗口 32 计算）', 'Advanced settings (defaults use 150 ms RTT and an initial window of 32)')}
                      </button>
                      {showAdvancedTune && (
                        <div className="mt-3 grid grid-cols-1 md:grid-cols-2 gap-3 p-3 rounded-xl tcpfit-metric-tile text-xs">
                          <div className="space-y-1">
                            <div className="text-[11px] font-semibold">{tr('跨国链路参考延迟 RTT (ms)', 'Reference round-trip time (ms)')}</div>
                            <input
                              type="number"
                              min={1}
                              max={2000}
                              value={rttInput}
                              onChange={(e) => setRttInput(e.target.value)}
                              className="w-full px-3 py-1.5 rounded-xl m-input text-xs font-mono"
                            />
                            <div className="text-[10px] m-muted">
                              {tr('仅用于公式 BDP = 带宽 × RTT 计算最大窗口。tcpfit 源码默认 150ms，美西/日新跨国线路无需修改。', 'Used only to size the maximum window (BDP = bandwidth × RTT). The 150 ms default suits most long-distance routes.')}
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
                              <span>{tr('开启默认路由', 'Enable on the default route')} <code className="font-mono">initcwnd=32 / initrwnd=32</code></span>
                            </label>
                            <div className="text-[10px] m-muted">
                              {tr('将 TCP 初始拥塞窗口从默认 10 提升至 32，显著加快网页首屏与短视频起播速度。', 'Raises the initial TCP congestion window from 10 to 32 to help pages and short videos load faster.')}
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
                        <div className="text-[11px] m-muted font-medium">{tr('单档测速时长', 'Test duration per step')}</div>
                        <SkinSelect value={stepDuration} onChange={setStepDuration} options={DURATION_OPTIONS} size="sm" className="w-full" ariaLabel={tr('单档时长', 'Time per step')} />
                      </div>
                      <div className="space-y-1">
                        <div className="text-[11px] m-muted font-medium">{tr('扫描上限 Mbps (留空自动探顶)', 'Scan limit in Mbps (blank for automatic)')}</div>
                        <input
                          type="number"
                          min={20}
                          max={40000}
                          value={sweepCeiling}
                          onChange={(e) => setSweepCeiling(e.target.value)}
                          placeholder={tr('留空则先无整形探顶', 'Leave blank to measure peak speed without shaping')}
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
                        <span>{tr('扫出限速器拐点后自动应用并持久化 HTB+FQ 整形', 'Apply and save HTB+FQ shaping after finding the rate limit threshold')}</span>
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
                          {tr('开始拐点扫描 (Sweep)', 'Start threshold scan (Sweep)')}
                        </button>
                      ) : (
                        <button
                          type="button"
                          disabled={busy === 'cancel' || !task?.task_id}
                          onClick={handleCancelTask}
                          className="px-4 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                        >
                          <Square className="w-3.5 h-3.5" /> {tr('取消任务', 'Cancel task')}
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
                          {tr('手动 HTB + FQ 出向限速整形（绕开上游硬限速器丢包）', 'Manual HTB + FQ outbound shaping to reduce upstream rate-limit loss')}
                        </div>
                        <div className="text-[11px] m-muted mt-0.5">
                          {tr('在发包离卡前平滑限速 pacing，支持多队列 mq 保护与 systemd 开机持久化。', 'Smooths outbound traffic before it leaves the interface. Supports mq and persists across systemd restarts.')}
                        </div>
                      </div>
                      <span className={`px-2.5 py-1 rounded-full text-[11px] font-semibold ${prof?.shaper_rate_mbit ? 'm-violet-pill' : 'm-teal-pill'}`}>
                        {tr('当前：', 'Current:')} {prof?.shaper_rate_mbit ? `HTB+FQ ${prof.shaper_rate_mbit} Mbit` : tr('纯 {0} (无限速)', '{0} only (unlimited)', prof?.active_qdisc || 'fq')}
                      </span>
                    </div>

                    <div className="flex items-end gap-3 flex-wrap">
                      <div className="w-44 space-y-1">
                        <div className="text-[11px] m-muted">{tr('目标出向速率 (Mbit)', 'Target outbound rate (Mbit)')}</div>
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
                      {tr('自动推导：burst = cburst =', 'Calculated: burst = cburst =')} {Math.max(32768, (Number(shapeRateInput) || 1) * 500).toLocaleString()} B · quantum = 1514 · leaf fq maxrate {Number(shapeRateInput) || 0}mbit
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
                        {tr('应用并持久化 HTB+FQ 整形', 'Apply and save HTB+FQ shaping')}
                      </button>
                      <button
                        type="button"
                        data-tcpfit-clear-shape="true"
                        disabled={!!busy || isRunning || !prof?.has_tc}
                        onClick={() => handleShape(true)}
                        className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'shape_off' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" />}
                        {tr('移除整形（恢复纯 FQ）', 'Remove shaping (restore FQ only)')}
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
                      {tr('不改动当前配置，实测「单流 (1 Stream)」与「四流并发 (4 Streams)」的真实吞吐与丢包重传率。', 'Measure throughput and retransmissions with one stream and four parallel streams without changing settings.')}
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
                        {tr('开始端口能力验证 (1流 + 4流)', 'Test port capacity (1 + 4 streams)')}
                      </button>
                    ) : (
                      <button
                        type="button"
                        disabled={busy === 'cancel' || !task?.task_id}
                        onClick={handleCancelTask}
                        className="px-4 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <Square className="w-3.5 h-3.5" /> {tr('停止验证', 'Stop test')}
                      </button>
                    )}
                  </div>

                  {isRunning && (
                    <div className="p-3 rounded-xl m-subtle border m-border text-xs flex items-center justify-between">
                      <span className="inline-flex items-center gap-2 font-medium">
                        <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-cocoa)' }} />
                        {task?.stage || tr('正在验证端口吞吐与重传...', 'Checking port throughput and retransmissions…')}
                      </span>
                      <span className="font-mono m-muted">{task?.progress_pct || 0}%</span>
                    </div>
                  )}

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
                    {[
                      { title: tr('单流能力 (1 Stream)', 'Single stream'), sub: tr('决定单连接 4K 播放 / 单线程下载上限', 'Indicates 4K playback and single-connection download capacity'), data: task?.verify_single },
                      { title: tr('四流并发 (4 Streams)', 'Four parallel streams'), sub: tr('决定多人共用与满口子极限吞吐', 'Indicates shared and peak throughput'), data: task?.verify_multi },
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
                                <div className="text-[10px] font-sans m-muted">{tr('有效吞吐', 'Goodput')}</div>
                                <div className="text-lg font-bold mt-0.5" style={{ color: 'var(--m-teal)' }}>
                                  {data.goodput_mbps.toFixed(1)} <span className="text-xs font-normal">Mbps</span>
                                </div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">{tr('重传 / 丢包率', 'Retransmission / packet loss')}</div>
                                <div className="text-lg font-bold mt-0.5" style={{ color: data.loss_pct > 0.25 ? 'var(--m-rose)' : 'var(--m-text)' }}>
                                  {data.loss_pct.toFixed(3)}%
                                </div>
                                <div className="text-[10px] m-muted">{data.retrans} retrans</div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">{tr('实测平均 RTT', 'Mean measured RTT')}</div>
                                <div className="font-bold mt-0.5">{data.rtt_ms > 0 ? `${data.rtt_ms.toFixed(1)} ms` : '—'}</div>
                              </div>
                              <div className="tcpfit-metric-tile">
                                <div className="text-[10px] font-sans m-muted">{tr('整形达标率 / 引擎', 'Shaping target reached / engine')}</div>
                                <div className="font-bold mt-0.5">
                                  {attainment !== null ? `${attainment}%` : data.engine === 'native_tcp_info' ? 'TCP_INFO' : 'iperf3'}
                                </div>
                              </div>
                            </div>
                          ) : (
                            <div className="py-8 text-center text-xs m-muted">{tr('尚未运行验证，点击上方按钮开始实测', 'No results yet. Start a test above.')}</div>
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
                        placeholder={tr('输入存档名称（如 晚高峰-300M、纯FQ满速）...', 'Snapshot name, e.g. Evening 300M or Full-speed FQ…')}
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
                        {tr('保存当前状态', 'Save current settings')}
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
                          <span>{tr('回滚时一并清理 W-UI Swap', 'Remove W-UI swap on rollback')}</span>
                        </label>
                      )}
                      <button
                        type="button"
                        disabled={!!busy}
                        onClick={handleRollback}
                        className="px-3.5 py-2 rounded-xl m-rose-pill text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        <RotateCcw className="w-3.5 h-3.5" />
                        {tr('一键出厂回滚 (0000)', 'Restore original baseline (0000)')}
                      </button>
                    </div>
                  </div>

                  {/* Archive List */}
                  <div className="space-y-2">
                    {(status?.archives || []).length === 0 ? (
                      <div className="p-6 rounded-2xl m-subtle border m-border text-center text-xs m-muted">
                        {tr('尚无调优存档。首次调优后会自动生成受保护的', 'No snapshots yet. The first tuning run will save the protected')} <code className="font-mono">0000</code> {tr('出厂基线。', 'original baseline.')}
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
                                    {tr('保存', 'Save')}
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setRenamingId(null)}
                                    className="px-2 py-1 rounded-lg tcpfit-tab-btn text-[11px] cursor-pointer"
                                  >
                                    {tr('取消', 'Cancel')}
                                  </button>
                                </div>
                              ) : (
                                <span className="font-bold">{arch.name}</span>
                              )}
                              {arch.is_factory && (
                                <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-semibold">{tr('出厂基线 · 受保护', 'Original baseline · Protected')}</span>
                              )}
                              {arch.is_current && (
                                <span className="px-2 py-0.5 rounded-full text-[10px] m-teal-pill font-semibold">{tr('当前生效', 'Active')}</span>
                              )}
                            </div>
                            <div className="text-[11px] m-muted font-mono flex items-center gap-2.5 flex-wrap">
                              <span>{tr('算法:', 'Algorithm:')} {arch.congestion_control || '—'}</span>
                              <span>{tr('缓冲:', 'Buffer:')} {fmtMB(arch.rmem_max)}</span>
                              <span>{tr('整形:', 'Shaping:')} {arch.shaper_rate_mbit > 0 ? `${arch.shaper_rate_mbit} Mbit` : tr('无整形', 'No shaping')}</span>
                              <span>initcwnd: {arch.initcwnd > 0 ? arch.initcwnd : tr('默认', 'Default')}</span>
                              <span>{tr('时间:', 'Time:')} {arch.created_at ? new Date(arch.created_at).toLocaleString() : '—'}</span>
                            </div>
                          </div>

                          <div className="flex items-center gap-1.5 shrink-0">
                            <button
                              type="button"
                              disabled={!!busy}
                              onClick={() => handleArchiveOp('restore', arch.id)}
                              className="px-3 py-1.5 rounded-xl m-cocoa text-[11px] font-semibold cursor-pointer"
                            >
                              {tr('恢复此档', 'Restore')}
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
                                  {tr('重命名', 'Rename')}
                                </button>
                                <button
                                  type="button"
                                  disabled={!!busy}
                                  onClick={() => handleArchiveOp('delete', arch.id)}
                                  className="p-1.5 rounded-xl tcpfit-tab-btn text-red-500 cursor-pointer"
                                  title={tr('删除存档', 'Delete snapshot')}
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
                          {tr('低内存防 OOM Swap 加固与组件检查', 'Swap and component checks for low-memory servers')}
                        </div>
                        <div className="text-[11px] m-muted mt-0.5">
                          {tr('当前 Swap：{0} MB（已用 {1} MB）', 'Swap {0} MB ({1} MB used)', prof?.swap_total_mb || 0, prof?.swap_used_mb || 0)} · tc: {prof?.has_tc ? tr('就绪', 'Ready') : tr('缺失', 'Missing')} · iperf3: {prof?.has_iperf3 ? tr('已安装', 'Installed') : tr('测速时自动安装', 'Installs automatically during a test')}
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
                          {tr('手动安装 iperf3', 'Install iperf3 manually')}
                        </button>
                      )}
                    </div>
                    <div className="flex items-center gap-2.5 flex-wrap">
                      <div className="w-72">
                        <SkinSelect value={swapGB} onChange={setSwapGB} options={SWAP_SIZE_OPTIONS} size="sm" className="w-full" ariaLabel={tr('Swap 大小', 'Swap size')} />
                      </div>
                      <button
                        type="button"
                        disabled={!!busy}
                        onClick={handleHardenSwap}
                        className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {busy === 'swap' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
                        {tr('创建 Swap / 应用 swappiness=10', 'Create swap / set swappiness=10')}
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
              {tr('回滚至 0000 出厂状态', 'Restore factory baseline 0000')}
            </button>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setTab('auto')}
                className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
              >
                <Zap className="w-3.5 h-3.5" style={{ color: 'var(--m-amber)' }} />
                {tr('改用全自动实测调优', 'Switch to auto tuning with speed tests')}
              </button>
              <button
                type="button"
                data-tcpfit-apply-base="true"
                disabled={!!busy || isRunning}
                onClick={handleApplyBaseTune}
                className="px-5 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer"
              >
                {busy === 'tune' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                {tr('应用基础调优 (3 秒生效)', 'Apply basic tuning (3 seconds)')}
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
