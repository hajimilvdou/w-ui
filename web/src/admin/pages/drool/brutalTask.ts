import type { BrutalInboundItem, BrutalInstallTask, InboundBrutalSpec } from '../../types'
import { normalizeBrutalStrategy } from '../nodes/inboundEdit.ts'

export interface BrutalPollTimers {
  setTimeout: (fn: () => void, ms: number) => any
  clearTimeout: (handle: any) => void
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
  extreme: boolean
  inbounds: BrutalInboundItem[]
  consumed: boolean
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
  timers: BrutalPollTimers = { setTimeout, clearTimeout },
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
