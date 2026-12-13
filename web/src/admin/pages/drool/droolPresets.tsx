import React from 'react'
import { Cloud, Gauge, GitFork, Shield, ShieldCheck, Sparkles, Users, Zap } from 'lucide-react'

export type WizardStage = 0 | 1 | 2 | 3 | 4
export type ProtoKey = 'vless' | 'anytls' | 'hysteria2' | 'trojan' | 'vmess' | 'ss2022' | 'socks5' | 'http'
export type PresetID = 'quick_vless' | 'hy2_boost' | 'anytls_modern' | 'multi_share' | 'chain_relay' | 'cf_cdn_rescue' | 'custom' | 'tcpfit' | 'brutal'
export type ClientLinkKind = 'auto' | 'clash' | 'surge' | 'singbox' | 'base64'

export interface PreflightResp {
  node: {
    id: number
    name: string
    region_code: string
    public_host: string
    public_ipv4: string
    public_ipv6: string
    has_ipv4: boolean
    has_ipv6: boolean
    is_standalone: boolean
    online: boolean
    monthly_quota_bytes: number
    quota_reset_day: number
  }
  env: {
    bbr_control: string
    bbr_enabled: boolean
    default_qdisc: string
    rmem_max_bytes: number
    wmem_max_bytes: number
    udp_ready: boolean
    is_root: boolean
    has_ufw: boolean
    ufw_active?: boolean
    ufw_allowed_tcp?: Array<{ start: number; end: number }>
    ufw_allowed_udp?: Array<{ start: number; end: number }>
    has_firewalld?: boolean
    firewalld_active?: boolean
    firewalld_allowed_tcp?: Array<{ start: number; end: number }>
    firewalld_allowed_udp?: Array<{ start: number; end: number }>
    firewall_backend?: string
    firewall_active?: boolean
    has_nft: boolean
    has_iptables: boolean
    listening_tcp: number[]
    listening_udp: number[]
    port_443_in_use: boolean
  }
  env_checked: boolean
  db_used_ports: number[]
  db_listeners?: { tcp: number[]; udp: number[] }
  suggested_ports: number[]
  suggested_port_map: Record<string, number>
  ufw_port_allowed?: Record<string, boolean>
  sni_candidates: Array<{
    domain: string
    resolved_ip?: string
    reachable: boolean
    tls13: boolean
    h2: boolean
    cert_chain_bytes: number
    rtt_ms: number
    is_cloudflare: boolean
    recommended: boolean
    warning?: string
  }>
  recommended_sni: string
}

export interface CheckGateResult {
  passed: boolean
  status: 'pass' | 'warn' | 'fail'
  message: string
  detail?: any
}

export interface ExecStep {
  id: string
  label: string
  status: 'pending' | 'running' | 'done' | 'error'
  detail?: string
  error?: string
}

export interface BatchUserResult {
  id: number
  username: string
  nickname: string
  password: string
  uuid: string
  sub_token: string
  sub_url: string
  clash_url: string
  surge_url: string
  singbox_url: string
  base64_url: string
  user_portal_url: string
  expire_at: string | null
}

export const DEFAULT_ANYTLS_PADDING = `stop=8
0=30-30
1=100-400
2=400-500,c,500-1000,c,500-1000,c,500-1000,c,500-1000
3=9-9,500-1000
4=500-1000
5=500-1000
6=500-1000
7=500-1000`

export const CF_HTTPS_PORTS = [8443, 2053, 2083, 2087, 2096]

export const PRESETS: Array<{
  id: Exclude<PresetID, 'custom' | 'tcpfit' | 'brutal'>
  title: string
  badge: string
  badgeClass: string
  subtitle: string
  defaults: string[]
  catPitch: string
  icon: React.ReactNode
}> = [
  {
    id: 'quick_vless',
    title: '最简极速直出（VLESS）',
    badge: '90% 新手首选',
    badgeClass: 'm-teal-pill',
    subtitle: '免域名、免证书、自动挑最快安全伪装域名，3 步直出可用订阅。',
    defaults: ['VLESS-Vision-REALITY', '自动防 CF 安全 SNI', '1 个自用账号', 'MetaCubeX 分流'],
    catPitch: '最省心的王牌方案！不用买域名也不用懂参数，我自动测速挑最快的安全伪装目标，点几下直接拿订阅！',
    icon: <Zap className="w-4 h-4" />,
  },
  {
    id: 'hy2_boost',
    title: '弱网 / 晚高峰加速（Hysteria2）',
    badge: '高丢包救星',
    badgeClass: 'm-amber-pill',
    subtitle: '跨网丢包、晚高峰卡顿必备，引导放行 UDP 与一键 BBR 调优。',
    defaults: ['Hysteria2 QUIC', '自动 5 年自签证书', 'Salamander 混淆', '云防火墙 UDP 检查门'],
    catPitch: '晚高峰看 4K 卡成 PPT？用 Hysteria2 走 UDP 暴力拉满带宽！需要去云厂商放行 UDP 的地方我一步步盯着你检查～',
    icon: <Gauge className="w-4 h-4" />,
  },
  {
    id: 'anytls_modern',
    title: '新代抗检测（AnyTLS）',
    badge: '全端兼容含 Surge',
    badgeClass: 'm-violet-pill',
    subtitle: '内置官方 sing-anytls 抗深度指纹，Clash / Surge / sing-box / 小火箭通吃。',
    defaults: ['AnyTLS 默认 Padding', '自动 TLS 证书', 'Surge & Mihomo 原生', '免域名直出'],
    catPitch: '想用最新一代抗 TLS-in-TLS 检测协议，而且还要同时给 Clash 和 Surge 用？选 AnyTLS 就对了！',
    icon: <Shield className="w-4 h-4" />,
  },
  {
    id: 'multi_share',
    title: '多人合租 / 亲友发车',
    badge: '批量直出 N 份订阅',
    badgeClass: 'm-rose-pill',
    subtitle: '设定每人流量、限速、设备 IP 数与连接数，填人数 N 一键全开完。',
    defaults: ['VLESS + AnyTLS 双协议', '每人 100GB / 100M', '限 2 台设备防分享', '批量 CSV / TXT 导出'],
    catPitch: '给亲友或小团队开独立账号？设置好每人配额、限速和防分享 IP 上限，填个人数 N，我一口气生成全员清单！',
    icon: <Users className="w-4 h-4" />,
  },
  {
    id: 'chain_relay',
    title: '两机中转 / 接家宽住宅 IP',
    badge: '流媒体 / AI 解锁',
    badgeClass: 'm-teal-pill',
    subtitle: '串接第 2 台落地 VPS 或粘贴外部 SOCKS5 / HTTP 家宽链接，合成为单节点。',
    defaults: ['服务端隐形两跳合成', '支持接入新 VPS', '支持粘贴 socks5://', '客户端只见 1 个节点'],
    catPitch: '想借干净落地机或住宅 IP 解锁流媒体和 AI？选一台落地机或者粘贴家宽代理链接，我自动帮你合二为一！',
    icon: <GitFork className="w-4 h-4" />,
  },
  {
    id: 'cf_cdn_rescue',
    title: '被墙 IP 套 CF CDN 救活',
    badge: '救活阻断 VPS',
    badgeClass: 'm-amber-pill',
    subtitle: 'VPS 的 IPv4 被阻断？手把手引导套上 Cloudflare 橙云并自动检测 DNS。',
    defaults: ['VMess + WS + TLS', 'CF 兼容端口 8443', '橙云配置指引', '实时 DNS 检查门'],
    catPitch: 'IP 被墙先别急着扔机器！按我给的 3 步套上 Cloudflare 小黄云，回来点一下检查 DNS，马上让它原地复活！',
    icon: <Cloud className="w-4 h-4" />,
  },
]

export const PRIMARY_PROTOS: Array<{ id: ProtoKey; name: string; tag: string; desc: string }> = [
  { id: 'vless', name: 'VLESS-REALITY', tag: '最稳免域名', desc: '首选主力协议，自动防 CF 偷流量 + X25519 密钥' },
  { id: 'anytls', name: 'AnyTLS', tag: '抗特征·支持 Surge', desc: '内置 sing-anytls + 自动 Padding，Clash / Surge / sing-box 全兼容' },
  { id: 'hysteria2', name: 'Hysteria2', tag: '弱网 UDP 加速', desc: '抗丢包 QUIC 协议，支持 Salamander 混淆与端口跳跃' },
]

export const EXTRA_PROTOS: Array<{ id: ProtoKey; name: string; tag: string; desc: string }> = [
  { id: 'trojan', name: 'Trojan', tag: '老牌全端兼容', desc: '标准 TLS 伪装，几乎所有客户端（含 Surge）通用' },
  { id: 'vmess', name: 'VMess (WS+TLS)', tag: '套 CF 救活专用', desc: '搭配 WebSocket + TLS 过 Cloudflare CDN 极稳' },
  { id: 'ss2022', name: 'Shadowsocks', tag: '轻量极速', desc: '支持 SS2022-BLAKE3 与经典 AEAD (aes-256-gcm)' },
  { id: 'socks5', name: 'SOCKS5 直连', tag: '指纹浏览器 / TG', desc: '独立账号密码直连，不加密适合配合工具软件' },
  { id: 'http', name: 'HTTP 代理', tag: '工具直连', desc: '标准 HTTP 认证代理入站' },
]

export function randomAlphaNum(len = 14): string {
  const chars = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789'
  const buf = new Uint8Array(len)
  window.crypto.getRandomValues(buf)
  return Array.from(buf, (b) => chars[b % chars.length]).join('')
}

export function encodeBase64UTF8(str: string): string {
  try {
    const bytes = new TextEncoder().encode(str)
    let bin = ''
    bytes.forEach((b) => (bin += String.fromCharCode(b)))
    return btoa(bin)
  } catch {
    return btoa(str)
  }
}

export function parseExternalProxyURI(raw: string): {
  type: 'node_to_socks5' | 'node_to_http'
  host: string
  port: number
  username: string
  password: string
} | null {
  const s = raw.trim()
  if (!s) return null
  try {
    const normalized = s.includes('://') ? s : `socks5://${s}`
    const u = new URL(normalized)
    const scheme = u.protocol.replace(':', '').toLowerCase()
    const type: 'node_to_socks5' | 'node_to_http' =
      scheme.startsWith('http') ? 'node_to_http' : 'node_to_socks5'
    const port = Number(u.port) || (type === 'node_to_http' ? 8080 : 1080)
    if (!u.hostname || port <= 0 || port > 65535) return null
    return {
      type,
      host: u.hostname,
      port,
      username: decodeURIComponent(u.username || ''),
      password: decodeURIComponent(u.password || ''),
    }
  } catch {
    return null
  }
}

export function makeUniqueName(base: string, existingNames: string[]): string {
  const clean = base.trim() || 'W-UI'
  const set = new Set(existingNames.map((n) => n.trim().toLowerCase()))
  if (!set.has(clean.toLowerCase())) return clean
  for (let i = 2; i <= 99; i++) {
    const cand = `${clean} #${i}`
    if (!set.has(cand.toLowerCase())) return cand
  }
  return `${clean}-${Date.now().toString(36)}`
}

