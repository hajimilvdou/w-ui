import { tr } from '../../../shared/language.ts'
import type { BrutalHostStatus, BrutalInboundItem, BrutalInstallTask, InboundBrutalSpec, NodeBrutalConfig, NodeSummary } from '../../types'
import { MAX_BRUTAL_RATE_MBPS, MIN_BRUTAL_RATE_MBPS, normalizeBrutalStrategy, PORT_RATE_HINT, validPortRate } from '../nodes/inboundEdit.ts'

export { MIN_BRUTAL_RATE_MBPS, MAX_BRUTAL_RATE_MBPS, PORT_RATE_HINT, validPortRate }

export function invalidPortRateMessage(
  cfg: Pick<NodeBrutalConfig, 'custom_ports'> | null,
  drafts: Record<number, InboundBrutalSpec>,
): string {
  const cp = cfg?.custom_ports?.find(p => !validPortRate(p.rate_mbps))
  if (cp) return tr('自定义端口 {0} 的限速无效。{1}', 'Invalid speed limit for custom port {0}. {1}', cp.listen_port, PORT_RATE_HINT)
  const entry = Object.entries(drafts).find(([, spec]) => !validPortRate(spec.rate_mbps))
  return entry ? tr('入站 #{0} 的限速无效。{1}', 'Invalid speed limit for inbound #{0}. {1}', entry[0], PORT_RATE_HINT) : ''
}

export function brutalRuntimeNotes(status?: BrutalHostStatus | null): string[] {
  const notes: string[] = []
  if (status?.external_skyline_detected) {
    notes.push(tr('此节点仍提供 Skyline。新版使用 S13 Brutal，内置双发已暂停，外部组件需单独管理。', 'Skyline is still available on this node. S13 Brutal paused built-in duplication. Manage external components separately.'))
  }
  const rt = status?.runtime
  if (rt?.group_floor_overbooked) {
    notes.push(tr('共享组目标合计 {0} Mbps，超过当前共享池 {1} Mbps。实际吞吐以节点测量为准。', 'Shared group targets total {0} Mbps, above the current pool of {1} Mbps. Check node readings for actual throughput.', rt.group_floor_sum_mbps, rt.effective_pool_mbps))
  }
  if (rt?.unverified_param_writes) notes.push(tr('有 {0} 次参数写入未获内核确认。', 'The kernel did not confirm {0} parameter writes.', rt.unverified_param_writes))
  return notes
}

export interface BrutalPollTimers {
  setTimeout: (fn: () => void, ms: number) => any
  clearTimeout: (handle: any) => void
}

// 浏览器中 window.setTimeout / clearTimeout 强校验 this === globalThis；
// 绝对不能用 { setTimeout, clearTimeout } 然后 timers.setTimeout(...)，否则会抛 TypeError: Illegal invocation 导致整个页面白屏。
const DEFAULT_TIMERS: BrutalPollTimers = {
  setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
  clearTimeout: (handle) => globalThis.clearTimeout(handle),
}

export interface BrutalPollUpdate {
  task: BrutalInstallTask
  /** 仅当返回任务与预期 task_id 匹配且进入终态（done / error）时为 true。 */
  finished: boolean
  /** 检测到远端任务被替换或节点重启回到 idle。 */
  replaced: boolean
}

export interface BrutalAutoApplyIntent {
  nodeId: number
  taskId: string
  expectedConfigVersion?: number
  targetIds: number[]
  engine?: 'brutal'
  extreme: boolean
  firstPacketRedundancy?: boolean
  totalRateMbps?: number
  inbounds: BrutalInboundItem[]
  consumed: boolean
}

export interface BrutalAtomicStateResponse {
  node_id: number
  name: string
  online: boolean
  monitor_only: boolean
  config_version: number
  applied_config_version: number
  last_config_error: string
  brutal_config_json: string
  config: NodeBrutalConfig
  inbounds: BrutalInboundItem[]
}

/** M04: 所有 Brutal 入口共用同一节点资格判断，绝不把纯监控节点回退纳入列表。 */
export function filterBrutalEligibleNodes<T extends Pick<NodeSummary, 'monitor_only'>>(nodes: T[]): T[] {
  return nodes.filter((n) => !n.monitor_only)
}

/**
 * B03/F04: 合并批量开关、单入站覆盖与自定义端口后，判断是否仍有任一已启用监听依赖共享 Brutal 池。
 * 与后端 nodeHasActiveSharedBrutal 保持一致：已停用入站 (Enabled=false) 不阻断保存。
 */
export function hasSharedBrutalTarget(
  cfg: Pick<NodeBrutalConfig, 'custom_ports'>,
  inbounds: BrutalInboundItem[],
  drafts: Record<number, InboundBrutalSpec>,
  toggleAll?: boolean,
): boolean {
  for (const cp of cfg.custom_ports || []) {
    if (!cp?.enabled) continue
    if (Number(cp.rate_mbps || 0) >= MIN_BRUTAL_RATE_MBPS) continue
    return true
  }

  if (toggleAll === false) {
    return false
  }

  for (const inb of inbounds) {
    if (!inb.Enabled || !isTCPProtocol(inb.Protocol)) continue
    const spec = drafts[inb.ID] || inb.tcpBrutal || { enabled: false }
    const willEnable = toggleAll === true ? true : Boolean(spec.enabled)
    if (!willEnable) continue
    if (Number(spec.rate_mbps || 0) >= MIN_BRUTAL_RATE_MBPS) continue
    return true
  }

  return false
}

export interface ServerRateState {
  /** 服务器是否已经由用户确认保存过带宽上限 */
  configured: boolean
  /** 已保存的服务器带宽（Mbps）；未配置时为 0 */
  configuredMbps: number
  /** 来自 TCPFit 测速的推荐值（Mbps）；无有效测速时为 0 */
  suggestedMbps: number
  /** 测速来源描述 */
  suggestedSource: string
  /** 表单输入框推荐初值：已配置填保存值；未配置但测过速预填实测值；未配置且未测速留空 */
  initialInput: string
}

/**
 * 解析主控保存的 brutal_config_json，作为表单期望配置的权威来源（C02/C03）。
 * 严格与后端 ParseNodeBrutalConfig 口径一致：仅在省略 rate_configured 且显式保存了 >=5 Mbps 时推断已配置。
 */
export function parseMasterBrutalConfig(raw?: string | null): NodeBrutalConfig | null {
  const s = String(raw || '').trim()
  if (!s || s === '{}' || s === 'null') return null
  try {
    const obj = JSON.parse(s)
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return null
    const hasRateField = Object.prototype.hasOwnProperty.call(obj, 'total_rate_mbps')
    const rateNum = obj.total_rate_mbps
    const rateValid = hasRateField && Number.isInteger(rateNum) && rateNum >= MIN_BRUTAL_RATE_MBPS && rateNum <= MAX_BRUTAL_RATE_MBPS
    const hasExplicitFlag = Object.prototype.hasOwnProperty.call(obj, 'rate_configured')
    // F04: 显式 rate_configured=true 必须同时具备有效 total_rate_mbps，缺失时绝不当成已确认 200M
    const inferredConfigured = hasExplicitFlag
      ? obj.rate_configured === true && rateValid
      : rateValid
    delete obj.skyline_preset
    delete obj.skyline_redundancy
    return {
      ...obj,
      default_engine: 'brutal',
      rate_configured: inferredConfigured,
      total_rate_mbps: rateValid ? rateNum : 200,
      custom_ports: Array.isArray(obj.custom_ports) ? obj.custom_ports : [],
    }
  } catch {
    return null
  }
}

/** 统一判定某台服务器是否已配置过带宽上限，以及输入框默认初值（优先以主控期望配置为准，兼容旧版 Agent）。 */
export function resolveServerRateState(
  status?: Pick<BrutalHostStatus, 'config' | 'suggested_rate_mbps' | 'suggested_rate_source'> | null,
  masterConfig?: NodeBrutalConfig | null,
): ServerRateState {
  const cfg = masterConfig || status?.config
  const savedRate = Math.round(Number(cfg?.total_rate_mbps || 0))
  const configured = Boolean(cfg?.rate_configured) && savedRate >= MIN_BRUTAL_RATE_MBPS
  const rawSuggested = Math.round(Number(status?.suggested_rate_mbps || 0))
  const suggestedMbps = rawSuggested >= MIN_BRUTAL_RATE_MBPS ? Math.min(MAX_BRUTAL_RATE_MBPS, rawSuggested) : 0
  const suggestedSource = String(status?.suggested_rate_source || '').trim()
  const initialInput = configured
    ? String(savedRate)
    : (suggestedMbps >= MIN_BRUTAL_RATE_MBPS ? String(suggestedMbps) : '')
  return {
    configured,
    configuredMbps: configured ? savedRate : 0,
    suggestedMbps,
    suggestedSource,
    initialInput,
  }
}

/** 解析用户输入的服务器带宽（Mbps），合法区间 5~20000，非法或留空返回 null。 */
export function parseRateMbpsInput(raw: string | number): number | null {
  const s = String(raw ?? '').trim()
  if (!s) return null
  const n = Number(s)
  return n > 0 && validPortRate(n) ? n : null
}

const VALID_BRUTAL_STATUSES = new Set(['idle', 'running', 'done', 'error'])

/**
 * 串行轮询狂暴安装任务：上一请求返回后才安排下一次，校验 task_id，
 * 同一任务最多触发一次 finished，并支持 AbortSignal 与测试用假时钟。
 */
export function pollBrutalTask(
  expectedTaskId: string,
  load: (signal: AbortSignal) => Promise<BrutalInstallTask>,
  receive: (update: BrutalPollUpdate) => void,
  delay = 1500,
  timers: BrutalPollTimers = DEFAULT_TIMERS,
): () => void {
  const controller = new AbortController()
  const { signal } = controller
  let timer: any = null
  let settled = false
  let errorStreak = 0

  const schedule = (waitMs = delay) => {
    if (signal.aborted || settled) return
    timer = timers.setTimeout(poll, waitMs)
  }

  const poll = async () => {
    timer = null
    if (signal.aborted || settled) return
    let next: BrutalInstallTask
    try {
      next = await load(signal)
      if (!next || !VALID_BRUTAL_STATUSES.has(next.status) || (next.status !== 'idle' && !next.task_id)) {
        throw new Error(tr('任务状态不完整', 'Incomplete task status'))
      }
      errorStreak = 0
    } catch {
      errorStreak += 1
      const backoffMs = Math.min(10000, delay * Math.pow(2, Math.min(errorStreak - 1, 3)))
      schedule(backoffMs)
      return
    }
    if (signal.aborted || settled) return
    const same = Boolean(expectedTaskId) && next.task_id === expectedTaskId
    if (!same) {
      settled = true
      receive({ task: next, finished: false, replaced: true })
      return
    }
    const done = next.status !== 'running' && next.status !== 'idle'
    if (done) settled = true
    receive({ task: next, finished: done, replaced: false })
    if (!done) schedule()
  }

  schedule()
  return () => {
    settled = true
    controller.abort()
    if (timer !== null) {
      timers.clearTimeout(timer)
      timer = null
    }
  }
}

/** 只有当前组件明确发起、节点与 task_id 完全一致且尚未消费过的意图才能自动保存一次。 */
export function claimBrutalAutoApply(
  intent: BrutalAutoApplyIntent | null,
  nodeId: number,
  taskId?: string,
): BrutalAutoApplyIntent | null {
  if (!intent || intent.consumed || !taskId) return null
  if (intent.nodeId !== nodeId || intent.taskId !== taskId) return null
  intent.consumed = true
  return intent
}

/** 生成用于屏蔽慢返回/切换节点旧响应的请求守卫。 */
export function createLatestRequestGuard() {
  let seq = 0
  let controller: AbortController | null = null
  return {
    begin(): { id: number; signal: AbortSignal } {
      controller?.abort()
      controller = new AbortController()
      seq += 1
      return { id: seq, signal: controller.signal }
    },
    isCurrent(id: number): boolean {
      return id === seq && !controller?.signal.aborted
    },
    cancel(): void {
      seq += 1
      controller?.abort()
      controller = null
    },
  }
}

export function isTCPProtocol(proto: string): boolean {
  const p = String(proto || '').toLowerCase().trim()
  return p !== 'hysteria2' && p !== 'hysteria'
}

/** 使用后端返回的预解析 tcpBrutal 生成覆盖表，避免重复 JSON.parse 与 inherit 策略漂移。 */
export function buildBrutalOverrides(
  inbounds: BrutalInboundItem[],
  targetIds: number[],
): Record<number, InboundBrutalSpec> {
  const selectedSet = new Set(targetIds)
  const overrides: Record<number, InboundBrutalSpec> = {}
  for (const inb of inbounds) {
    if (!isTCPProtocol(inb.Protocol)) continue
    const cur = inb.tcpBrutal || { enabled: false }
    overrides[inb.ID] = {
      enabled: selectedSet.has(inb.ID),
      engine: cur.engine || '',
      strategy: normalizeBrutalStrategy(cur.strategy),
      rate_mbps: Number(cur.rate_mbps || 0),
      cwnd_gain: Number(cur.cwnd_gain || 0),
    }
  }
  return overrides
}
