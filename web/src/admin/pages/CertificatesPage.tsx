import { tr } from '../../shared/language.ts'
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Copy,
  Eye,
  FileKey2,
  Globe,
  KeyRound,
  Lock,
  Plus,
  RefreshCw,
  Rocket,
  Save,
  SearchCheck,
  Server,
  Shield,
  ShieldCheck,
  Trash2,
  Upload,
  X,
} from 'lucide-react'
import { apiFetch, copyToClipboard } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { TableSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { ToastFn } from '../types'

import {
  CA_OPTIONS,
  CertTab,
  CHALLENGE_OPTIONS,
  certRowCoversDomain,
  DNS_PROVIDER_META,
  DNS_PROVIDER_OPTIONS,
  DNSCheckResult,
  DNSProviderRow,
  DNSProviderType,
  HTTPSRuntimeStatus,
  ManagedCertRow,
  ToggleSwitch,
} from './certs/certTypes'
import { ApplyCertModal, DNSProviderModal, UploadCertModal } from './certs/CertModals'
import { formatCertExpiryBadge } from './certs/certExpiry'

type CertListResp = {
  certs?: ManagedCertRow[]
  external_https_proxy?: boolean
  cert_api_token?: string
  https_status?: HTTPSRuntimeStatus
}

export const CertificatesPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const cachedCertResp = readSwrCache<CertListResp>('./api/certs')
  const cachedSettings = readSwrCache<Record<string, string>>('./api/settings')
  const [tab, setTab] = useState<CertTab>('certs')
  const [loading, setLoading] = useState<boolean>(() => !hasSwrCache('./api/certs'))
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/certs'))
  const [certs, setCerts] = useState<ManagedCertRow[]>(() => cachedCertResp?.certs || [])
  const [dnsProviders, setDnsProviders] = useState<DNSProviderRow[]>(() => readSwrCache<DNSProviderRow[]>('./api/dns-providers') || [])
  const [externalHTTPS, setExternalHTTPS] = useState<boolean>(() => Boolean(cachedCertResp?.external_https_proxy))
  const [certAPIToken, setCertAPIToken] = useState<string>(() => cachedCertResp?.cert_api_token || '')
  const [settings, setSettings] = useState<Record<string, string>>(() => cachedSettings || {})
  const [httpsStatus, setHttpsStatus] = useState<HTTPSRuntimeStatus | null>(() => cachedCertResp?.https_status || null)
  const [httpsAddrInput, setHttpsAddrInput] = useState<string>(
    () => cachedCertResp?.https_status?.https_addr || cachedSettings?.https_listen_addr || ':443',
  )
  const [togglingHTTPS, setTogglingHTTPS] = useState(false)

  // Modals
  const [applyOpen, setApplyOpen] = useState(false)
  const [applyInitialDomain, setApplyInitialDomain] = useState('')
  const [uploadOpen, setUploadOpen] = useState(false)
  const [dnsModalOpen, setDnsModalOpen] = useState(false)
  const [editingDNS, setEditingDNS] = useState<DNSProviderRow | null>(null)
  const [pendingSelectDNSInApply, setPendingSelectDNSInApply] = useState(false)
  const [autoSelectedDNSID, setAutoSelectedDNSID] = useState<number>(0)
  const [pemViewer, setPemViewer] = useState<{ domain: string; cert_pem: string; key_pem: string; sha256: string } | null>(null)

  // Domain Access & HTTPS Switch state
  const [savingDomain, setSavingDomain] = useState(false)
  const [checkingDNS, setCheckingDNS] = useState(false)
  const [dnsCheckRes, setDnsCheckRes] = useState<DNSCheckResult | null>(null)
  const [proxyTplKind, setProxyTplKind] = useState<'nginx' | 'caddy'>('nginx')
  const [copiedKey, setCopiedKey] = useState('')
  const [busyCertId, setBusyCertId] = useState<number>(0)

  const loadAll = useCallback(async () => {
    setLoading(true)
    try {
      const [cRes, dRes, sRes] = await Promise.all([
        fetchSwr<CertListResp>('./api/certs'),
        fetchSwr<DNSProviderRow[]>('./api/dns-providers'),
        fetchSwr<Record<string, string>>('./api/settings'),
      ])
      setCerts(cRes?.certs || [])
      setExternalHTTPS(Boolean(cRes?.external_https_proxy))
      setCertAPIToken(cRes?.cert_api_token || '')
      if (cRes?.https_status) {
        setHttpsStatus(cRes.https_status)
        if (cRes.https_status.https_addr) {
          setHttpsAddrInput(cRes.https_status.https_addr)
        }
      }
      setDnsProviders(Array.isArray(dRes) ? dRes : [])
      setSettings(sRes || {})
      if (!cRes?.https_status?.https_addr && sRes?.https_listen_addr) {
        setHttpsAddrInput(sRes.https_listen_addr)
      }
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message || tr('加载证书与域名配置失败', 'Could not load certificate and domain settings'), 'err')
    } finally {
      setLoading(false)
      setLoaded(true)
    }
  }, [notify])

  useEffect(() => {
    loadAll()
  }, [loadAll])

  const copyText = async (text: string, key: string, msg = tr('已复制到剪贴板', 'Copied to clipboard')) => {
    const ok = await copyToClipboard(text)
    if (!ok) {
      notify(tr('复制失败，请手动选中复制', 'Copy failed. Select the text and copy it manually.'), 'err')
      return
    }
    setCopiedKey(key)
    notify(msg)
    setTimeout(() => setCopiedKey(''), 1800)
  }

  const toggleExternalHTTPS = async (next: boolean) => {
    try {
      const res = await apiFetch<{ external_https_proxy: boolean; ingress_mode: string }>('./api/certs/external-https', {
        method: 'PUT',
        body: JSON.stringify({ enabled: next }),
      })
      setExternalHTTPS(Boolean(res.external_https_proxy))
      setSettings((prev) => ({ ...prev, ingress_mode: res.ingress_mode }))
      notify(
        next
          ? tr('已开启「外部已配 HTTPS/反代」(模式 B)，内置 80/443 自动申请已暂停', 'External HTTPS / reverse proxy enabled (Mode B). Automatic issuance on ports 80/443 paused.')
          : tr('已关闭外部反代标记，恢复为 W-UI 内置自动 HTTPS 管理', 'External reverse proxy disabled. W-UI now manages HTTPS automatically.')
      )
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deployCert = async (cert: ManagedCertRow, opts: { deploy_nodes?: boolean; bind_panel?: boolean }) => {
    setBusyCertId(cert.id)
    try {
      const res = await apiFetch<{ deployed_nodes: number; panel_bound_domain: string }>(`./api/certs/${cert.id}/deploy`, {
        method: 'POST',
        body: JSON.stringify(opts),
      })
      if (opts.bind_panel && res.panel_bound_domain) {
        notify(tr('已将 {0} 绑定为面板主域名并热加载证书', 'Set {0} as the primary panel domain and reloaded the certificate.', res.panel_bound_domain))
      } else {
        notify(tr('已更新 {0} 个匹配节点的证书配置', 'Updated certificate settings for {0} matching nodes', res.deployed_nodes))
      }
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setBusyCertId(0)
    }
  }

  const renewCert = async (cert: ManagedCertRow) => {
    setBusyCertId(cert.id)
    try {
      const res = await apiFetch<{ not_after: string; days_left: number; deployed_nodes: number }>(
        `./api/certs/${cert.id}/renew`,
        { method: 'POST' }
      )
      notify(tr('证书 {0} 续期成功！有效期至 {1}（剩余 {2} 天）', 'Certificate {0} renewed. Valid until {1} ({2} days left)', cert.domain, res.not_after, res.days_left))
      loadAll()
    } catch (err: any) {
      notify(err.message || tr('证书续期失败', 'Certificate renewal failed'), 'err')
    } finally {
      setBusyCertId(0)
    }
  }

  const openPemViewer = async (cert: ManagedCertRow) => {
    try {
      const res = await apiFetch<{ domain: string; cert_pem: string; key_pem: string; sha256: string }>(
        `./api/certs/${cert.id}/pem`
      )
      setPemViewer(res)
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteCert = async (cert: ManagedCertRow) => {
    if (!(await confirm({ title: tr('删除 SSL 证书', 'Delete SSL certificate'), message: tr('确认删除证书「{0}」？删除不会影响已下发节点现有运行配置。', 'Delete certificate “{0}”? Existing configurations on running nodes will stay in place.', cert.domain), confirmLabel: tr('确认删除', 'Delete'), danger: true }))) return
    try {
      await apiFetch(`./api/certs/${cert.id}`, { method: 'DELETE' })
      notify(tr('证书已移除', 'Certificate removed'))
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteDNSProvider = async (prov: DNSProviderRow) => {
    if (!(await confirm({ title: tr('删除 DNS 提供商', 'Delete DNS provider'), message: tr('确认删除 DNS 提供商「{0}」？', 'Delete DNS provider “{0}”?', prov.name), confirmLabel: tr('确认删除', 'Delete'), danger: true }))) return
    try {
      await apiFetch(`./api/dns-providers/${prov.id}`, { method: 'DELETE' })
      notify(tr('DNS 提供商已删除', 'DNS provider deleted'))
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const setVal = (k: string, v: string) => setSettings((prev) => ({ ...prev, [k]: v }))

  const randomSecretPath = (prefix: string) => {
    const chars = 'abcdefghijklmnopqrstuvwxyz0123456789'
    let out = ''
    for (let i = 0; i < 12; i++) out += chars[Math.floor(Math.random() * chars.length)]
    return `/${prefix}-${out}`
  }

  const checkDomainDNS = async (dom: string) => {
    const target = dom.trim()
    if (!target) {
      notify(tr('请先填写公共探针域名或管理面板域名', 'Enter a monitoring domain or panel domain first'), 'err')
      return
    }
    setCheckingDNS(true)
    try {
      const res = await apiFetch<DNSCheckResult>('./api/domains/check-dns', {
        method: 'POST',
        body: JSON.stringify({ domain: target }),
      })
      setDnsCheckRes(res)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setCheckingDNS(false)
    }
  }

  const saveDomainRouting = async () => {
    setSavingDomain(true)
    const oldPath = window.location.pathname.replace(/\/+$/, '')
    try {
      const rawMode = settings.ingress_mode || 'mode_a'
      const mode = rawMode === 'mode_c_sni_mux' ? 'mode_c' : rawMode
      const payload: Record<string, string> = {
        ingress_mode: mode,
        cert_external_https_proxy: mode === 'mode_b_external_nginx' ? 'true' : 'false',
        probe_domain: (settings.probe_domain || '').trim(),
        panel_domain: (settings.panel_domain || '').trim(),
        admin_path: (settings.admin_path || '').trim(),
        user_path: (settings.user_path || '').trim(),
        https_listen_addr: httpsAddrInput.trim() || ':443',
      }
      const res = await apiFetch<{ admin_path?: string }>('./api/settings', {
        method: 'PUT',
        body: JSON.stringify(payload),
      })
      setExternalHTTPS(mode === 'mode_b_external_nginx')
      if (payload.probe_domain || payload.panel_domain) {
        notify(
          mode === 'mode_b_external_nginx'
            ? tr('域名与反代模式已保存！请将右侧 Nginx/Caddy 配置粘贴到您的反代站点即可用 HTTPS 访问', 'Domain and reverse proxy settings saved. Apply the Nginx or Caddy configuration on the right to enable HTTPS.')
            : tr('域名与路径已保存！请继续完成下方「第三步」申请证书并点击开启内置 HTTPS', 'Domain and paths saved. Continue to step 3 to request a certificate and enable built-in HTTPS.')
        )
      } else {
        notify(tr('域名与路径设置已保存并热重载', 'Domain and paths saved and reloaded'))
      }
      if (res?.admin_path && res.admin_path !== oldPath) {
        notify(tr('后台路径已切换为 {0}，正在跳转...', 'Admin path changed to {0}. Redirecting…', res.admin_path))
        setTimeout(() => {
          window.location.href = `${res.admin_path}/`
        }, 1200)
        return
      }
      await loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSavingDomain(false)
    }
  }

  const enableBuiltinHTTPS = async () => {
    const pDom = (settings.probe_domain || '').trim()
    const mDom = (settings.panel_domain || '').trim()
    if (!pDom && !mDom) {
      notify(tr('请先在「第二步」填写您的域名后再开启内置 HTTPS', 'Enter your domain in step 2 before enabling built-in HTTPS'), 'err')
      return
    }
    setTogglingHTTPS(true)
    const oldPath = window.location.pathname.replace(/\/+$/, '')
    const desiredAdminPath = (settings.admin_path || '').trim()
    const willRotateAdminPath = Boolean(desiredAdminPath && desiredAdminPath.replace(/\/+$/, '') !== oldPath)
    try {
      // Save domains and user_path first; let ./api/certs/https/enable persist listen mode/addr atomically.
      await apiFetch('./api/settings', {
        method: 'PUT',
        body: JSON.stringify({
          probe_domain: pDom,
          panel_domain: mDom,
          user_path: (settings.user_path || '').trim(),
        }),
      })
      const res = await apiFetch<{ message?: string; https_status?: HTTPSRuntimeStatus }>('./api/certs/https/enable', {
        method: 'POST',
        body: JSON.stringify({
          mode: ingressMode,
          https_addr: httpsAddrInput.trim() || ':443',
        }),
      })
      if (res.https_status) setHttpsStatus(res.https_status)
      notify(res.message || tr('内置 HTTPS 服务已开启', 'Built-in HTTPS enabled'))
      // If user also edited admin_path, apply it AFTER enabling HTTPS and redirect cleanly
      if (willRotateAdminPath) {
        const pathRes = await apiFetch<{ admin_path?: string }>('./api/settings', {
          method: 'PUT',
          body: JSON.stringify({ admin_path: desiredAdminPath }),
        })
        if (pathRes?.admin_path && pathRes.admin_path !== oldPath) {
          notify(tr('后台路径已切换为 {0}，正在跳转...', 'Admin path changed to {0}. Redirecting…', pathRes.admin_path))
          setTimeout(() => {
            window.location.href = `${pathRes.admin_path}/`
          }, 1200)
          return
        }
      }
      await loadAll()
    } catch (err: any) {
      notify(err.message || tr('开启内置 HTTPS 失败', 'Could not enable built-in HTTPS'), 'err')
    } finally {
      setTogglingHTTPS(false)
    }
  }

  const disableBuiltinHTTPS = async () => {
    setTogglingHTTPS(true)
    try {
      const res = await apiFetch<{ message?: string; https_status?: HTTPSRuntimeStatus }>('./api/certs/https/disable', {
        method: 'POST',
      })
      if (res.https_status) setHttpsStatus(res.https_status)
      notify(res.message || tr('已停止内置 HTTPS 监听', 'Built-in HTTPS stopped'))
      await loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setTogglingHTTPS(false)
    }
  }

  const rawIngressMode = settings.ingress_mode || 'mode_a'
  const ingressMode = rawIngressMode === 'mode_c_sni_mux' ? 'mode_c' : rawIngressMode
  const probeDomClean = (settings.probe_domain || '').trim()
  const panelDomClean = (settings.panel_domain || '').trim()
  const effPanelDom = panelDomClean || probeDomClean
  const adminPathClean = (settings.admin_path || '/w-admin').replace(/\/+$/, '')
  const userPathClean = (settings.user_path || '/u-box').replace(/\/+$/, '')
  const currentPort = typeof window !== 'undefined' && window.location.port ? window.location.port : '39889'

  const matchedPanelCert = useMemo(() => {
    if (!effPanelDom) return null
    return certs.find((c) => certRowCoversDomain(c, effPanelDom)) || null
  }, [certs, effPanelDom])

  const previewUrls = useMemo(() => {
    const scheme = effPanelDom ? 'https' : typeof window !== 'undefined' ? window.location.protocol.replace(':', '') : 'http'
    const fallbackHost = typeof window !== 'undefined' ? window.location.host : `YOUR_VPS_IP:${currentPort}`
    const addr = (httpsAddrInput || ':443').trim()
    const portSuffix =
      effPanelDom && ingressMode !== 'mode_b_external_nginx' && addr && addr !== ':443' && !addr.endsWith(':443')
        ? `:${addr.replace(/^.*:/, '')}`
        : ''
    const probeHost = probeDomClean ? `${probeDomClean}${portSuffix}` : fallbackHost
    const panelHost = effPanelDom ? `${effPanelDom}${portSuffix}` : fallbackHost
    return {
      probe: `${scheme}://${probeHost}/`,
      admin: `${scheme}://${panelHost}${adminPathClean}/`,
      user: `${scheme}://${panelHost}${userPathClean}/`,
      hasDomain: Boolean(probeDomClean || panelDomClean),
    }
  }, [probeDomClean, panelDomClean, effPanelDom, adminPathClean, userPathClean, currentPort, httpsAddrInput, ingressMode])

  const nginxConfigSnippet = useMemo(() => {
    const domains = [probeDomClean || 'panel.example.com', panelDomClean && panelDomClean !== probeDomClean ? panelDomClean : '']
      .filter(Boolean)
      .join(' ')
    return `server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name ${domains};

    ssl_certificate     /etc/letsencrypt/live/${probeDomClean || 'panel.example.com'}/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/${probeDomClean || 'panel.example.com'}/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:${currentPort};
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 3600s;
    }
}`
  }, [probeDomClean, panelDomClean, currentPort])

  const caddyConfigSnippet = useMemo(() => {
    const domains = [probeDomClean || 'panel.example.com', panelDomClean && panelDomClean !== probeDomClean ? panelDomClean : '']
      .filter(Boolean)
      .join(', ')
    return `${domains} {
    reverse_proxy 127.0.0.1:${currentPort} {
        header_up X-Forwarded-Proto https
    }
}`
  }, [probeDomClean, panelDomClean, currentPort])

  return (
    <div className="space-y-5 w-full">
      {/* Top Page Title & Action Bar matching Reference Screenshot 3 */}
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5 text-lg sm:text-xl font-bold tracking-tight">
            <Shield className="w-5 h-5 shrink-0" style={{ color: 'var(--m-cocoa)' }} />
            <span>{tr('SSL/TLS 证书与域名管理', 'SSL/TLS certificates and domains')}</span>
          </div>
          <div className="text-xs sm:text-[13px] m-muted">
            {tr('管理 ACME 证书（支持通配符、DNS-01 / HTTP-01 验证、多 CA 与自动部署）、手动上传证书，以及面板域名 HTTPS 接入切换', 'Request ACME certificates, upload your own or configure panel HTTPS. Supports wildcards, DNS-01, HTTP-01, multiple CAs and automatic deployment.')}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <label
            className="inline-flex items-center gap-2.5 px-3.5 py-2 rounded-full m-card text-xs sm:text-[13px] cursor-pointer select-none"
            title={tr('开启表示前方已有 Nginx / 宝塔 / Caddy 接管 80/443 HTTPS 反代', 'Enable if Nginx, aaPanel or Caddy already handles HTTPS on ports 80/443')}
          >
            <ToggleSwitch
              checked={externalHTTPS}
              onChange={toggleExternalHTTPS}
              ariaLabel={tr('外部已配 HTTPS/反代', 'External HTTPS / reverse proxy')}
            />
            <span className="font-medium">{tr('外部已配 HTTPS/反代', 'External HTTPS / reverse proxy')}</span>
          </label>

          <button
            type="button"
            onClick={loadAll}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-full m-card text-xs sm:text-[13px] font-medium hover:opacity-85 cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            {tr('刷新', 'Refresh')}
          </button>

          <button
            type="button"
            data-cert-open-apply="true"
            onClick={() => setApplyOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-full m-cocoa text-xs sm:text-[13px] font-semibold shadow-sm hover:opacity-90 cursor-pointer"
          >
            <Plus className="w-4 h-4" />
            {tr('申请证书', 'Request certificate')}
          </button>

          <button
            type="button"
            data-cert-open-upload="true"
            onClick={() => setUploadOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-full m-card border m-border text-xs sm:text-[13px] font-medium hover:opacity-85 cursor-pointer"
          >
            <Upload className="w-3.5 h-3.5" />
            {tr('上传证书', 'Upload certificate')}
          </button>
        </div>
      </div>

      {/* Sub-Tabs Bar matching Reference Screenshot 3 + Unified Domain Access Tab */}
      <div className="inline-flex flex-wrap items-center gap-1.5 p-1.5 rounded-2xl m-card">
        {(
          [
            { id: 'certs' as CertTab, label: tr('证书列表', 'Certificates'), count: certs.length },
            { id: 'dns' as CertTab, label: tr('DNS 提供商', 'DNS providers'), count: dnsProviders.length },
            { id: 'domain_access' as CertTab, label: tr('域名接入与 HTTPS 切换', 'Domains and HTTPS') },
          ] as const
        ).map((t) => (
          <button
            key={t.id}
            type="button"
            data-cert-tab={t.id}
            onClick={() => setTab(t.id)}
            className={`inline-flex items-center gap-1.5 px-4 py-2 rounded-xl text-[13px] font-medium transition cursor-pointer ${
              tab === t.id ? 'm-cocoa shadow-xs' : 'm-muted hover:opacity-85'
            }`}
          >
            <span>{t.label}</span>
            {'count' in t && (
              <span
                className={`px-1.5 py-0.2 rounded-full text-[11px] font-mono ${
                  tab === t.id ? 'bg-white/20' : 'm-subtle m-muted'
                }`}
              >
                {t.count}
              </span>
            )}
          </button>
        ))}
      </div>

      {/* ==================== TAB 1: CERTIFICATES LIST ==================== */}
      {tab === 'certs' && (
        <div className="m-card p-6 min-h-[520px] flex flex-col space-y-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-base font-bold">{tr('证书列表', 'Certificates')}</div>
              <div className="text-xs m-muted mt-0.5">
                {tr('所有已申请或手动上传的 SSL/TLS 证书，支持一键推送至 Hysteria2 / AnyTLS / Trojan 节点或绑定为面板 HTTPS 证书', 'Use issued or uploaded certificates for panel HTTPS or deploy them to Hysteria2, AnyTLS or Trojan nodes.')}
              </div>
            </div>
            {externalHTTPS && (
              <span className="px-3 py-1 rounded-full m-amber-pill text-xs font-medium">
                {tr('当前已开启「外部反代模式」：面板 HTTPS 由外部 Nginx/宝塔/Caddy 负责，此处证书仍可直接分发给代理节点', 'External reverse proxy is on. Nginx, aaPanel or Caddy handles panel HTTPS. You can still deploy these certificates to proxy nodes.')}
              </span>
            )}
          </div>

          {!loaded && certs.length === 0 ? (
            <TableSkeleton rows={4} cols={5} bare />
          ) : certs.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center py-16 text-center space-y-3">
              <div className="w-14 h-14 rounded-2xl m-subtle flex items-center justify-center">
                <FileKey2 className="w-6 h-6 m-muted" />
              </div>
              <div className="text-sm font-semibold">{tr('暂无证书，点击右上角「申请证书」或「上传证书」开始', 'No certificates yet. Click “Request certificate” or “Upload certificate” to get started.')}</div>
              <div className="text-xs m-muted max-w-lg leading-relaxed">
                {tr('推荐先在「DNS 提供商」添加 Cloudflare / 阿里云 / 腾讯云等 API 凭证，即可一键签发泛域名通配符证书（如', 'Add API credentials for Cloudflare, Alibaba Cloud or Tencent Cloud under DNS providers to issue a wildcard certificate (e.g.')} <span className="font-mono">*.example.com</span>{tr('），同时供面板 HTTPS 与所有 Hysteria2 / AnyTLS 节点免 insecure 复用。', ') for panel HTTPS and all Hysteria2 / AnyTLS nodes without disabling verification.')}
              </div>
              <div className="flex items-center gap-2.5 pt-2">
                <button
                  type="button"
                  onClick={() => setApplyOpen(true)}
                  className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer"
                >
                  {tr('+ 立即申请 ACME 证书', '+ Request ACME certificate')}
                </button>
                <button
                  type="button"
                  onClick={() => setTab('dns')}
                  className="px-4 py-2 rounded-xl m-subtle text-xs font-medium cursor-pointer"
                >
                  {tr('配置 DNS 提供商', 'Configure DNS provider')}
                </button>
              </div>
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-[13px] text-left">
                <thead>
                  <tr className="m-muted border-b m-border text-xs">
                    <th className="py-3 pr-4 font-semibold">{tr('域名 / SAN 覆盖', 'Domains / SANs')}</th>
                    <th className="py-3 pr-4 font-semibold">{tr('CA / 验证方式', 'CA / verification')}</th>
                    <th className="py-3 pr-4 font-semibold">{tr('有效期与状态', 'Validity and status')}</th>
                    <th className="py-3 pr-4 font-semibold">{tr('策略 / 绑定使用', 'Policy / usage')}</th>
                    <th className="py-3 text-right font-semibold">{tr('操作', 'Actions')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y m-border">
                  {certs.map((c) => {
                    const isWildcard = c.domain.startsWith('*.') || c.include_wildcard || (c.sans || []).some((s) => s.startsWith('*.'))
                    const expiryBadge = formatCertExpiryBadge(c)
                    return (
                      <tr key={c.id} className="hover:bg-black/[0.015] transition">
                        <td className="py-3.5 pr-4">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="font-mono font-semibold">{c.domain}</span>
                            {isWildcard && (
                              <span className="px-2 py-0.5 rounded-full text-[10px] font-medium m-violet-pill">
                                {tr('通配符', 'Wildcard')}
                              </span>
                            )}
                          </div>
                          {c.sans && c.sans.length > 1 && (
                            <div className="text-[11px] font-mono m-muted mt-0.5">
                              SAN: {c.sans.join(', ')}
                            </div>
                          )}
                          <div className="text-[11px] m-muted mt-0.5 truncate max-w-xs">
                            {tr('签发方:', 'Issuer:')} {c.issuer || '-'}
                          </div>
                        </td>
                        <td className="py-3.5 pr-4">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="px-2 py-0.5 rounded-lg text-[11px] m-subtle font-medium">
                              {c.ca_provider === 'custom_upload'
                                ? tr('手动上传', 'Manual upload')
                                : c.ca_provider === 'zerossl'
                                  ? 'ZeroSSL'
                                  : c.ca_provider === 'google'
                                    ? 'Google CA'
                                    : c.ca_provider === 'letsencrypt_staging'
                                      ? tr('LE 测试', 'LE staging')
                                      : "Let's Encrypt"}
                            </span>
                            <span className="px-2 py-0.5 rounded-lg text-[11px] font-mono m-subtle m-muted">
                              {c.challenge_type === 'upload'
                                ? 'PEM'
                                : c.challenge_type === 'http01'
                                  ? 'HTTP-01'
                                  : `DNS-01${c.dns_provider_name ? ' · ' + c.dns_provider_name : ''}`}
                            </span>
                          </div>
                        </td>
                        <td className="py-3.5 pr-4">
                          <div className="flex items-center gap-2">
                            <span className={`px-2.5 py-0.5 rounded-full text-xs font-semibold ${expiryBadge.className}`}>
                              {expiryBadge.label}
                            </span>
                            <span className="text-xs font-mono m-muted">{c.not_after || '-'}</span>
                          </div>
                        </td>
                        <td className="py-3.5 pr-4">
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                            {c.auto_renew && c.challenge_type !== 'upload' && (
                              <span className="px-2 py-0.5 rounded-full m-teal-pill">{tr('自动续期', 'Auto-renew')}</span>
                            )}
                            {c.auto_deploy && <span className="px-2 py-0.5 rounded-full m-rose-pill">{tr('自动部署', 'Auto-deploy')}</span>}
                            {c.bound_panel && <span className="px-2 py-0.5 rounded-full m-cocoa">{tr('面板 HTTPS', 'Panel HTTPS')}</span>}
                            {c.bound_nodes > 0 && (
                              <span className="px-2 py-0.5 rounded-full m-subtle font-medium">
                                {tr('匹配', 'Matches')} {c.bound_nodes} {tr('个节点', 'nodes')}
                              </span>
                            )}
                          </div>
                        </td>
                        <td className="py-3.5 text-right">
                          <div className="inline-flex items-center gap-1.5 flex-wrap justify-end">
                            <button
                              type="button"
                              disabled={busyCertId === c.id}
                              onClick={() => deployCert(c, { deploy_nodes: true })}
                              className="px-2.5 py-1.5 rounded-lg m-subtle text-xs font-medium hover:opacity-85 inline-flex items-center gap-1 cursor-pointer"
                              title={tr('推送最新 PEM 至所有匹配此域名的节点', 'Push the latest PEM to all nodes matching this domain')}
                            >
                              <Rocket className="w-3.5 h-3.5" />
                              {tr('推送节点', 'Deploy to nodes')}
                            </button>
                            <button
                              type="button"
                              onClick={() => openPemViewer(c)}
                              className="p-1.5 rounded-lg m-subtle hover:opacity-85 cursor-pointer"
                              title={tr('查看/复制证书 PEM', 'View / copy certificate PEM')}
                            >
                              <Eye className="w-3.5 h-3.5" />
                            </button>
                            {c.challenge_type !== 'upload' && (
                              <button
                                type="button"
                                disabled={busyCertId === c.id}
                                onClick={() => renewCert(c)}
                                className="p-1.5 rounded-lg m-subtle hover:opacity-85 cursor-pointer"
                                title={tr('立即 ACME 续期', 'Renew via ACME')}
                              >
                                <RefreshCw className={`w-3.5 h-3.5 ${busyCertId === c.id ? 'animate-spin' : ''}`} />
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() => deleteCert(c)}
                              className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                              title={tr('删除证书', 'Delete certificate')}
                            >
                              <Trash2 className="w-3.5 h-3.5" />
                            </button>
                          </div>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}

      {/* ==================== TAB 2: DNS PROVIDERS ==================== */}
      {tab === 'dns' && (
        <div className="m-card p-6 min-h-[520px] flex flex-col space-y-5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <div className="text-base font-bold">{tr('DNS 提供商', 'DNS providers')}</div>
              <div className="text-xs sm:text-[13px] m-muted mt-0.5">
                {tr('管理 DNS API 凭证，用于 DNS-01 验证免开 80 端口申请单域名及通配符（*.example.com）证书', 'DNS-01 uses provider API credentials to issue single-domain or wildcard (*.example.com) certificates without port 80.')}
              </div>
            </div>
            <button
              type="button"
              data-dns-open-add="true"
              onClick={() => {
                setEditingDNS(null)
                setPendingSelectDNSInApply(false)
                setDnsModalOpen(true)
              }}
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-full m-cocoa text-[13px] font-semibold hover:opacity-90 cursor-pointer"
            >
              <Plus className="w-4 h-4" />
              {tr('添加提供商', 'Add provider')}
            </button>
          </div>

          {dnsProviders.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center py-16 text-center space-y-3">
              <div className="w-14 h-14 rounded-2xl m-subtle flex items-center justify-center">
                <KeyRound className="w-6 h-6 m-muted" />
              </div>
              <div className="text-sm font-semibold">{tr('尚未添加 DNS 提供商凭证', 'No DNS provider credentials yet')}</div>
              <div className="text-xs m-muted max-w-md">
                {tr('支持 Cloudflare、阿里云 DNS、腾讯云 DNS、DNSPod、NameSilo 与 GoDaddy。添加后申请通配符证书无需开放 80 端口，也不会与已有 Nginx 冲突。', 'Supports Cloudflare, Alibaba Cloud DNS, Tencent Cloud DNS, DNSPod, NameSilo and GoDaddy. Wildcard issuance requires no access to port 80 and won\'t conflict with Nginx.')}
              </div>
              <button
                type="button"
                onClick={() => {
                  setEditingDNS(null)
                  setDnsModalOpen(true)
                }}
                className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer"
              >
                {tr('+ 添加第一个 DNS 提供商', '+ Add your first DNS provider')}
              </button>
            </div>
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
              {dnsProviders.map((prov) => {
                const meta = DNS_PROVIDER_META[prov.provider_type] || {
                  label: prov.provider_type,
                  badge: 'DNS',
                  fields: [],
                }
                return (
                  <div
                    key={prov.id}
                    className="p-5 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-4"
                  >
                    <div className="space-y-2.5">
                      <div className="flex items-start justify-between gap-2">
                        <div>
                          <div className="text-sm font-bold">{prov.name}</div>
                          <div className="flex items-center gap-1.5 mt-1">
                            <span className="px-2 py-0.5 rounded-full text-[11px] font-semibold m-teal-pill">
                              {meta.label}
                            </span>
                            <span className="text-[11px] m-muted">{meta.badge}</span>
                          </div>
                        </div>
                        <div className="flex items-center gap-1">
                          <button
                            type="button"
                            onClick={() => {
                              setEditingDNS(prov)
                              setPendingSelectDNSInApply(false)
                              setDnsModalOpen(true)
                            }}
                            className="px-2.5 py-1 rounded-lg m-card border m-border text-xs hover:opacity-85 cursor-pointer"
                          >
                            {tr('编辑', 'Edit')}
                          </button>
                          <button
                            type="button"
                            onClick={() => deleteDNSProvider(prov)}
                            className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                            title={tr('删除', 'Delete')}
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                          </button>
                        </div>
                      </div>
                      <div className="space-y-1 pt-2 border-t m-border text-xs">
                        {Object.entries(prov.masked_credentials || {}).map(([k, v]) => (
                          <div key={k} className="flex items-center justify-between gap-2">
                            <span className="m-muted font-mono text-[11px]">{k}</span>
                            <span className="font-mono text-[11px]">{v || '-'}</span>
                          </div>
                        ))}
                      </div>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}

      {/* ==================== TAB 3: DOMAIN ACCESS & HTTPS SWITCH (MERGED IMAGE 9) ==================== */}
      {tab === 'domain_access' && (
        <div className="space-y-5 min-h-[520px]">
          {/* Section 1: Crystal-clear 3-Mode Comparison Cards (Answering Mode A vs B vs C!) */}
          <div className="m-card p-6 space-y-4">
            <div>
              <div className="text-base font-bold flex items-center gap-2">
                <Globe className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                <span>{tr('第一步：选择面板域名 HTTPS 接入模式（三种模式核心区别一目了然）', 'Step 1. Choose how the panel handles HTTPS')}</span>
              </div>
              <div className="text-xs sm:text-[13px] m-muted mt-1">
                {tr('根据您的 VPS 是否已安装 Nginx / 宝塔 / Caddy，以及是否需要与 VLESS-REALITY 共享 443 端口进行选择。', 'Choose based on whether you already use Nginx, aaPanel or Caddy and whether VLESS-REALITY needs to share port 443.')}
              </div>
            </div>

            <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
              {(
                [
                  {
                    id: 'mode_a',
                    title: tr('模式 A · 独立主控 Auto-HTTPS', 'Mode A · Standalone automatic HTTPS'),
                    tag: tr('新机直装推荐', 'Best for new servers'),
                    fit: tr('适合没有安装 Nginx / 宝塔、80 & 443 端口空闲的干净 VPS。', 'For clean servers with no Nginx or aaPanel and both ports 80 and 443 available.'),
                    how: tr('W-UI 直接接管 443 端口自动签发并续期 HTTPS 证书，访问 https://你的域名/秘密路径 即可登录。', 'W-UI listens on port 443 and issues and renews HTTPS certificates automatically. Sign in at https://your-domain/admin-path.'),
                    diff: tr('独占 443 给面板网站（代理节点请使用其他端口，如 8443 / 20543）。', 'Reserves port 443 for the panel. Use another port for proxy nodes, e.g. 8443 or 20543.'),
                  },
                  {
                    id: 'mode_b_external_nginx',
                    title: tr('模式 B · 外部 Nginx / 宝塔 / Caddy 反代', 'Mode B · Nginx / aaPanel / Caddy reverse proxy'),
                    tag: tr('已有网站/宝塔必选', 'For existing websites or aaPanel'),
                    fit: tr('适合 VPS 上已经跑着 Nginx / 宝塔 / 1Panel（80/443 已被占用）的环境。', 'For servers already running Nginx, aaPanel or 1Panel on ports 80 and 443.'),
                    how: tr('W-UI 保持监听当前高端口（:{0}），由您的 Nginx/宝塔配置证书并反代到本机 W-UI（下方提供一键复制配置）。', 'W-UI stays on its current port (:{0}). Configure your certificate in Nginx or aaPanel and proxy requests to W-UI using the example below.', currentPort),
                    diff: tr('绝不抢占 80/443，完全不影响您已有的建站或宝塔服务。', 'Ports 80 and 443 remain available to your existing web server or aaPanel.'),
                  },
                  {
                    id: 'mode_c',
                    title: tr('模式 C · 443 端口 SNI 分流复用', 'Mode C · Share port 443 using SNI'),
                    tag: tr('最隐蔽单端口', 'Single port'),
                    fit: tr('无 Nginx，且希望「面板 HTTPS 网站」与「VLESS-REALITY 代理」共用 443 端口。', 'For servers without Nginx where the HTTPS panel and VLESS-REALITY share port 443.'),
                    how: tr('W-UI 在 443 前置无解密 SNI 分流器：匹配探针/面板域名走内置 HTTPS，其余伪装 SNI（如 aws.amazon.com）透传给 Xray REALITY。', 'W-UI routes connections by SNI on port 443 without decrypting them. Panel and monitoring domains use built-in HTTPS. Other names (e.g. aws.amazon.com) pass through to Xray REALITY.'),
                    diff: tr('与模式 A 的区别：模式 A 独占 443；模式 C 让 443 同时承载面板与 REALITY 节点！', 'Mode A reserves port 443 for the panel. Mode C shares it with REALITY nodes.'),
                  },
                ] as const
              ).map((m) => {
                const active = ingressMode === m.id
                return (
                  <button
                    key={m.id}
                    type="button"
                    data-ingress-card={m.id}
                    onClick={() => setVal('ingress_mode', m.id)}
                    className={`p-5 rounded-2xl border text-left transition flex flex-col justify-between gap-3 cursor-pointer ${
                      active
                        ? 'border-[var(--m-cocoa)] m-subtle shadow-sm ring-2 ring-[var(--m-cocoa)]/20'
                        : 'm-border hover:opacity-90'
                    }`}
                  >
                    <div className="space-y-2">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-sm font-bold">{m.title}</span>
                        <span className={`px-2 py-0.5 rounded-full text-[11px] font-semibold shrink-0 ${active ? 'm-cocoa' : 'm-teal-pill'}`}>
                          {m.tag}
                        </span>
                      </div>
                      <p className="text-xs m-muted leading-relaxed m-0">
                        <strong style={{ color: 'var(--m-text)' }}>{tr('适用场景：', 'Use when:')}</strong>
                        {m.fit}
                      </p>
                      <p className="text-xs m-muted leading-relaxed m-0">
                        <strong style={{ color: 'var(--m-text)' }}>{tr('工作原理：', 'How it works:')}</strong>
                        {m.how}
                      </p>
                    </div>
                    <div className="pt-2.5 border-t m-border text-[11px] leading-relaxed" style={{ color: 'var(--m-cocoa)' }}>
                      {m.diff}
                    </div>
                  </button>
                )
              })}
            </div>
          </div>

          {/* Section 2 & 3: Domain Binding + SSL Certificate & One-Click HTTPS Enable + Live URL Preview */}
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
            <div className="xl:col-span-7 space-y-5">
            <div className="m-card p-6 space-y-5">
              <div>
                <div className="text-base font-bold flex items-center gap-2">
                  <Lock className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                  <span>{tr('第二步：绑定域名与三区隔离路径（单域名伪装 / 双域名隔离）', 'Step 2. Configure domains and separate access paths')}</span>
                </div>
                <div className="text-xs sm:text-[13px] m-muted mt-1">
                  {tr('所有未命中合法路径的扫描请求均返回空壳 404，零暴露面板特征。留空域名时保持当前 IP:端口直连可用。', 'Requests to unknown paths receive an empty 404. Leave the domains blank to keep direct access by IP and port.')}
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="sm:col-span-2">
                  <label className="block text-[13px] font-medium mb-1.5">
                    {tr('公共探针域名 (Probe Domain · 必填才能开启域名访问)', 'Public monitoring domain (required for domain access)')}
                  </label>
                  <div className="flex gap-2">
                    <input
                      className="m-input flex-1 font-mono"
                      value={settings.probe_domain || ''}
                      onChange={(e) => setVal('probe_domain', e.target.value)}
                      placeholder={tr('例如: status.example.com（先将 A/AAAA 记录指向本机 IP）', 'e.g. status.example.com (point its A/AAAA records to this server first)')}
                    />
                    <button
                      type="button"
                      disabled={checkingDNS}
                      onClick={() => checkDomainDNS(settings.probe_domain || settings.panel_domain || '')}
                      className="px-4 py-2 rounded-xl m-teal-pill text-xs font-semibold inline-flex items-center gap-1.5 whitespace-nowrap cursor-pointer disabled:opacity-50"
                    >
                      <SearchCheck className="w-4 h-4" />
                      {checkingDNS ? tr('检测中...', 'Checking…') : tr('检测 DNS 解析', 'Check DNS')}
                    </button>
                  </div>
                </div>

                {dnsCheckRes && (
                  <div
                    className={`sm:col-span-2 p-3.5 rounded-xl text-xs flex items-start gap-2.5 ${
                      dnsCheckRes.matched_master && !dnsCheckRes.is_cloudflare
                        ? 'm-teal-pill'
                        : 'm-amber-pill'
                    }`}
                  >
                    {dnsCheckRes.matched_master && !dnsCheckRes.is_cloudflare ? (
                      <CheckCircle2 className="w-4 h-4 shrink-0 mt-0.5" />
                    ) : (
                      <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                    )}
                    <div className="space-y-1">
                      <div className="font-semibold">{dnsCheckRes.message}</div>
                      <div className="font-mono text-[11px] opacity-85">
                        {tr('DNS 解析:', 'DNS:')} {dnsCheckRes.resolved_ips?.join(', ') || tr('无记录', 'No records')} {tr('· 主控 IPv4:', '· Panel IPv4:')} {dnsCheckRes.master_ipv4 || tr('未上报', 'Not reported')}
                      </div>
                    </div>
                  </div>
                )}

                <div className="sm:col-span-2">
                  <label className="block text-[13px] font-medium mb-1.5">
                    {tr('管理与订阅独立域名 (Panel Domain · 选填)', 'Separate domain for administration and subscriptions (optional)')}
                  </label>
                  <input
                    className="m-input w-full font-mono"
                    value={settings.panel_domain || ''}
                    onChange={(e) => setVal('panel_domain', e.target.value)}
                    placeholder={tr('留空 = 单域名伪装模式（共用探针域名）；填独立子域如 panel.example.com = 双域名严格隔离', 'Leave blank to share the monitoring domain, or enter a subdomain such as panel.example.com to keep them separate.')}
                  />
                </div>

                <div>
                  <label className="block text-[13px] font-medium mb-1.5">{tr('管理后台安全路径 (AdminPath)', 'Admin path (AdminPath)')}</label>
                  <div className="flex gap-2">
                    <input
                      className="m-input flex-1 font-mono"
                      value={settings.admin_path || ''}
                      onChange={(e) => setVal('admin_path', e.target.value)}
                    />
                    <button
                      type="button"
                      onClick={() => setVal('admin_path', randomSecretPath('w'))}
                      className="px-3 rounded-xl m-subtle hover:opacity-80 cursor-pointer"
                      title={tr('随机生成新安全路径', 'Generate a random admin path')}
                    >
                      <RefreshCw className="w-4 h-4" />
                    </button>
                  </div>
                </div>

                <div>
                  <label className="block text-[13px] font-medium mb-1.5">{tr('好友自助门户路径 (UserPath)', 'User portal path (UserPath)')}</label>
                  <div className="flex gap-2">
                    <input
                      className="m-input flex-1 font-mono"
                      value={settings.user_path || ''}
                      onChange={(e) => setVal('user_path', e.target.value)}
                    />
                    <button
                      type="button"
                      onClick={() => setVal('user_path', randomSecretPath('u'))}
                      className="px-3 rounded-xl m-subtle hover:opacity-80 cursor-pointer"
                      title={tr('随机生成新门户路径', 'Generate a random portal path')}
                    >
                      <RefreshCw className="w-4 h-4" />
                    </button>
                  </div>
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 pt-2 border-t m-border">
                <div className="text-xs m-muted">
                  {tr('提示：填入域名并保存后，请直接完成下方「第三步」申请证书并开启 HTTPS；留空域名时保持原 IP:端口访问。', 'After saving a domain, complete step 3 to issue a certificate and enable HTTPS. Leave it blank to keep the existing IP and port.')}
                </div>
                <button
                  type="button"
                  disabled={savingDomain}
                  onClick={saveDomainRouting}
                  className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl m-cocoa text-[13px] font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                >
                  <Save className="w-4 h-4" />
                  {savingDomain ? tr('重载中...', 'Reloading…') : tr('保存域名与路径', 'Save domains and paths')}
                </button>
              </div>
            </div>

            {/* Step 3: Direct Certificate Application / Upload & One-Click HTTPS Activation */}
            <div className="m-card p-6 space-y-5" data-https-step3="true">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div>
                  <div className="text-base font-bold flex items-center gap-2">
                    <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                    <span>{tr('第三步：配置 SSL 证书并开启 HTTPS 访问', 'Step 3. Configure an SSL certificate and enable HTTPS')}</span>
                  </div>
                  <div className="text-xs sm:text-[13px] m-muted mt-1">
                    {tr('在此直接为已绑定域名申请 / 上传 SSL 证书，并一键热启动内置 HTTPS 监听（无需重启服务器或手改命令行）。', 'Request or upload a certificate for your domain and start built-in HTTPS without restarting the server or editing commands.')}
                  </div>
                </div>
                <span
                  data-https-live-badge="true"
                  className={`px-3 py-1 rounded-full text-xs font-semibold shrink-0 ${
                    ingressMode === 'mode_b_external_nginx'
                      ? externalHTTPS
                        ? 'm-teal-pill'
                        : 'm-amber-pill'
                      : httpsStatus?.active
                        ? 'm-teal-pill'
                        : 'm-amber-pill'
                  }`}
                >
                  {ingressMode === 'mode_b_external_nginx'
                    ? externalHTTPS
                      ? tr('外部反代 HTTPS 已标记启用', 'External HTTPS enabled')
                      : tr('待配置外部反代 HTTPS', 'External HTTPS configuration pending')
                    : httpsStatus?.active
                      ? tr('内置 HTTPS 运行中 ({0})', 'Built-in HTTPS active ({0})', httpsStatus.https_addr)
                      : tr('内置 HTTPS 尚未开启', 'Built-in HTTPS off')}
                </span>
              </div>

              {/* 3-Item Live Readiness Strip */}
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">{tr('1. 面板域名', '1. Panel domain')}</div>
                  <div className="font-semibold font-mono truncate">
                    {effPanelDom || tr('尚未填写域名', 'No domain entered')}
                  </div>
                  <div className="text-[11px]" style={{ color: effPanelDom ? 'var(--m-teal)' : 'var(--m-amber)' }}>
                    {effPanelDom ? tr('已配置目标域名', 'Domain set') : tr('请先在上方第二步填写', 'Enter a domain in step 2 first')}
                  </div>
                </div>

                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">{tr('2. SSL 证书匹配', '2. SSL certificate')}</div>
                  <div className="font-semibold truncate">
                    {matchedPanelCert
                      ? tr('{0}（剩 {1} 天）', '{0} ({1} days left)', matchedPanelCert.domain, matchedPanelCert.days_left)
                      : httpsStatus?.cert_ready
                        ? tr('已就绪 ({0})', 'Ready ({0})', httpsStatus.matched_cert_domain || 'ACME')
                        : tr('未找到覆盖此域名的证书', 'No certificate covers this domain')}
                  </div>
                  <div
                    className="text-[11px]"
                    style={{ color: matchedPanelCert || httpsStatus?.cert_ready ? 'var(--m-teal)' : 'var(--m-amber)' }}
                  >
                    {matchedPanelCert || httpsStatus?.cert_ready
                      ? tr('证书已就绪，可直接开启 HTTPS', 'Certificate ready. You can enable HTTPS.')
                      : tr('点击下方按钮一键申请或上传', 'Use the buttons below to request or upload a certificate')}
                  </div>
                </div>

                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">{tr('3. 443 端口 / 接入方式', '3. Port 443 / access mode')}</div>
                  <div className="font-semibold truncate">
                    {ingressMode === 'mode_b_external_nginx'
                      ? tr('外部 Nginx / 宝塔 / Caddy', 'External Nginx / aaPanel / Caddy')
                      : httpsStatus?.active
                        ? tr('W-UI 监听 {0}', 'W-UI listening on {0}', httpsStatus.https_addr)
                        : httpsStatus?.port_443_busy
                          ? tr('443 已被其他服务占用', 'Another service is using port 443')
                          : tr('443 空闲，可直开内置 HTTPS', 'Port 443 is available for built-in HTTPS')}
                  </div>
                  <div
                    className="text-[11px]"
                    style={{
                      color:
                        httpsStatus?.active || ingressMode === 'mode_b_external_nginx'
                          ? 'var(--m-teal)'
                          : httpsStatus?.port_443_busy
                            ? 'var(--m-amber)'
                            : 'var(--m-muted)',
                    }}
                  >
                    {ingressMode === 'mode_b_external_nginx'
                      ? tr('由外部反代接管 443，不冲突', 'External proxy handles port 443 without conflict')
                      : httpsStatus?.port_443_busy && !httpsStatus?.active
                        ? tr('建议切换模式 B 或改用 :8443', 'Switch to Mode B or use :8443')
                        : tr('支持随时热开关，原端口不断连', 'Toggle at any time without interrupting the original port')}
                  </div>
                </div>
              </div>

              {/* Direct Cert Apply / Upload Actions RIGHT INSIDE Step 3 */}
              <div className="p-4 rounded-2xl border m-border flex flex-wrap items-center justify-between gap-3">
                <div className="space-y-0.5">
                  <div className="text-[13px] font-semibold">
                    {matchedPanelCert
                      ? tr('已检测到匹配证书：{0}', 'Matching certificate found: {0}', matchedPanelCert.domain)
                      : effPanelDom
                        ? tr('为 {0} 申请或上传 SSL 证书', 'Request or upload an SSL certificate for {0}', effPanelDom)
                        : tr('申请或上传面板 SSL/TLS 证书', 'Request or upload a panel SSL/TLS certificate')}
                  </div>
                  <div className="text-xs m-muted">
                    {matchedPanelCert
                      ? tr('证书已自动加载到内存证书池，您也可以随时重新签发泛域名证书或更换 PEM。', 'Certificate loaded into memory. You can reissue a wildcard certificate or replace the PEM at any time.')
                      : tr('支持 Let’s Encrypt / ZeroSSL / Google CA，配置 DNS 提供商后免开 80 端口即可签发通配符证书。', 'Supports Let\'s Encrypt, ZeroSSL and Google CA. Set up a DNS provider to issue wildcard certificates without opening port 80.')}
                  </div>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    data-step3-apply-cert="true"
                    onClick={() => {
                      setApplyInitialDomain(effPanelDom || '')
                      setApplyOpen(true)
                    }}
                    className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa text-xs font-semibold hover:opacity-90 cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    {effPanelDom ? tr('为 {0} 申请证书', 'Request a certificate for {0}', effPanelDom) : tr('立即申请 ACME 证书', 'Request ACME certificate now')}
                  </button>
                  <button
                    type="button"
                    data-step3-upload-cert="true"
                    onClick={() => setUploadOpen(true)}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl m-subtle border m-border text-xs font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Upload className="w-3.5 h-3.5" />
                    {tr('上传已有证书 PEM', 'Upload existing PEM certificate')}
                  </button>
                </div>
              </div>

              {/* Port 443 Conflict Banner when Mode A / C selected on a machine already running Nginx/Caddy */}
              {ingressMode !== 'mode_b_external_nginx' && httpsStatus?.port_443_busy && !httpsStatus?.active && (
                <div className="p-3.5 rounded-xl m-amber-pill text-xs flex flex-wrap items-center justify-between gap-3">
                  <div className="flex items-start gap-2 flex-1 min-w-[240px]">
                    <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                    <div>
                      <div className="font-semibold">{tr('检测到本机 443 端口已被其他服务（如 Nginx / 宝塔 / Caddy）占用', 'Another service such as Nginx, aaPanel or Caddy is using port 443')}</div>
                      <div className="opacity-90 mt-0.5">
                        {tr('若本机已跑网站，建议一键切到「模式 B · 外部反代」（零冲突）；若想由 W-UI 独立提供 HTTPS，可将下方监听端口改为如', 'If you host a website, switch to Mode B to avoid conflicts. To use W-UI\'s built-in HTTPS, change the listening port below, e.g.')} <span className="font-mono font-semibold">:8443</span>。
                      </div>
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => setVal('ingress_mode', 'mode_b_external_nginx')}
                    className="px-3.5 py-1.5 rounded-lg m-cocoa text-xs font-semibold whitespace-nowrap cursor-pointer"
                  >
                    {tr('一键切换为模式 B', 'Switch to Mode B')}
                  </button>
                </div>
              )}

              {/* Built-In HTTPS Runtime Controls (Mode A / Mode C) OR Mode B Guide */}
              {ingressMode === 'mode_b_external_nginx' ? (
                <div className="p-4 rounded-2xl m-subtle flex flex-wrap items-center justify-between gap-3 text-xs">
                  <div className="space-y-1 flex-1 min-w-[240px]">
                    <div className="font-semibold text-[13px]">{tr('模式 B · 外部 Nginx / 宝塔 / Caddy 反代开启方式', 'Mode B · External Nginx / aaPanel / Caddy reverse proxy')}</div>
                    <div className="m-muted leading-relaxed">
                      {tr('W-UI 继续稳健监听本机端口', 'W-UI keeps listening on local port')} <span className="font-mono">:{currentPort}</span>{tr('；复制右侧「模式 B 现成反代配置」粘贴到您的站点并配置好证书，即可通过', '. Apply the Mode B proxy configuration on the right and configure your certificate to open')} <span className="font-mono">https://</span> {tr('访问管理面板。', 'in your browser.')}
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => toggleExternalHTTPS(!externalHTTPS)}
                    className={`px-4 py-2 rounded-xl text-xs font-semibold cursor-pointer ${
                      externalHTTPS ? 'm-teal-pill' : 'm-cocoa'
                    }`}
                  >
                    {externalHTTPS ? tr('已标记外部 HTTPS 就绪', 'External HTTPS marked ready') : tr('标记外部反代 HTTPS 已就绪', 'Mark external proxy HTTPS as ready')}
                  </button>
                </div>
              ) : (
                <div className="flex flex-wrap items-end justify-between gap-3 pt-1">
                  <div className="w-56">
                    <label className="block text-xs m-muted mb-1.5">{tr('内置 HTTPS 监听地址（默认 :443）', 'Built-in HTTPS listen address (default :443)')}</label>
                    <input
                      data-step3-https-addr="true"
                      className="m-input w-full font-mono"
                      value={httpsAddrInput}
                      onChange={(e) => setHttpsAddrInput(e.target.value)}
                      placeholder={tr(':443 或 :8443', ':443 or :8443')}
                    />
                  </div>
                  <div className="flex flex-wrap items-center gap-2.5">
                    {httpsStatus?.active && (
                      <button
                        type="button"
                        data-step3-disable-https="true"
                        disabled={togglingHTTPS}
                        onClick={disableBuiltinHTTPS}
                        className="px-4 py-2.5 rounded-xl m-subtle border m-border text-[13px] font-medium hover:opacity-85 disabled:opacity-50 cursor-pointer"
                      >
                        {tr('停止内置 HTTPS', 'Stop built-in HTTPS')}
                      </button>
                    )}
                    <button
                      type="button"
                      data-step3-enable-https="true"
                      disabled={togglingHTTPS}
                      onClick={enableBuiltinHTTPS}
                      className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl m-cocoa text-[13px] font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                    >
                      <Lock className="w-4 h-4" />
                      {togglingHTTPS
                        ? tr('正在启动 HTTPS...', 'Starting HTTPS…')
                        : httpsStatus?.active
                          ? tr('重新应用并热重载 HTTPS', 'Apply and reload HTTPS')
                          : tr('立即开启内置 HTTPS 服务', 'Enable built-in HTTPS')}
                    </button>
                  </div>
                </div>
              )}

              {httpsStatus?.last_error && !httpsStatus.active && (
                <div className="p-3 rounded-xl bg-red-500/10 border border-red-400/35 text-xs text-red-600 dark:text-red-300">
                  {tr('上次启动提示：', 'Last startup message:')} {httpsStatus.last_error}
                </div>
              )}
            </div>
            </div>

            {/* Right Column: Live Switched Login URLs Preview + Mode B Reverse Proxy Config */}
            <div className="xl:col-span-5 space-y-5">
              <div className="m-card p-6 space-y-4">
                <div className="text-base font-bold flex items-center gap-2">
                  <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                  <span>{tr('切换后的域名登录入口实时预览', 'Preview new sign-in URLs')}</span>
                </div>
                <div className="text-xs m-muted">
                  {previewUrls.hasDomain
                    ? tr('保存域名并完成「第三步」证书与 HTTPS 开启后，使用下方 3 个 HTTPS 链接登录，务必提前收藏：', 'After saving your domain and enabling HTTPS in step 3, use the three HTTPS links below. Bookmark them first.')
                    : tr('尚未填写域名，当前仍使用 IP:端口访问；在左侧填入域名后此处将自动生成您的新 HTTPS 网址：', 'No domain entered. Access still uses IP and port. Enter a domain on the left to preview your new HTTPS URLs.')}
                </div>

                <div className="space-y-2.5">
                  {(
                    [
                      { key: 'admin', label: tr('管理后台登录地址', 'Admin sign-in URL'), url: previewUrls.admin, pill: 'm-rose-pill' },
                      { key: 'probe', label: tr('公共探针首页 (对外伪装)', 'Public monitoring homepage'), url: previewUrls.probe, pill: 'm-teal-pill' },
                      { key: 'user', label: tr('好友订阅自助门户', 'User subscription portal'), url: previewUrls.user, pill: 'm-violet-pill' },
                    ] as const
                  ).map((row) => (
                    <div key={row.key} className="p-3 rounded-xl m-subtle space-y-1.5">
                      <div className="flex items-center justify-between gap-2">
                        <span className={`px-2 py-0.5 rounded-full text-[11px] font-semibold ${row.pill}`}>
                          {row.label}
                        </span>
                        <button
                          type="button"
                          onClick={() => copyText(row.url, `url-${row.key}`, tr('已复制 {0}', 'Copied {0}', row.label))}
                          className="inline-flex items-center gap-1 text-xs m-muted hover:opacity-80 cursor-pointer"
                        >
                          {copiedKey === `url-${row.key}` ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
                          {tr('复制', 'Copy')}
                        </button>
                      </div>
                      <div className="font-mono text-xs break-all select-all">{row.url}</div>
                    </div>
                  ))}
                </div>

                {/* Quick Checklist for switching from IP to Domain */}
                <div className="p-3.5 rounded-xl border m-border text-xs space-y-1.5 m-muted">
                  <div className="font-semibold" style={{ color: 'var(--m-text)' }}>
                    {tr('从 IP 切换为域名 HTTPS 登录 3 步走：', 'Switch from IP to HTTPS with a domain in three steps:')}
                  </div>
                  <div>{tr('1. 在域名商添加 A/AAAA 解析指向本机 IP，在左侧「第二步」点「检测 DNS 解析」并保存。', '1. Point the domain\'s A/AAAA records to this server\'s IP. In step 2, click “Check DNS” and save.')}</div>
                  <div>
                    2. {ingressMode === 'mode_b_external_nginx'
                      ? tr('在 Nginx / 宝塔站点配置 SSL 证书并粘贴下方反代代码，或点左侧按钮申请证书后导出 PEM。', 'Set up the SSL certificate in Nginx or aaPanel and paste the proxy configuration below. You can also request a certificate on the left and export its PEM.')
                      : tr('直接在左侧「第三步」点「申请证书」（或上传证书 PEM），确认证书显示就绪。', 'In step 3, request a certificate or upload a PEM. Check that it shows as ready.')}
                  </div>
                  <div>
                    3. {ingressMode === 'mode_b_external_nginx'
                      ? tr('重载 Nginx/Caddy 后，直接用上方「管理后台登录地址」打开 HTTPS 控制台！', 'Reload Nginx or Caddy, then open the admin sign-in URL above to use the HTTPS panel.')
                      : tr('点击左侧「立即开启内置 HTTPS 服务」热启动监听，然后用上方 HTTPS 网址登录！', 'Click “Enable built-in HTTPS” on the left, then sign in using the HTTPS URL above.')}
                  </div>
                </div>
              </div>

              {ingressMode === 'mode_b_external_nginx' && (
                <div className="m-card p-5 space-y-3">
                  <div className="flex items-center justify-between gap-2">
                    <div className="text-sm font-bold flex items-center gap-1.5">
                      <Server className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
                      <span>{tr('模式 B 现成反代配置（一键复制）', 'Mode B reverse proxy configuration')}</span>
                    </div>
                    <div className="inline-flex p-0.5 rounded-xl m-subtle text-xs">
                      <button
                        type="button"
                        onClick={() => setProxyTplKind('nginx')}
                        className={`px-2.5 py-1 rounded-lg font-medium cursor-pointer ${proxyTplKind === 'nginx' ? 'm-cocoa' : 'm-muted'}`}
                      >
                        {tr('Nginx / 宝塔', 'Nginx / aaPanel')}
                      </button>
                      <button
                        type="button"
                        onClick={() => setProxyTplKind('caddy')}
                        className={`px-2.5 py-1 rounded-lg font-medium cursor-pointer ${proxyTplKind === 'caddy' ? 'm-cocoa' : 'm-muted'}`}
                      >
                        Caddy
                      </button>
                    </div>
                  </div>
                  <pre className="rounded-xl p-3.5 text-[11px] font-mono overflow-x-auto bg-[#1b1714] text-[#f3e9df] leading-relaxed skin-dark-scroll">
                    {proxyTplKind === 'nginx' ? nginxConfigSnippet : caddyConfigSnippet}
                  </pre>
                  <div className="rounded-xl p-3 text-[11px] m-subtle border m-border leading-relaxed">
                    <span className="font-semibold">{tr('反代可信来源配置：', 'Trusted proxies:')}</span>
                    {tr('请在主控环境变量或启动参数中登记直连反代 IP（本机反代模板为', 'Register the directly connected proxy\'s IP in the panel\'s environment or startup arguments (the local proxy template uses')} <code className="font-mono">WUI_TRUSTED_HTTPS_PROXIES=127.0.0.1</code>{tr('）：systemd 写入', '). For systemd, add it to')} <code className="font-mono">/etc/w-ui/master.env</code>{tr('，OpenRC 在', '. For OpenRC, use')} <code className="font-mono">/etc/conf.d/w-ui-master</code> {tr('中', 'in progress')} <code className="font-mono">export</code>{tr('，Docker Compose 在环境文件中设置。', '. For Docker Compose, set it in the environment file.')}
                  </div>
                  <button
                    type="button"
                    onClick={() =>
                      copyText(
                        proxyTplKind === 'nginx' ? nginxConfigSnippet : caddyConfigSnippet,
                        'proxy-tpl',
                        tr('已复制 {0} 反代配置', 'Copied {0} proxy configuration', proxyTplKind.toUpperCase())
                      )
                    }
                    className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Copy className="w-3.5 h-3.5" />
                    {tr('一键复制', 'Copy')} {proxyTplKind === 'nginx' ? tr('Nginx / 宝塔', 'Nginx / aaPanel') : 'Caddy'} {tr('配置', 'Configure')}
                  </button>
                </div>
              )}
            </div>
          </div>
        </div>
      )}

      {/* ==================== MODAL 1: APPLY SSL/TLS CERTIFICATE (SCREENSHOT 5) ==================== */}
      {applyOpen && (
        <ApplyCertModal
          initialDomain={applyInitialDomain}
          dnsProviders={dnsProviders}
          autoSelectedDNSID={autoSelectedDNSID}
          notify={notify}
          onOpenAddDNS={() => {
            setEditingDNS(null)
            setPendingSelectDNSInApply(true)
            setDnsModalOpen(true)
          }}
          onClose={() => {
            setApplyOpen(false)
            setApplyInitialDomain('')
            setAutoSelectedDNSID(0)
            setPendingSelectDNSInApply(false)
          }}
          onIssued={() => {
            setApplyOpen(false)
            setApplyInitialDomain('')
            setAutoSelectedDNSID(0)
            setPendingSelectDNSInApply(false)
            loadAll()
          }}
        />
      )}

      {/* ==================== MODAL 2: UPLOAD CERTIFICATE (SCREENSHOT 6) ==================== */}
      {uploadOpen && (
        <UploadCertModal
          certAPIToken={certAPIToken}
          onRotateToken={async () => {
            try {
              const res = await apiFetch<{ cert_api_token: string }>('./api/certs/rotate-api-token', { method: 'POST' })
              setCertAPIToken(res.cert_api_token)
              notify(tr('API Token 已轮换更新', 'API token rotated'))
            } catch (err: any) {
              notify(err.message, 'err')
            }
          }}
          notify={notify}
          onClose={() => setUploadOpen(false)}
          onUploaded={() => {
            setUploadOpen(false)
            loadAll()
          }}
        />
      )}

      {/* ==================== MODAL 3: ADD / EDIT DNS PROVIDER (SCREENSHOT 7 & 8) ==================== */}
      {dnsModalOpen && (
        <DNSProviderModal
          existing={editingDNS}
          notify={notify}
          onClose={() => {
            setDnsModalOpen(false)
            setEditingDNS(null)
          }}
          onSaved={(createdId) => {
            setDnsModalOpen(false)
            setEditingDNS(null)
            if (pendingSelectDNSInApply && createdId) {
              setAutoSelectedDNSID(createdId)
              setPendingSelectDNSInApply(false)
            }
            loadAll()
          }}
        />
      )}

      {/* ==================== MODAL 4: PEM VIEWER ==================== */}
      {pemViewer && (
        <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
          <div className="m-card w-full max-w-3xl h-[min(82vh,680px)] flex flex-col overflow-hidden">
            <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
              <div>
                <div className="text-base font-bold font-mono">{pemViewer.domain}</div>
                <div className="text-xs m-muted font-mono">SHA-256: {pemViewer.sha256}</div>
              </div>
              <button type="button" onClick={() => setPemViewer(null)} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4">
              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <span className="text-xs font-semibold">{tr('证书链 PEM (fullchain.pem)', 'Certificate chain PEM (fullchain.pem)')}</span>
                  <button
                    type="button"
                    onClick={() => copyText(pemViewer.cert_pem, 'pem-cert', tr('已复制证书 PEM', 'Certificate PEM copied'))}
                    className="text-xs m-teal-pill px-2.5 py-0.5 rounded-full cursor-pointer"
                  >
                    {tr('复制证书', 'Copy certificate')}
                  </button>
                </div>
                <textarea readOnly rows={8} className="m-input w-full font-mono text-[11px]" value={pemViewer.cert_pem} />
              </div>
              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <span className="text-xs font-semibold">{tr('私钥 PEM (privkey.pem)', 'Private key PEM (privkey.pem)')}</span>
                  <button
                    type="button"
                    onClick={() => copyText(pemViewer.key_pem, 'pem-key', tr('已复制私钥 PEM', 'Private key PEM copied'))}
                    className="text-xs m-rose-pill px-2.5 py-0.5 rounded-full cursor-pointer"
                  >
                    {tr('复制私钥', 'Copy private key')}
                  </button>
                </div>
                <textarea readOnly rows={7} className="m-input w-full font-mono text-[11px]" value={pemViewer.key_pem} />
              </div>
            </div>
            <div className="px-6 py-3.5 border-t m-border flex justify-end shrink-0">
              <button type="button" onClick={() => setPemViewer(null)} className="px-5 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer">
                {tr('关闭', 'Close')}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

/* ==================== APPLY SSL/TLS CERTIFICATE MODAL (Matches Screenshot 5) ==================== */
