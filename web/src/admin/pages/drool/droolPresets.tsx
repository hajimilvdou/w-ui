import { tr } from '../../../shared/language.ts'
import React from 'react'
import { Cloud, Gauge, GitFork, Shield, ShieldCheck, Sparkles, Users, Zap } from 'lucide-react'
import type { SubscriptionURLs } from '@shared/subscriptionLinks'

export type WizardStage = 0 | 1 | 2 | 3 | 4
export type ProtoKey = 'vless' | 'anytls' | 'hysteria2' | 'trojan' | 'vmess' | 'ss2022' | 'socks5' | 'http'
export type PresetID = 'quick_vless' | 'hy2_boost' | 'anytls_modern' | 'multi_share' | 'chain_relay' | 'cf_cdn_rescue' | 'custom' | 'tcpfit' | 'brutal'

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

export interface BatchUserResult extends SubscriptionURLs {
  id: number
  username: string
  nickname: string
  password: string
  uuid: string
  sub_token: string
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
    title: tr('自己用', 'Personal use'),
    badge: tr('一个账号', 'One account'),
    badgeClass: 'm-teal-pill',
    subtitle: tr('手机和电脑共用一个订阅。选好服务器就能开通，无需准备域名。', 'Use one subscription on your phone and computer. Choose a server to get started without a domain.'),
    defaults: ['VLESS', tr('默认不限流量', 'Unlimited traffic by default'), tr('长期有效', 'No expiry')],
    catPitch: tr('默认创建一个自用账号，开通后可扫码或复制订阅链接。', 'Creates one personal account by default. Scan the QR code or copy the subscription link after setup.'),
    icon: <Zap className="w-4 h-4" />,
  },
  {
    id: 'hy2_boost',
    title: tr('弱网 / 晚高峰加速（Hysteria2）', 'Weak links / peak hours (Hysteria2)'),
    badge: tr('高丢包救星', 'High packet loss'),
    badgeClass: 'm-amber-pill',
    subtitle: tr('跨网丢包、晚高峰卡顿必备，引导放行 UDP 与一键 BBR 调优。', 'For packet loss and peak-hour slowdowns. Includes a UDP port guide and one-click BBR tuning.'),
    defaults: ['Hysteria2 QUIC', tr('自动 5 年自签证书', 'Automatic 5-year self-signed certificate'), tr('Salamander 混淆', 'Salamander obfuscation'), tr('UDP 监听检查', 'UDP listener check')],
    catPitch: tr('晚高峰看 4K 卡成 PPT？用 Hysteria2 走 UDP 暴力拉满带宽！需要去云厂商放行 UDP 的地方我一步步盯着你检查～', '4K video stuttering at peak times? Hysteria2 uses UDP for higher throughput. The guide walks you through checking UDP access with your cloud provider.'),
    icon: <Gauge className="w-4 h-4" />,
  },
  {
    id: 'anytls_modern',
    title: tr('新代抗检测（AnyTLS）', 'New generation (AnyTLS)'),
    badge: tr('全端兼容含 Surge', 'Broad client support, including Surge'),
    badgeClass: 'm-violet-pill',
    subtitle: tr('内置官方 sing-anytls 抗深度指纹，Clash / Surge / sing-box / 小火箭通吃。', 'Built-in sing-anytls supports Clash, Surge, sing-box and Shadowrocket with fingerprint protection.'),
    defaults: [tr('AnyTLS 默认 Padding', 'Default AnyTLS padding'), tr('自动 TLS 证书', 'Automatic TLS certificate'), tr('Surge & Mihomo 原生', 'Native Surge & Mihomo support'), tr('免域名直出', 'No domain needed')],
    catPitch: tr('想用最新一代抗 TLS-in-TLS 检测协议，而且还要同时给 Clash 和 Surge 用？选 AnyTLS 就对了！', 'Choose AnyTLS for TLS-in-TLS fingerprint protection with both Clash and Surge.'),
    icon: <Shield className="w-4 h-4" />,
  },
  {
    id: 'multi_share',
    title: tr('多人使用', 'Group use'),
    badge: tr('每人单独计量', 'Per-user metering'),
    badgeClass: 'm-rose-pill',
    subtitle: tr('先选人数和每人可用的额度，再分别生成订阅。以后可以单独续期或停用。', 'Set the number of users and each user’s quota, then issue separate subscriptions. You can renew or disable individual accounts later.'),
    defaults: ['VLESS + AnyTLS', tr('每人每月 100 GB', '100 GB per user per month'), tr('每人 100 Mbps', '100 Mbps per user'), tr('默认 30 天', '30 days by default')],
    catPitch: tr('默认开通 5 个账号。可以改人数、每人用量、限速和使用期限。', 'Creates 5 accounts by default. Adjust the number, quota, speed and duration.'),
    icon: <Users className="w-4 h-4" />,
  },
  {
    id: 'chain_relay',
    title: tr('两机中转 / 接家宽住宅 IP', 'Two-server relay / residential IP'),
    badge: tr('流媒体 / AI 解锁', 'Streaming / AI access'),
    badgeClass: 'm-teal-pill',
    subtitle: tr('串接第 2 台落地 VPS 或粘贴外部 SOCKS5 / HTTP 家宽链接，合成为单节点。', 'Connect a second VPS or paste a residential SOCKS5 / HTTP link to create one combined node.'),
    defaults: [tr('服务端隐形两跳合成', 'Two hops handled on the server'), tr('支持接入新 VPS', 'Connect a new VPS'), tr('支持粘贴 socks5://', 'Paste a socks5:// link'), tr('客户端只见 1 个节点', 'Clients see one node')],
    catPitch: tr('想借干净落地机或住宅 IP 解锁流媒体和 AI？选一台落地机或者粘贴家宽代理链接，我自动帮你合二为一！', 'For streaming and AI access, select an exit server or paste a residential proxy link to combine both hops.'),
    icon: <GitFork className="w-4 h-4" />,
  },
  {
    id: 'cf_cdn_rescue',
    title: tr('被墙 IP 套 CF CDN 救活', 'Cloudflare CDN for blocked IPs'),
    badge: tr('救活阻断 VPS', 'Recover a blocked VPS'),
    badgeClass: 'm-amber-pill',
    subtitle: tr('VPS 的 IPv4 被阻断？手把手引导套上 Cloudflare 橙云并自动检测 DNS。', 'VPS IPv4 blocked? Set up the Cloudflare proxy with a walkthrough and automatic DNS checks.'),
    defaults: ['VMess + WS + TLS', tr('CF 兼容端口 8443', 'Cloudflare-compatible port 8443'), tr('橙云配置指引', 'Cloudflare proxy setup'), tr('自动检查 DNS 与证书', 'Automatic DNS and certificate checks')],
    catPitch: tr('IP 被墙先别急着扔机器！按我给的 3 步套上 Cloudflare 小黄云，回来点一下检查 DNS，马上让它原地复活！', 'If the IP is blocked, follow the three steps to set up Cloudflare, then return here to check DNS.'),
    icon: <Cloud className="w-4 h-4" />,
  },
]

export const PRIMARY_PROTOS: Array<{ id: ProtoKey; name: string; tag: string; desc: string }> = [
  { id: 'vless', name: 'VLESS-REALITY', tag: tr('最稳免域名', 'Reliable, no domain needed'), desc: tr('首选主力协议，自动防 CF 偷流量 + X25519 密钥', 'Recommended protocol with automatic Cloudflare traffic protection and X25519 keys') },
  { id: 'anytls', name: 'AnyTLS', tag: tr('抗特征·支持 Surge', 'Fingerprint protection · Surge support'), desc: tr('内置 sing-anytls + 自动 Padding，Clash / Surge / sing-box 全兼容', 'Built-in sing-anytls with automatic padding for Clash, Surge and sing-box') },
  { id: 'hysteria2', name: 'Hysteria2', tag: tr('弱网 UDP 加速', 'UDP acceleration on weak links'), desc: tr('抗丢包 QUIC 协议，支持 Salamander 混淆与端口跳跃', 'Loss-tolerant QUIC with Salamander obfuscation and port hopping') },
]

export const EXTRA_PROTOS: Array<{ id: ProtoKey; name: string; tag: string; desc: string }> = [
  { id: 'trojan', name: 'Trojan', tag: tr('老牌全端兼容', 'Established, broad support'), desc: tr('标准 TLS 伪装，几乎所有客户端（含 Surge）通用', 'Standard TLS camouflage works in most clients, including Surge') },
  { id: 'vmess', name: 'VMess (WS+TLS)', tag: tr('套 CF 救活专用', 'For Cloudflare recovery'), desc: tr('搭配 WebSocket + TLS 过 Cloudflare CDN 极稳', 'WebSocket + TLS over Cloudflare CDN') },
  { id: 'ss2022', name: 'Shadowsocks', tag: tr('轻量极速', 'Fast and lightweight'), desc: tr('支持 SS2022-BLAKE3 与经典 AEAD (aes-256-gcm)', 'Supports SS2022-BLAKE3 and classic AEAD (aes-256-gcm)') },
  { id: 'socks5', name: tr('SOCKS5 直连', 'Direct SOCKS5'), tag: tr('指纹浏览器 / TG', 'Browser profiles / Telegram'), desc: tr('独立账号密码直连，不加密适合配合工具软件', 'Direct access with a separate username and password. Unencrypted, for compatible tools.') },
  { id: 'http', name: tr('HTTP 代理', 'HTTP proxy'), tag: tr('工具直连', 'Direct tool access'), desc: tr('标准 HTTP 认证代理入站', 'Standard authenticated HTTP proxy inbound') },
]

export function randomAlphaNum(len = 14): string {
  const chars = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789'
  const buf = new Uint8Array(len)
  window.crypto.getRandomValues(buf)
  return Array.from(buf, (b) => chars[b % chars.length]).join('')
}
