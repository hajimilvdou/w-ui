import { tr } from './language.ts'
import { apiFetch } from './format.ts'

interface CacheEntry<T = any> {
  data: T
  ts: number
}

const MAX_CACHE_ENTRIES = 200
const cacheStore = new Map<string, CacheEntry>()
const inflightRequests = new Map<string, Promise<any>>()

type CacheRead = { order: number; superseded?: 'write' | 'clear' }
const activeReads = new Map<string, Set<CacheRead>>()
let readOrder = 0

function normalizeKey(url: string): string {
  return url.startsWith('./') || url.startsWith('/') ? url : `./${url}`
}

function supersedeReads(key: string, reason: 'write' | 'clear', before = Infinity): void {
  for (const read of activeReads.get(key) ?? []) {
    if (read.order < before && read.superseded !== 'clear') {
      read.superseded = reason
    }
  }
}

function putValue<T>(key: string, data: T): T {
  cacheStore.delete(key)
  cacheStore.set(key, { data, ts: Date.now() })
  while (cacheStore.size > MAX_CACHE_ENTRIES) {
    const oldest = cacheStore.keys().next().value
    if (oldest === undefined) break
    cacheStore.delete(oldest)
  }
  return data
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
  supersedeReads(key, 'write')
  inflightRequests.delete(key)
  return putValue(key, data)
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

  const read: CacheRead = { order: ++readOrder }
  const reads = activeReads.get(key) ?? new Set<CacheRead>()
  reads.add(read)
  activeReads.set(key, reads)
  const replacement = (): CacheEntry<T> | undefined => {
    if (init?.signal?.aborted || read.superseded === 'clear') {
      throw new DOMException(tr('读取已取消', 'Request canceled'), 'AbortError')
    }
    if (read.superseded === 'write') {
      const current = cacheStore.get(key)
      if (current) return current
      throw new DOMException(tr('读取已被较新数据替代', 'A newer response replaced this data'), 'AbortError')
    }
    return undefined
  }
  const promise = apiFetch<T>(key, init, () => read.superseded === undefined)
    .then(
      (data) => {
        const current = replacement()
        if (current) return current.data
        supersedeReads(key, 'write', read.order)
        return putValue(key, data)
      },
      (err: unknown) => {
        const current = replacement()
        if (current) return current.data
        throw err
      },
    )
    .finally(() => {
      reads.delete(read)
      if (reads.size === 0) activeReads.delete(key)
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
  const matches = prefixes?.map(normalizeKey) ?? []
  const keys = new Set([...cacheStore.keys(), ...inflightRequests.keys(), ...activeReads.keys()])
  for (const key of keys) {
    if (matches.length > 0 && !matches.some((prefix) => key.startsWith(prefix))) continue
    supersedeReads(key, 'clear')
    cacheStore.delete(key)
    inflightRequests.delete(key)
  }
}

// Automatically flush in-memory admin/user cache whenever session becomes unauthorized.
if (typeof window !== 'undefined') {
  window.addEventListener('wui:unauthorized', () => {
    clearSwrCache()
  })
}
