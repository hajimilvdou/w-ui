import { tr } from '../../../shared/language.ts'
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
    badge: tr('最推荐', 'Recommended'),
    fields: [
      {
        key: 'api_token',
        label: 'API Token',
        placeholder: tr('请输入 Cloudflare Zone:DNS:Edit API Token', 'Enter a Cloudflare API token with Zone:DNS:Edit permission'),
        envHint: 'CF_DNS_API_TOKEN',
        secret: true,
      },
    ],
  },
  alidns: {
    label: tr('阿里云 DNS', 'Alibaba Cloud DNS'),
    badge: tr('国内常用', 'Popular in China'),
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
        placeholder: tr('请输入 AccessKey Secret', 'Enter AccessKey Secret'),
        envHint: 'ALICLOUD_SECRET_KEY',
        secret: true,
      },
    ],
  },
  tencentcloud: {
    label: tr('腾讯云 DNS', 'Tencent Cloud DNS'),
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
        placeholder: tr('请输入 SecretKey', 'Enter SecretKey'),
        envHint: 'TENCENTCLOUD_SECRET_KEY',
        secret: true,
      },
    ],
  },
  dnspod: {
    label: 'DNSPod',
    badge: tr('传统 Token', 'Legacy token'),
    fields: [
      {
        key: 'token_id',
        label: 'API Token ID',
        placeholder: tr('纯数字 ID，如 123456', 'Numeric ID, e.g. 123456'),
        envHint: 'DNSPOD_API_ID',
      },
      {
        key: 'token_key',
        label: 'API Token Key',
        placeholder: tr('32 位 Token 密钥', '32-character token'),
        envHint: 'DNSPOD_API_TOKEN',
        secret: true,
      },
    ],
  },
  namesilo: {
    label: 'NameSilo',
    badge: tr('国际', 'Global'),
    fields: [
      {
        key: 'api_key',
        label: 'API Key',
        placeholder: tr('请输入 NameSilo API Key', 'Enter NameSilo API key'),
        envHint: 'NAMESILO_API_KEY',
        secret: true,
      },
    ],
  },
  godaddy: {
    label: 'GoDaddy',
    badge: tr('国际', 'Global'),
    fields: [
      {
        key: 'api_key',
        label: 'API Key',
        placeholder: tr('请输入 GoDaddy Production API Key', 'Enter GoDaddy production API key'),
        envHint: 'GODADDY_API_KEY',
      },
      {
        key: 'api_secret',
        label: 'API Secret',
        placeholder: tr('请输入 GoDaddy API Secret', 'Enter GoDaddy API secret'),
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
  { value: 'letsencrypt', label: "Let's Encrypt", description: tr('免费正规信任链，90 天自动续期（推荐）', 'Free trusted certificates with automatic 90-day renewal (recommended)') },
  { value: 'zerossl', label: 'ZeroSSL', description: tr('免费正规 CA，兼容性极佳', 'Free trusted CA with broad compatibility') },
  { value: 'google', label: 'Google Trust Services', description: 'Google Public CA' },
  { value: 'letsencrypt_staging', label: tr('Let\'s Encrypt Staging (测试)', 'Let\'s Encrypt Staging (test)'), description: tr('无频率限制，仅用于演练测试', 'For testing only, no rate limits') },
]

export const CHALLENGE_OPTIONS = [
  { value: 'dns01', label: tr('DNS-01 (支持通配符证书)', 'DNS-01 (supports wildcard certificates)'), description: tr('免开 80 端口，支持 *.example.com 泛域名', 'Supports *.example.com without opening port 80') },
  { value: 'http01', label: tr('HTTP-01 (单域名直签)', 'HTTP-01 (single domain)'), description: tr('需开放本机 80 端口且域名直连解析到本机', 'Open port 80 and point the domain directly to this server') },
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

