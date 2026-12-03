import React from 'react'

export type CertTab = 'certs' | 'dns' | 'domain_access'
export type DNSProviderType = 'cloudflare' | 'alidns' | 'tencentcloud' | 'dnspod' | 'namesilo' | 'godaddy'

export interface ManagedCertRow {
  id: number
  domain: string
  sans: string[]
  email: string
  ca_provider: string
  challenge_type: string
  dns_provider_id: number
  dns_provider_name: string
  include_wildcard: boolean
  auto_renew: boolean
  auto_deploy: boolean
  issuer: string
  sha256: string
  not_after: string
  days_left: number
  status: string
  last_error: string
  bound_nodes: number
  bound_panel: boolean
  created_at: string
}

export interface DNSProviderRow {
  id: number
  name: string
  provider_type: DNSProviderType
  masked_credentials: Record<string, string>
  created_at: string
}

export interface DNSCheckResult {
  domain: string
  resolved_ips: string[]
  matched_master: boolean
  is_cloudflare: boolean
  master_ipv4: string
  master_ipv6: string
  message: string
}

export interface ProviderFieldSpec {
  key: string
  label: string
  placeholder: string
  envHint: string
  secret?: boolean
}

export const DNS_PROVIDER_META: Record<
  DNSProviderType,
  { label: string; badge: string; fields: ProviderFieldSpec[] }
> = {
  cloudflare: {
    label: 'Cloudflare',
    badge: '最推荐',
    fields: [
      {
        key: 'api_token',
        label: 'API Token',
        placeholder: '请输入 Cloudflare Zone:DNS:Edit API Token',
        envHint: 'CF_DNS_API_TOKEN',
        secret: true,
      },
    ],
  },
  alidns: {
    label: '阿里云 DNS',
    badge: '国内常用',
    fields: [
      {
        key: 'access_key_id',
        label: 'AccessKey ID',
        placeholder: 'LTAI5t...',
        envHint: 'ALICLOUD_ACCESS_KEY',
      },
      {
        key: 'access_key_secret',
        label: 'AccessKey Secret',
        placeholder: '请输入 AccessKey Secret',
        envHint: 'ALICLOUD_SECRET_KEY',
        secret: true,
      },
    ],
  },
  tencentcloud: {
    label: '腾讯云 DNS',
    badge: 'API 3.0',
    fields: [
      {
        key: 'secret_id',
        label: 'SecretId',
        placeholder: 'AKID...',
        envHint: 'TENCENTCLOUD_SECRET_ID',
      },
      {
        key: 'secret_key',
        label: 'SecretKey',
        placeholder: '请输入 SecretKey',
        envHint: 'TENCENTCLOUD_SECRET_KEY',
        secret: true,
      },
    ],
  },
  dnspod: {
    label: 'DNSPod',
    badge: '传统 Token',
    fields: [
      {
        key: 'token_id',
        label: 'API Token ID',
        placeholder: '纯数字 ID，如 123456',
        envHint: 'DNSPOD_API_ID',
      },
      {
        key: 'token_key',
        label: 'API Token Key',
        placeholder: '32 位 Token 密钥',
        envHint: 'DNSPOD_API_TOKEN',
        secret: true,
      },
    ],
  },
  namesilo: {
    label: 'NameSilo',
    badge: '国际',
    fields: [
      {
        key: 'api_key',
        label: 'API Key',
        placeholder: '请输入 NameSilo API Key',
        envHint: 'NAMESILO_API_KEY',
        secret: true,
      },
    ],
  },
  godaddy: {
    label: 'GoDaddy',
    badge: '国际',
    fields: [
      {
        key: 'api_key',
        label: 'API Key',
        placeholder: '请输入 GoDaddy Production API Key',
        envHint: 'GODADDY_API_KEY',
      },
      {
        key: 'api_secret',
        label: 'API Secret',
        placeholder: '请输入 GoDaddy API Secret',
        envHint: 'GODADDY_API_SECRET',
        secret: true,
      },
    ],
  },
}

export const DNS_PROVIDER_OPTIONS = (Object.keys(DNS_PROVIDER_META) as DNSProviderType[]).map((k) => ({
  value: k,
  label: DNS_PROVIDER_META[k].label,
  badge: DNS_PROVIDER_META[k].badge,
}))

export const CA_OPTIONS = [
  { value: 'letsencrypt', label: "Let's Encrypt", description: '免费正规信任链，90 天自动续期（推荐）' },
  { value: 'zerossl', label: 'ZeroSSL', description: '免费正规 CA，兼容性极佳' },
  { value: 'google', label: 'Google Trust Services', description: 'Google Public CA' },
  { value: 'letsencrypt_staging', label: "Let's Encrypt Staging (测试)", description: '无频率限制，仅用于演练测试' },
]

export const CHALLENGE_OPTIONS = [
  { value: 'dns01', label: 'DNS-01 (支持通配符证书)', description: '免开 80 端口，支持 *.example.com 泛域名' },
  { value: 'http01', label: 'HTTP-01 (单域名直签)', description: '需开放本机 80 端口且域名直连解析到本机' },
]

export const ToggleSwitch: React.FC<{
  checked: boolean
  onChange: (v: boolean) => void
  ariaLabel: string
  disabled?: boolean
}> = ({ checked, onChange, ariaLabel, disabled }) => (
  <button
    type="button"
    role="switch"
    aria-checked={checked}
    aria-label={ariaLabel}
    disabled={disabled}
    onClick={() => !disabled && onChange(!checked)}
    className={`relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors cursor-pointer disabled:opacity-45 ${
      checked ? '' : 'm-subtle border m-border'
    }`}
    style={checked ? { background: 'var(--m-rose)' } : undefined}
  >
    <span
      className={`inline-block h-4 w-4 rounded-full bg-white shadow-sm transition-transform ${
        checked ? 'translate-x-6' : 'translate-x-1'
      }`}
    />
  </button>
)

export interface HTTPSRuntimeStatus {
  active: boolean
  mode: string
  https_addr: string
  http_addr: string
  listen_addr: string
  port_443_busy: boolean
  bound_domains: string[]
  cert_ready: boolean
  matched_cert_domain?: string
  last_error?: string
}

export function certRowCoversDomain(c: ManagedCertRow, target: string): boolean {
  const t = target.trim().toLowerCase()
  if (!t || c.days_left <= 0) return false
  const candidates = [c.domain, ...(c.sans || [])].map((x) => (x || '').trim().toLowerCase()).filter(Boolean)
  for (const pat of candidates) {
    if (pat === t) return true
    if (pat.startsWith('*.')) {
      const suf = pat.slice(1) // ".example.com"
      if (t.endsWith(suf) && !t.slice(0, t.length - suf.length).includes('.')) {
        return true
      }
    }
  }
  return false
}

