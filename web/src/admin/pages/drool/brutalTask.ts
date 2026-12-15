import type { BrutalHostStatus, BrutalInboundItem, BrutalInstallTask, InboundBrutalSpec } from '../../types'
import { normalizeBrutalStrategy } from '../nodes/inboundEdit.ts'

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
  targetIds: number[]
  engine?: 'brutal' | 'skyline'
  extreme: boolean
  totalRateMbps?: number
  inbounds: BrutalInboundItem[]
  consumed: boolean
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

/** 统一判定某台服务器是否已配置过带宽上限，以及输入框默认初值。 */
export function resolveServerRateState(status?: Pick<BrutalHostStatus, 'config' | 'suggested_rate_mbps' | 'suggested_rate_source'> | null): ServerRateState {
  const cfg = status?.config
  const savedRate = Math.round(Number(cfg?.total_rate_mbps || 0))
  const configured = Boolean(cfg?.rate_configured) && savedRate >= 10
  const rawSuggested = Math.round(Number(status?.suggested_rate_mbps || 0))
  const suggestedMbps = rawSuggested >= 10 ? Math.min(20000, rawSuggested) : 0
  const suggestedSource = String(status?.suggested_rate_source || '').trim()
  const initialInput = configured
    ? String(savedRate)
    : (suggestedMbps >= 10 ? String(suggestedMbps) : '')
  return {
    configured,
    configuredMbps: configured ? savedRate : 0,
    suggestedMbps,
    suggestedSource,
    initialInput,
  }
}

/** 解析用户输入的服务器带宽（Mbps），合法区间 10~20000，非法或留空返回 null。 */
export function parseRateMbpsInput(raw: string | number): number | null {
  const s = String(raw ?? '').trim()
  if (!s) return null
  const n = Number(s)
  if (!Number.isFinite(n)) return null
  const rounded = Math.round(n)
  if (rounded < 10 || rounded > 20000) return null
  return rounded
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

  const schedule = () => {
    if (signal.aborted || settled) return
    timer = timers.setTimeout(poll, delay)
  }

  const poll = async () => {
    timer = null
    if (signal.aborted || settled) return
    let next: BrutalInstallTask
    try {
      next = await load(signal)
      if (!next || !VALID_BRUTAL_STATUSES.has(next.status) || (next.status !== 'idle' && !next.task_id)) {
        throw new Error('任务状态不完整')
      }
    } catch {
      schedule()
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
