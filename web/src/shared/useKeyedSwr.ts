import { useCallback, useEffect, useRef, useState } from 'react'
import { fetchSwr, readSwrCache } from './swrCache'

/** Keys cached and fetched data by target URL, aborting superseded requests on URL switch. */
export function useKeyedSwr<T>(url: string, onError: (err: unknown) => void) {
  const [result, setResult] = useState<{ url: string; data: T }>()
  const [failedURL, setFailedURL] = useState<string>()
  const [loadingURL, setLoadingURL] = useState<string>()
  const active = useRef<AbortController | null>(null)

  const load = useCallback(async (silent = false) => {
    if (!url || (silent && active.current)) return
    active.current?.abort()
    const ctrl = new AbortController()
    active.current = ctrl
    if (!silent) {
      setLoadingURL(url)
      setFailedURL(undefined)
    }
    try {
      const data = await fetchSwr<T>(url, { signal: ctrl.signal })
      if (active.current === ctrl && !ctrl.signal.aborted) {
        setResult({ url, data })
        setFailedURL(undefined)
      }
    } catch (err) {
      if (active.current !== ctrl || ctrl.signal.aborted || (err as { name?: string })?.name === 'AbortError') return
      setFailedURL(url)
      if (!silent) onError(err)
    } finally {
      if (active.current === ctrl) {
        active.current = null
        setLoadingURL(undefined)
      }
    }
  }, [url, onError])

  useEffect(() => {
    void load()
    return () => {
      active.current?.abort()
      active.current = null
    }
  }, [load])

  return {
    data: url ? (result?.url === url ? result.data : readSwrCache<T>(url)) : undefined,
    failed: Boolean(url) && failedURL === url,
    loading: Boolean(url) && loadingURL === url,
    load,
  }
}
