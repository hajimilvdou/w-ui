import { apiFetch } from './format'

interface CacheEntry<T = any> {
  data: T
  ts: number
}

const MAX_CACHE_ENTRIES = 200
const cacheStore = new Map<string, CacheEntry>()
const inflightRequests = new Map<string, Promise<any>>()

let cacheEpoch = 0
let globalClearEpoch = 0
const prefixClearEpochs = new Map<string, number>()

function normalizeKey(url: string): string {
  return url.startsWith('./') || url.startsWith('/') ? url : `./${url}`
}

function isInvalidatedSince(key: string, startEpoch: number): boolean {
  if (globalClearEpoch > startEpoch) return true
  for (const [prefix, ep] of prefixClearEpochs) {
    if (ep > startEpoch && key.startsWith(prefix)) return true
  }
  return false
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

/** Writes fresh or optimistically updated data into the SWR memory cache with bounded size. */
export function writeSwrCache<T>(url: string, data: T): T {
  const key = normalizeKey(url)
  if (cacheStore.has(key)) {
    cacheStore.delete(key)
  }
  cacheStore.set(key, { data, ts: Date.now() })
  while (cacheStore.size > MAX_CACHE_ENTRIES) {
    const oldest = cacheStore.keys().next().value
    if (oldest === undefined) break
    cacheStore.delete(oldest)
  }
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

  const startEpoch = ++cacheEpoch
  const promise = apiFetch<T>(key, init)
    .then((res) => {
      if (!isInvalidatedSince(key, startEpoch)) {
        writeSwrCache(key, res)
      }
      return res
    })
    .finally(() => {
      if (!hasCustomSignal && inflightRequests.get(key) === promise) {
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
  const ep = ++cacheEpoch
  if (!prefixes || prefixes.length === 0) {
    globalClearEpoch = ep
    prefixClearEpochs.clear()
    cacheStore.clear()
    inflightRequests.clear()
    return
  }
  const normPrefixes = prefixes.map(normalizeKey)
  for (const p of normPrefixes) {
    prefixClearEpochs.set(p, ep)
  }
  if (prefixClearEpochs.size > 64) {
    const oldest = prefixClearEpochs.keys().next().value
    if (oldest !== undefined) prefixClearEpochs.delete(oldest)
  }
  for (const key of Array.from(cacheStore.keys())) {
    if (normPrefixes.some((p) => key.startsWith(p))) {
      cacheStore.delete(key)
    }
  }
  for (const key of Array.from(inflightRequests.keys())) {
    if (normPrefixes.some((p) => key.startsWith(p))) {
      inflightRequests.delete(key)
    }
  }
}

// Automatically flush in-memory admin/user cache whenever session becomes unauthorized.
if (typeof window !== 'undefined') {
  window.addEventListener('wui:unauthorized', () => {
    clearSwrCache()
  })
}
