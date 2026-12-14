import { useLayoutEffect, useRef } from 'react'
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
