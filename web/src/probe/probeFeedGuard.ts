/**
 * 探针实时数据与轮询协调守卫：
 * 1. 屏蔽卸载、切换认证代次后的慢返回响应（含 await res.json() 之后）；
 * 2. 防止 15 秒轮询与首次加载重叠并发；
 * 3. WebSocket 推送更新快照后，拒绝更早发起的慢 HTTP 快照覆盖新数据。
 */
export interface ProbeFeedToken {
  seq: number
  wsVersion: number
  signal: AbortSignal
}

export function createProbeFeedGuard() {
  let active = true
  let httpSeq = 0
  let wsVersion = 0
  let inflight = false
  let controller: AbortController | null = null

  return {
    isActive(): boolean {
      return active
    },
    isInflight(): boolean {
      return inflight
    },
    /** 发起一次 HTTP 快照拉取；若已停用或仍有在途请求则返回 null（防止重叠轮询）。 */
    beginHttpFetch(): ProbeFeedToken | null {
      if (!active || inflight) return null
      inflight = true
      httpSeq += 1
      controller = new AbortController()
      return { seq: httpSeq, wsVersion, signal: controller.signal }
    },
    finishHttpFetch(token: ProbeFeedToken): void {
      if (token.seq === httpSeq) {
        inflight = false
        controller = null
      }
    },
    /** 在 await fetch() 与 await res.json() 之后调用，确认该响应仍可写入界面。 */
    canApplyHttpSnapshot(token: ProbeFeedToken): boolean {
      return active && !token.signal.aborted && token.seq === httpSeq && token.wsVersion === wsVersion
    },
    /** 认证状态读取只需确认当前会话代次仍有效且未取消。 */
    canApplyAuthStatus(signal?: AbortSignal): boolean {
      return active && !signal?.aborted
    },
    /** 收到更新的 WebSocket 帧时递增版本，使更早发起的在途 HTTP 快照失效。 */
    markWebSocketSnapshot(): boolean {
      if (!active) return false
      wsVersion += 1
      return true
    },
    /** 卸载或认证代次切换时停用并中止所有在途请求。 */
    dispose(): void {
      active = false
      inflight = false
      httpSeq += 1
      wsVersion += 1
      controller?.abort()
      controller = null
    },
  }
}
