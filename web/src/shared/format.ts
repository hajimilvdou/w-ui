import { english, tr } from './language.ts'
export function formatBytes(bytes: number | undefined | null): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  const fixed = val >= 100 || idx === 0 ? 0 : val >= 10 ? 1 : 2
  return `${val.toFixed(fixed)} ${units[idx]}`
}

/** 套餐计费方式，与网卡进出流量的统计口径分开。 */
export function calcModeShort(mode?: string): string {
  if (mode === 'double_2x') return tr('双向×2', 'Both directions ×2')
  if (mode === 'down_only') return tr('仅下行', 'Download only')
  if (mode === 'up_only') return tr('仅上行', 'Upload only')
  return tr('双向', 'Both directions')
}

/** 限速以整数 Kbps 下发，展示 Mbps 时保留原始精度。 */
export function formatLimitSpeed(kbps: number, prefix = ''): string {
  if (!kbps || kbps <= 0) return tr('不限速', 'No speed limit')
  return prefix + (kbps >= 1000 ? `${kbps / 1000} Mbps` : `${kbps} Kbps`)
}

/** 节点独立执行并发与 IP 规则，不能用在线节点合计数计算使用比例。 */
export function formatNodeLimits(policy: { max_connections: number; max_online_ips: number; over_limit_action?: string }): string {
  const { max_connections: connections, max_online_ips: ips } = policy
  if (!connections && !ips) return tr('连接数和 IP 数不限', 'Unlimited connections and IPs')
  const limits = [connections && tr('{0} 个连接', '{0} connections', connections), ips && tr('{0} 个 IP', '{0} IPs', ips)].filter(Boolean).join(' · ')
  return policy.over_limit_action === 'warn_only' ? tr('每节点参考值 {0}（允许超限）', 'Target per node {0} (can be exceeded)', limits) : tr('每节点上限 {0}', 'Limit per node {0}', limits)
}

export function formatSpeed(bps: number | undefined | null): string {
  if (bps == null || !Number.isFinite(bps) || bps <= 0) return '0 B/s'
  const units = ['B/s', 'KB/s', 'MB/s', 'GB/s']
  let val = bps
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  const fixed = val >= 100 || idx === 0 ? 0 : val >= 10 ? 1 : 2
  return `${val.toFixed(fixed)} ${units[idx]}`
}

export function formatShortDate(iso: string | null | undefined): string {
  if (!iso) return tr('长期', 'No expiry')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '—'
  const diffMs = d.getTime() - Date.now()
  if (diffMs <= 0) return tr('已过期', 'Expired')
  const days = Math.ceil(diffMs / 86400000)
  return tr('{0}-{1}-{2} (剩 {3} 天)', '{0}-{1}-{2} ({3} days left)', d.getFullYear(), String(d.getMonth() + 1).padStart(2, '0'), String(d.getDate()).padStart(2, '0'), days)
}

export function formatEntryExitLabel(mode: string | undefined): string {
  switch (mode) {
    case 'ipv4_only':
      return tr('仅 IPv4', 'IPv4 only')
    case 'ipv6_only':
      return tr('仅 IPv6', 'IPv6 only')
    case 'dual_prefer_v6':
      return tr('双栈·优先 V6', 'Dual stack · Prefer IPv6')
    default:
      return tr('双栈·优先 V4', 'Dual stack · Prefer IPv4')
  }
}

/** 原生复制失败后，仅为仍有效的操作尝试兼容模式。 */
export async function copyToClipboard(text: string, isCurrent?: () => boolean): Promise<boolean> {
  if (!text) return false
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function' && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // --- 权限被拒或普通 HTTP 环境可使用下方兼容路径 ---
  }
  if (isCurrent && !isCurrent()) return false
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.top = '-9999px'
    ta.style.left = '-9999px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    try {
      ta.focus()
      ta.select()
      return document.execCommand('copy')
    } finally {
      ta.value = ''
      ta.remove()
    }
  } catch {
    return false
  }
}

/** 返回是否已发起下载，浏览器最终保存结果不可见。 */
export function downloadBlob(content: string | Blob, filename: string, mime = 'text/plain;charset=utf-8'): boolean {
  let url: string | undefined
  try {
    const blob = content instanceof Blob ? content : new Blob([content], { type: mime })
    const a = document.createElement('a')
    url = URL.createObjectURL(blob)
    a.href = url
    a.download = filename
    a.style.display = 'none'
    document.body.appendChild(a)
    try {
      a.click()
    } finally {
      a.remove()
    }
    // --- 给浏览器留出读取文件的时间 ---
    window.setTimeout(URL.revokeObjectURL.bind(URL, url), 1500)
    return true
  } catch {
    if (url) URL.revokeObjectURL(url)
    return false
  }
}

export class ApiHTTPError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiHTTPError'
    this.status = status
  }
}

export function isMasterRestartDisconnect(err: unknown): boolean {
  if (err instanceof ApiHTTPError) {
    return err.status === 502 || err.status === 503 || err.status === 504
  }
  return err instanceof TypeError || err instanceof SyntaxError
}

export async function apiFetch<T = any>(
  path: string,
  init?: RequestInit,
  isCurrent?: () => boolean,
): Promise<T> {
  // Always resolve relative to the current mount prefix (e.g. ./api/...) so hot admin/user path rotation works seamlessly!
  const url = path.startsWith('./') || path.startsWith('/') ? path : `./${path}`
  const resp = await fetch(url, {
    credentials: 'same-origin',
    ...init,
    headers: {
      ...(init?.body instanceof FormData ? {} : { 'Content-Type': 'application/json' }),
      ...(init?.headers || {}),
    },
  })
  if (!resp.ok) {
    if (
      resp.status === 401 &&
      !url.includes('/api/auth/') &&
      typeof window !== 'undefined' &&
      !init?.signal?.aborted &&
      (isCurrent?.() ?? true)
    ) {
      window.dispatchEvent(new CustomEvent('wui:unauthorized'))
    }
    let msg = `HTTP ${resp.status}`
    try {
      const errBody = await resp.json()
      if (errBody?.error) msg = errBody.error
    } catch {
      // ignore
    }
    if (english && /\p{Script=Han}/u.test(msg)) {
      const { errorMessage } = await import('./apiErrors.ts')
      msg = errorMessage(msg)
    }
    throw new ApiHTTPError(resp.status, msg)
  }
  const ct = resp.headers.get('content-type') || ''
  if (ct.includes('application/octet-stream')) return (await resp.blob()) as T
  if (ct.includes('application/json')) {
    return resp.json()
  }
  return (await resp.text()) as unknown as T
}
