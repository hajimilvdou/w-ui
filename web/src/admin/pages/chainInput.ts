import { tr } from '../../shared/language.ts'
export type ExternalChainType = 'node_to_http' | 'node_to_socks5'

export const chainInputHint = tr('请填写 HTTP 或 SOCKS5 地址，例如 example.invalid:1080。不支持 HTTPS、路径或查询参数。', 'Enter an HTTP or SOCKS5 address, e.g. example.invalid:1080. HTTPS, paths and query parameters aren\'t supported.')

/** 沿用面板的缺省端口，仅当输入未提供端口时使用。 */
export function defaultChainPort(type: ExternalChainType) {
  return type === 'node_to_http' ? 8080 : 1080
}

/** 端口按十进制整数处理，拒绝空值、指数和越界值。 */
export function chainPort(raw: string) {
  const value = Number(raw)
  return /^\d+$/.test(raw) && value > 0 && value <= 65535 ? value : null
}

/** 地址栏接受独立域名、IPv4 和 IPv6，方括号仅用于分隔 IPv6 和端口。 */
export function chainHost(raw: string) {
  const host = raw.trim()
  if (!host || /[\s/@?#\\%\u0000-\u001f\u007f]/.test(host)) return null
  if (!host.includes(':')) return /^[\p{L}\p{N}_.-]+$/u.test(host) && !host.includes('..') && !host.startsWith('.') ? host : null
  try {
    const address = host.startsWith('[') ? host : '[' + host + ']'
    if (!address.endsWith(']')) return null
    return new URL('socks5://' + address).hostname.slice(1, -1)
  } catch {
    return null
  }
}

/** 手工粘贴与向导共用解析，不把不支持的协议改成明文代理。 */
export function parseExternalProxyURI(raw: string, fallback?: ExternalChainType) {
  const text = raw.trim()
  if (!text || /\p{Cc}/u.test(text)) return null
  const prefix = /^([a-z][a-z\d+.-]*):\/\//i.exec(text)
  const scheme = prefix?.[1].toLowerCase()
  if (scheme && !['http', 'socks', 'socks5'].includes(scheme)) return null
  const type: ExternalChainType = !scheme ? fallback ?? 'node_to_socks5' : scheme === 'http' ? 'node_to_http' : 'node_to_socks5'

  // --- 紧凑格式不做百分号解码，密码中的冒号按原文保留 ---
  if (!prefix) {
    const parts = /^(\[[^\]]+\]|[^:]+):(\d+)(?::([^:]*):(.*)|\s*)$/.exec(raw.trimStart().replace(/[\r\n]+$/, ''))
    if (parts) {
      if (!text.startsWith('[') && parts[3] !== undefined && chainHost(text)) return null
      const host = chainHost(parts[1])
      const port = chainPort(parts[2])
      if (!host || !port) return null
      return { type, host, port, username: parts[3] ?? '', password: parts[4] ?? '' }
    }
    // --- 向导允许只填主机，快捷粘贴要求带端口，避免把半截输入当成新地址 ---
    if (!text.includes('@') && (fallback || (text.includes(':') && !text.startsWith('[')))) return null
  }

  // --- 分离协议后用无默认端口的 URL 解析，避免浏览器把显式 HTTP 80 折叠为空 ---
  const authority = text.slice(prefix?.[0].length ?? 0).split('#', 1)[0].replace(/\/$/, '')
  if (!authority || /[/?#\\\s]/.test(authority) || authority.endsWith(':')) return null
  try {
    const url = new URL('socks5://' + authority)
    const host = chainHost(decodeURIComponent(url.hostname))
    const port = url.port ? chainPort(url.port) : defaultChainPort(type)
    const username = decodeURIComponent(url.username)
    const password = decodeURIComponent(url.password)
    if (!host || !port || /\p{Cc}/u.test(username + password)) return null
    return { type, host, port, username, password }
  } catch {
    return null
  }
}
