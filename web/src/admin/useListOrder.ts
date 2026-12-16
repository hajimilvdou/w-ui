import { tr } from '../shared/language.ts'
import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { apiFetch } from '@shared/format'
import { readSwrCache, writeSwrCache } from '@shared/swrCache'
import type { ToastFn } from './types'
import { applyListMove } from './listOrder'

/** 服务器和测点共用的相邻移动操作，同一列表只允许一次保存。 */
export function useListOrder<T>(
  url: string,
  items: T[],
  setItems: Dispatch<SetStateAction<T[]>>,
  getId: (item: T) => number,
  reload: () => Promise<void>,
  notify: ToastFn,
  success?: string,
) {
  const [saving, setSaving] = useState(false)
  const active = useRef<AbortController | null>(null)

  useEffect(() => () => active.current?.abort(), [])

  const move = async (index: number, delta: -1 | 1) => {
    const dest = index + delta
    if (active.current || index < 0 || index >= items.length || dest < 0 || dest >= items.length) return
    const ctrl = new AbortController()
    active.current = ctrl
    setSaving(true)
    const before = getId(items[Math.min(index, dest)])
    const after = getId(items[Math.max(index, dest)])
    const next = applyListMove(items, before, after, getId)
    setItems(next)
    let saved = false
    try {
      const reply = await apiFetch<{ ok: boolean }>(`${url}/reorder`, {
        method: 'POST',
        signal: ctrl.signal,
        body: JSON.stringify({ ids: next.map(getId), previous_ids: items.map(getId) }),
      })
      if (reply?.ok !== true) throw new Error(tr('未收到排序保存确认，请刷新核对', 'Save not confirmed. Refresh to check the order.'))
      saved = true
      if (!ctrl.signal.aborted && success) notify(success)
    } catch (err: unknown) {
      if (!ctrl.signal.aborted) {
        notify(err instanceof Error ? err.message : tr('保存排序失败', 'Could not save the order'), 'err')
      }
    } finally {
      // --- 只替换当前列表的旧读取，避免中断同页其他设置的加载 ---
      if (!ctrl.signal.aborted) {
        const cached = readSwrCache<T[]>(url)
        if (Array.isArray(cached)) {
          const fallback = saved ? applyListMove(cached, before, after, getId) : cached
          setItems(writeSwrCache(url, fallback))
        } else {
          // --- 缓存已清空时只调整当前两行，失败则撤销之前的交换 ---
          setItems(rows => saved
            ? applyListMove(rows, before, after, getId)
            : applyListMove(rows, after, before, getId))
        }
        try {
          await reload()
        } catch (err: unknown) {
          if (!ctrl.signal.aborted) notify(err instanceof Error ? err.message : tr('刷新列表失败', 'Could not refresh the list'), 'err')
        }
      }
      active.current = null
      if (!ctrl.signal.aborted) setSaving(false)
    }
  }
  return { move, saving }
}
