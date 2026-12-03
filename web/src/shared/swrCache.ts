import { apiFetch } from './format'

interface CacheEntry<T = any> {
  data: T
  ts: number
}

const cacheStore = new Map<string, CacheEntry>()
const inflightRequests = new Map<string, Promise<any>>()

function normalizeKey(url: string): string {
  return url.startsWith('./') || url.startsWith('/') ? url : `./${url}`
}

/** Synchronously reads the last cached value for a GET endpoint (for zero-flash useState init). */
export function readSwrCache<T>(url: string): T | undefined {
  const entry = cacheStore.get(normalizeKey(url))
  return entry ? (entry.data as T) : undefined
}

/** Synchronously checks whether a GET endpoint already has a cached payload in memory. */
export function hasSwrCache(url: string): boolean {
  return cacheStore.has(normalizeKey(url))
}

/** Writes fresh or optimistically updated data into the SWR memory cache. */
export function writeSwrCache<T>(url: string, data: T): T {
  cacheStore.set(normalizeKey(url), { data, ts: Date.now() })
  return data
}

/**
 * Fetches a GET endpoint with in-flight deduplication and updates the SWR cache on completion.
 * Passing an AbortSignal bypasses shared deduplication so caller-owned cancellation stays isolated.
 */
export function fetchSwr<T>(url: string, init?: RequestInit): Promise<T> {
  const key = normalizeKey(url)
  const hasCustomSignal = Boolean(init?.signal)

  if (!hasCustomSignal) {
    const existing = inflightRequests.get(key)
    if (existing) {
      return existing as Promise<T>
    }
  }

  const promise = apiFetch<T>(key, init)
    .then((res) => {
      writeSwrCache(key, res)
      return res
    })
    .finally(() => {
      if (!hasCustomSignal) {
        inflightRequests.delete(key)
      }
    })

  if (!hasCustomSignal) {
    inflightRequests.set(key, promise)
  }
  return promise
}

/**
 * Quietly warms the SWR cache for a list of GET URLs (e.g. on nav hover/focus).
 * Skips URLs that were refreshed within `freshMs` (default 5s) or are already in flight.
 */
export function prefetchSwr(urls: string[], freshMs = 5000): void {
  const now = Date.now()
  for (const raw of urls) {
    const key = normalizeKey(raw)
    const entry = cacheStore.get(key)
    if (entry && now - entry.ts < freshMs) continue
    if (inflightRequests.has(key)) continue
    fetchSwr(key).catch(() => {
      // Prefetch errors are silently ignored; actual page mount handles errors if needed.
    })
  }
}

/** Invalidates matching key prefixes, or clears the entire SWR cache when omitted. */
export function clearSwrCache(prefixes?: string[]): void {
  if (!prefixes || prefixes.length === 0) {
    cacheStore.clear()
    inflightRequests.clear()
    return
  }
  const normPrefixes = prefixes.map(normalizeKey)
  for (const key of Array.from(cacheStore.keys())) {
    if (normPrefixes.some((p) => key.startsWith(p))) {
      cacheStore.delete(key)
    }
  }
}

// Automatically flush in-memory admin/user cache whenever session becomes unauthorized.
if (typeof window !== 'undefined') {
  window.addEventListener('wui:unauthorized', () => {
    clearSwrCache()
  })
}
