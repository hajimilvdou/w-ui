export type TlsCertSource = 'acme' | 'custom' | 'self_signed'

export interface ManagedCertItem {
  domain: string
  issuer: string
  not_after: string
  days_left: number
  sha256: string
  cert_path?: string
  key_path?: string
}

export const IP_MODE_OPTIONS = [
  { value: 'dual_prefer_v4', label: '双栈 · 优先 IPv4 (自动回退 V6)' },
  { value: 'dual_prefer_v6', label: '双栈 · 优先 IPv6 (自动回退 V4)' },
  { value: 'ipv4_only', label: '仅 IPv4' },
  { value: 'ipv6_only', label: '仅 IPv6' },
]

export interface CertMetaSummary {
  sha256?: string
  issuer?: string
  not_after?: string
  days_left?: number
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
