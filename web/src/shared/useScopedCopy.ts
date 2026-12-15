import { useLayoutEffect, useRef } from 'react'
import type { ToastFn } from './apiTypes'
import { copyToClipboard } from './format'

/** 更换账号、重置链接或再次复制后，忽略旧操作的回退和提示。 */
export function useScopedCopy(scope?: string) {
  const sequence = useRef(0)
  useLayoutEffect(() => () => {
    sequence.current++
  }, [scope])

  return async (text: string) => {
    const id = ++sequence.current
    const isCurrent = () => sequence.current === id
    const ok = await copyToClipboard(text, isCurrent)
    return isCurrent() ? ok : undefined
  }
}

/** 管理端复制操作共用反馈，账号或链接改变后不再显示旧提示。 */
export function useCopyWithToast(scope: string | undefined, notify: ToastFn) {
  const copy = useScopedCopy(scope)
  return async (text: string, message = '已复制到剪贴板') => {
    const ok = await copy(text)
    if (ok !== undefined) notify(ok ? message : '复制失败，请手动选中复制', ok ? 'ok' : 'err')
  }
}
