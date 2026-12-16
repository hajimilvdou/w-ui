import { tr } from '../../shared/language.ts'
export interface TcpFitTask {
  task_id?: string
  status: 'idle' | 'running' | 'done' | 'error' | 'canceled'
  stage?: string
  error?: string
  summary?: string
}

/** 只跟踪同一任务的进度，切换任务时同步新状态并跳过旧任务的完成提示。 */
export function pollTcpFitTask<T extends TcpFitTask>(
  id: string,
  load: (signal: AbortSignal) => Promise<T>,
  receive: (next: T, finished: boolean) => void,
  delay = 1200,
) {
  const controller = new AbortController()
  const { signal } = controller
  const poll = async () => {
    let next: T
    try {
      next = await load(signal)
      if (!next || !['idle', 'running', 'done', 'error', 'canceled'].includes(next.status)
        || (next.status !== 'idle' && !next.task_id)) throw new Error(tr('任务状态不完整', 'Incomplete task status'))
    } catch {
      if (!signal.aborted) timer = setTimeout(poll, delay)
      return
    }
    if (signal.aborted) return
    const same = next.task_id === id
    receive(next, same && next.status !== 'running' && next.status !== 'idle')
    if (!signal.aborted && same && next.status === 'running') timer = setTimeout(poll, delay)
  }
  let timer = setTimeout(poll, delay)
  return () => {
    controller.abort()
    clearTimeout(timer)
  }
}
