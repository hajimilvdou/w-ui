import { useEffect, useRef, useState } from 'react'
import { apiFetch } from '@shared/format'
import { readSwrCache, writeSwrCache } from '@shared/swrCache'
import type { ToastFn } from './types'

/** 服务器和测点共用的相邻移动操作，同一列表只允许一次保存。 */
export function useListOrder<T>(
  url: string,
  items: T[],
  setItems: (items: T[]) => void,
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
    const next = [...items]
    next[index] = items[dest]
    next[dest] = items[index]
    setItems(next)
    let saved = false
    try {
      await apiFetch(`${url}/reorder`, {
        method: 'POST',
        signal: ctrl.signal,
        body: JSON.stringify({ ids: next.map(getId), previous_ids: items.map(getId) }),
      })
      saved = true
      if (!ctrl.signal.aborted && success) notify(success)
    } catch (err: unknown) {
      if (!ctrl.signal.aborted) {
        notify(err instanceof Error ? err.message : '保存排序失败', 'err')
      }
    } finally {
      // --- 只替换当前列表的旧读取，避免中断同页其他设置的加载 ---
      if (!ctrl.signal.aborted) {
        const cached = readSwrCache<T[]>(url)
        const fallback = saved ? next : cached ?? items
        if (cached) writeSwrCache(url, fallback)
        setItems(fallback)
        try {
          await reload()
        } catch (err: unknown) {
          if (!ctrl.signal.aborted) notify(err instanceof Error ? err.message : '刷新列表失败', 'err')
        }
      }
      active.current = null
      if (!ctrl.signal.aborted) setSaving(false)
    }
  }
  return { move, saving }
}
