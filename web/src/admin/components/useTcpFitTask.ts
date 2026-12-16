import { tr } from '../../shared/language.ts'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { pollTcpFitTask, type TcpFitTask } from './tcpFitTask'
import type { ToastFn } from '../types'

/** 两个 TCPFit 面板共用任务状态，节点切换时由组件的 key 隔离请求。 */
export function useTcpFitTask<T extends TcpFitTask>(
  send: (action: string, payload: object, signal?: AbortSignal) => Promise<T>,
  notify: ToastFn,
  finished: (state: T) => void,
) {
  const [task, setTask] = useState<T | null>(null)
  const version = useRef(0)
  const active = useRef(true)
  const runningId = useRef<string | undefined>(undefined)

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
      version.current++
    }
  }, [])

  // --- 晚到的节点概览不能覆盖新任务或更新的轮询结果 ---
  const beginRefresh = () => {
    const ticket = ++version.current
    return () => active.current && ticket === version.current
  }

  const update = (next?: T | null) => {
    version.current++
    runningId.current = next?.status === 'running' ? next.task_id : undefined
    setTask(next && next.status !== 'idle' ? next : null)
  }

  useEffect(() => {
    if (task?.status !== 'running' || !task.task_id) return
    return pollTcpFitTask(task.task_id, (signal) => send('tcpfit_task_status', {}, signal), (next, complete) => {
      if (!active.current || runningId.current !== task.task_id) return
      update(next)
      if (!complete) return
      if (next.status === 'done') notify(next.summary || tr('TCPFit 任务已完成', 'TCPFit task completed'))
      if (next.status === 'error') notify(next.error || tr('任务执行失败', 'Task failed'), 'err')
      if (next.status === 'canceled') notify(next.stage || tr('任务已取消', 'Task canceled'))
      finished(next)
    })
  }, [task?.task_id, task?.status])

  const started = (next: T) => {
    if (!active.current) return false
    if (next?.status !== 'running' || !next.task_id) throw new Error(tr('未收到有效的任务编号，请刷新状态', 'No valid task ID received. Refresh the status.'))
    update(next)
    return true
  }

  const cancel = async () => {
    const id = task?.task_id
    if (!id || runningId.current !== id || !active.current) return
    try {
      const reply = await send('tcpfit_task_cancel_by_id', { task_id: id })
      // --- 回执可能比终态更晚到达，状态统一由轮询更新 ---
      if (active.current && runningId.current === id && reply?.task_id === id && reply.status === 'running') {
        notify(reply.stage || tr('已发送取消请求', 'Cancellation requested'))
      }
    } catch (err) {
      if (active.current && runningId.current === id) {
        const message = err instanceof Error ? err.message : tr('取消失败，请刷新状态', 'Could not cancel. Refresh the status.')
        notify(message.includes('unsupported maintenance action') ? tr('请先升级节点，以支持按任务编号取消', 'Update the node to support cancellation by task ID') : message, 'err')
      }
    }
  }

  return { task, update, started, cancel, beginRefresh, active }
}
