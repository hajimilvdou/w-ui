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
      notify(err.message || '加载证书与域名配置失败', 'err')
    } finally {
      setLoading(false)
      setLoaded(true)
    }
  }, [notify])

  useEffect(() => {
    loadAll()
  }, [loadAll])

  const copyText = async (text: string, key: string, msg = '已复制到剪贴板') => {
    const ok = await copyToClipboard(text)
    if (!ok) {
      notify('复制失败，请手动选中复制', 'err')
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
          ? '已开启「外部已配 HTTPS/反代」(模式 B)，内置 80/443 自动申请已暂停'
          : '已关闭外部反代标记，恢复为 W-UI 内置自动 HTTPS 管理'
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
        notify(`已将 ${res.panel_bound_domain} 绑定为面板主域名并热加载证书`)
      } else {
        notify(`证书已热同步至 ${res.deployed_nodes} 个匹配节点（含主控 TLS 内存刷新）`)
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
      notify(`证书 ${cert.domain} 续期成功！有效期至 ${res.not_after}（剩余 ${res.days_left} 天）`)
      loadAll()
    } catch (err: any) {
      notify('续期失败: ' + err.message, 'err')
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
    if (!(await confirm({ title: '删除 SSL 证书', message: `确认删除证书「${cert.domain}」？删除不会影响已下发节点现有运行配置。`, confirmLabel: '确认删除', danger: true }))) return
    try {
      await apiFetch(`./api/certs/${cert.id}`, { method: 'DELETE' })
      notify('证书已移除')
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteDNSProvider = async (prov: DNSProviderRow) => {
    if (!(await confirm({ title: '删除 DNS 提供商', message: `确认删除 DNS 提供商「${prov.name}」？`, confirmLabel: '确认删除', danger: true }))) return
    try {
      await apiFetch(`./api/dns-providers/${prov.id}`, { method: 'DELETE' })
      notify('DNS 提供商已删除')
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
      notify('请先填写公共探针域名或管理面板域名', 'err')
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
            ? '域名与反代模式已保存！请将右侧 Nginx/Caddy 配置粘贴到您的反代站点即可用 HTTPS 访问'
            : '域名与路径已保存！请继续完成下方「第三步」申请证书并点击开启内置 HTTPS'
        )
      } else {
        notify('域名与路径设置已保存并热重载')
      }
      if (res?.admin_path && res.admin_path !== oldPath) {
        notify(`后台路径已切换为 ${res.admin_path}，正在跳转...`)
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
      notify('请先在「第二步」填写您的域名后再开启内置 HTTPS', 'err')
      return
    }
    setTogglingHTTPS(true)
    const oldPath = window.location.pathname.replace(/\/+$/, '')
    const desiredAdminPath = (settings.admin_path || '').trim()
    const willRotateAdminPath = Boolean(desiredAdminPath && desiredAdminPath.replace(/\/+$/, '') !== oldPath)
    try {
      // Save domain & TLS settings first WITHOUT rotating admin_path yet so ./api/certs/https/enable stays reachable
      await apiFetch('./api/settings', {
        method: 'PUT',
        body: JSON.stringify({
          ingress_mode: ingressMode,
          cert_external_https_proxy: ingressMode === 'mode_b_external_nginx' ? 'true' : 'false',
          probe_domain: pDom,
          panel_domain: mDom,
          user_path: (settings.user_path || '').trim(),
          https_listen_addr: httpsAddrInput.trim() || ':443',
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
      notify(res.message || '内置 HTTPS 服务已开启')
      // If user also edited admin_path, apply it AFTER enabling HTTPS and redirect cleanly
      if (willRotateAdminPath) {
        const pathRes = await apiFetch<{ admin_path?: string }>('./api/settings', {
          method: 'PUT',
          body: JSON.stringify({ admin_path: desiredAdminPath }),
        })
        if (pathRes?.admin_path && pathRes.admin_path !== oldPath) {
          notify(`后台路径已切换为 ${pathRes.admin_path}，正在跳转...`)
          setTimeout(() => {
            window.location.href = `${pathRes.admin_path}/`
          }, 1200)
          return
        }
      }
      await loadAll()
    } catch (err: any) {
      notify(err.message || '开启内置 HTTPS 失败', 'err')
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
      notify(res.message || '已停止内置 HTTPS 监听')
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
            <span>SSL/TLS 证书与域名管理</span>
          </div>
          <div className="text-xs sm:text-[13px] m-muted">
            管理 ACME 证书（支持通配符、DNS-01 / HTTP-01 验证、多 CA 与自动部署）、手动上传证书，以及面板域名 HTTPS 接入切换
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <label
            className="inline-flex items-center gap-2.5 px-3.5 py-2 rounded-full m-card text-xs sm:text-[13px] cursor-pointer select-none"
            title="开启表示前方已有 Nginx / 宝塔 / Caddy 接管 80/443 HTTPS 反代"
          >
            <ToggleSwitch
              checked={externalHTTPS}
              onChange={toggleExternalHTTPS}
              ariaLabel="外部已配 HTTPS/反代"
            />
            <span className="font-medium">外部已配 HTTPS/反代</span>
          </label>

          <button
            type="button"
            onClick={loadAll}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-full m-card text-xs sm:text-[13px] font-medium hover:opacity-85 cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            刷新
          </button>

          <button
            type="button"
            data-cert-open-apply="true"
            onClick={() => setApplyOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-full m-cocoa text-xs sm:text-[13px] font-semibold shadow-sm hover:opacity-90 cursor-pointer"
          >
            <Plus className="w-4 h-4" />
            申请证书
          </button>

          <button
            type="button"
            data-cert-open-upload="true"
            onClick={() => setUploadOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-full m-card border m-border text-xs sm:text-[13px] font-medium hover:opacity-85 cursor-pointer"
          >
            <Upload className="w-3.5 h-3.5" />
            上传证书
          </button>
        </div>
      </div>

      {/* Sub-Tabs Bar matching Reference Screenshot 3 + Unified Domain Access Tab */}
      <div className="inline-flex flex-wrap items-center gap-1.5 p-1.5 rounded-2xl m-card">
        {(
          [
            { id: 'certs' as CertTab, label: '证书列表', count: certs.length },
            { id: 'dns' as CertTab, label: 'DNS 提供商', count: dnsProviders.length },
            { id: 'domain_access' as CertTab, label: '域名接入与 HTTPS 切换' },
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
              <div className="text-base font-bold">证书列表</div>
              <div className="text-xs m-muted mt-0.5">
                所有已申请或手动上传的 SSL/TLS 证书，支持一键推送至 Hysteria2 / AnyTLS / Trojan 节点或绑定为面板 HTTPS 证书
              </div>
            </div>
            {externalHTTPS && (
              <span className="px-3 py-1 rounded-full m-amber-pill text-xs font-medium">
                当前已开启「外部反代模式」：面板 HTTPS 由外部 Nginx/宝塔/Caddy 负责，此处证书仍可直接分发给代理节点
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
              <div className="text-sm font-semibold">暂无证书，点击右上角「申请证书」或「上传证书」开始</div>
              <div className="text-xs m-muted max-w-lg leading-relaxed">
                推荐先在「DNS 提供商」添加 Cloudflare / 阿里云 / 腾讯云等 API 凭证，即可一键签发泛域名通配符证书（如 <span className="font-mono">*.example.com</span>），同时供面板 HTTPS 与所有 Hysteria2 / AnyTLS 节点免 insecure 复用。
              </div>
              <div className="flex items-center gap-2.5 pt-2">
                <button
                  type="button"
                  onClick={() => setApplyOpen(true)}
                  className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer"
                >
                  + 立即申请 ACME 证书
                </button>
                <button
                  type="button"
                  onClick={() => setTab('dns')}
                  className="px-4 py-2 rounded-xl m-subtle text-xs font-medium cursor-pointer"
                >
                  配置 DNS 提供商
                </button>
              </div>
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-[13px] text-left">
                <thead>
                  <tr className="m-muted border-b m-border text-xs">
                    <th className="py-3 pr-4 font-semibold">域名 / SAN 覆盖</th>
                    <th className="py-3 pr-4 font-semibold">CA / 验证方式</th>
                    <th className="py-3 pr-4 font-semibold">有效期与状态</th>
                    <th className="py-3 pr-4 font-semibold">策略 / 绑定使用</th>
                    <th className="py-3 text-right font-semibold">操作</th>
                  </tr>
                </thead>
                <tbody className="divide-y m-border">
                  {certs.map((c) => {
                    const isWildcard = c.domain.startsWith('*.') || c.include_wildcard || (c.sans || []).some((s) => s.startsWith('*.'))
                    const daysCls =
                      c.days_left <= 7 ? 'bg-red-500/15 text-red-600' : c.days_left <= 25 ? 'm-amber-pill' : 'm-teal-pill'
                    return (
                      <tr key={c.id} className="hover:bg-black/[0.015] transition">
                        <td className="py-3.5 pr-4">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="font-mono font-semibold">{c.domain}</span>
                            {isWildcard && (
                              <span className="px-2 py-0.5 rounded-full text-[10px] font-medium m-violet-pill">
                                通配符
                              </span>
                            )}
                          </div>
                          {c.sans && c.sans.length > 1 && (
                            <div className="text-[11px] font-mono m-muted mt-0.5">
                              SAN: {c.sans.join(', ')}
                            </div>
                          )}
                          <div className="text-[11px] m-muted mt-0.5 truncate max-w-xs">
                            签发方: {c.issuer || '-'}
                          </div>
                        </td>
                        <td className="py-3.5 pr-4">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="px-2 py-0.5 rounded-lg text-[11px] m-subtle font-medium">
                              {c.ca_provider === 'custom_upload'
                                ? '手动上传'
                                : c.ca_provider === 'zerossl'
                                  ? 'ZeroSSL'
                                  : c.ca_provider === 'google'
                                    ? 'Google CA'
                                    : c.ca_provider === 'letsencrypt_staging'
                                      ? 'LE 测试'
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
                            <span className={`px-2.5 py-0.5 rounded-full text-xs font-semibold ${daysCls}`}>
                              {c.days_left > 0 ? `剩余 ${c.days_left} 天` : '已过期'}
                            </span>
                            <span className="text-xs font-mono m-muted">{c.not_after || '-'}</span>
                          </div>
                        </td>
                        <td className="py-3.5 pr-4">
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                            {c.auto_renew && c.challenge_type !== 'upload' && (
                              <span className="px-2 py-0.5 rounded-full m-teal-pill">自动续期</span>
                            )}
                            {c.auto_deploy && <span className="px-2 py-0.5 rounded-full m-rose-pill">自动部署</span>}
                            {c.bound_panel && <span className="px-2 py-0.5 rounded-full m-cocoa">面板 HTTPS</span>}
                            {c.bound_nodes > 0 && (
                              <span className="px-2 py-0.5 rounded-full m-subtle font-medium">
                                已绑定 {c.bound_nodes} 个节点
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
                              title="推送最新 PEM 至所有匹配此域名的节点"
                            >
                              <Rocket className="w-3.5 h-3.5" />
                              推送节点
                            </button>
                            <button
                              type="button"
                              onClick={() => openPemViewer(c)}
                              className="p-1.5 rounded-lg m-subtle hover:opacity-85 cursor-pointer"
                              title="查看/复制证书 PEM"
                            >
                              <Eye className="w-3.5 h-3.5" />
                            </button>
                            {c.challenge_type !== 'upload' && (
                              <button
                                type="button"
                                disabled={busyCertId === c.id}
                                onClick={() => renewCert(c)}
                                className="p-1.5 rounded-lg m-subtle hover:opacity-85 cursor-pointer"
                                title="立即 ACME 续期"
                              >
                                <RefreshCw className={`w-3.5 h-3.5 ${busyCertId === c.id ? 'animate-spin' : ''}`} />
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() => deleteCert(c)}
                              className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                              title="删除证书"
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
              <div className="text-base font-bold">DNS 提供商</div>
              <div className="text-xs sm:text-[13px] m-muted mt-0.5">
                管理 DNS API 凭证，用于 DNS-01 验证免开 80 端口申请单域名及通配符（*.example.com）证书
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
              添加提供商
            </button>
          </div>

          {dnsProviders.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center py-16 text-center space-y-3">
              <div className="w-14 h-14 rounded-2xl m-subtle flex items-center justify-center">
                <KeyRound className="w-6 h-6 m-muted" />
              </div>
              <div className="text-sm font-semibold">尚未添加 DNS 提供商凭证</div>
              <div className="text-xs m-muted max-w-md">
                支持 Cloudflare、阿里云 DNS、腾讯云 DNS、DNSPod、NameSilo 与 GoDaddy。添加后申请通配符证书无需开放 80 端口，也不会与已有 Nginx 冲突。
              </div>
              <button
                type="button"
                onClick={() => {
                  setEditingDNS(null)
                  setDnsModalOpen(true)
                }}
                className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer"
              >
                + 添加第一个 DNS 提供商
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
                            编辑
                          </button>
                          <button
                            type="button"
                            onClick={() => deleteDNSProvider(prov)}
                            className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                            title="删除"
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
                <span>第一步：选择面板域名 HTTPS 接入模式（三种模式核心区别一目了然）</span>
              </div>
              <div className="text-xs sm:text-[13px] m-muted mt-1">
                根据您的 VPS 是否已安装 Nginx / 宝塔 / Caddy，以及是否需要与 VLESS-REALITY 共享 443 端口进行选择。
              </div>
            </div>

            <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
              {(
                [
                  {
                    id: 'mode_a',
                    title: '模式 A · 独立主控 Auto-HTTPS',
                    tag: '新机直装推荐',
                    fit: '适合没有安装 Nginx / 宝塔、80 & 443 端口空闲的干净 VPS。',
                    how: 'W-UI 直接接管 443 端口自动签发并续期 HTTPS 证书，访问 https://你的域名/秘密路径 即可登录。',
                    diff: '独占 443 给面板网站（代理节点请使用其他端口，如 8443 / 20543）。',
                  },
                  {
                    id: 'mode_b_external_nginx',
                    title: '模式 B · 外部 Nginx / 宝塔 / Caddy 反代',
                    tag: '已有网站/宝塔必选',
                    fit: '适合 VPS 上已经跑着 Nginx / 宝塔 / 1Panel（80/443 已被占用）的环境。',
                    how: `W-UI 保持监听当前高端口（:${currentPort}），由您的 Nginx/宝塔配置证书并反代到本机 W-UI（下方提供一键复制配置）。`,
                    diff: '绝不抢占 80/443，完全不影响您已有的建站或宝塔服务。',
                  },
                  {
                    id: 'mode_c',
                    title: '模式 C · 443 端口 SNI 分流复用',
                    tag: '最隐蔽单端口',
                    fit: '无 Nginx，且希望「面板 HTTPS 网站」与「VLESS-REALITY 代理」共用 443 端口。',
                    how: 'W-UI 在 443 前置无解密 SNI 分流器：匹配探针/面板域名走内置 HTTPS，其余伪装 SNI（如 aws.amazon.com）透传给 Xray REALITY。',
                    diff: '与模式 A 的区别：模式 A 独占 443；模式 C 让 443 同时承载面板与 REALITY 节点！',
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
                        <strong style={{ color: 'var(--m-text)' }}>适用场景：</strong>
                        {m.fit}
                      </p>
                      <p className="text-xs m-muted leading-relaxed m-0">
                        <strong style={{ color: 'var(--m-text)' }}>工作原理：</strong>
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
                  <span>第二步：绑定域名与三区隔离路径（单域名伪装 / 双域名隔离）</span>
                </div>
                <div className="text-xs sm:text-[13px] m-muted mt-1">
                  所有未命中合法路径的扫描请求均返回空壳 404，零暴露面板特征。留空域名时保持当前 IP:端口直连可用。
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="sm:col-span-2">
                  <label className="block text-[13px] font-medium mb-1.5">
                    公共探针域名 (Probe Domain · 必填才能开启域名访问)
                  </label>
                  <div className="flex gap-2">
                    <input
                      className="m-input flex-1 font-mono"
                      value={settings.probe_domain || ''}
                      onChange={(e) => setVal('probe_domain', e.target.value)}
                      placeholder="例如: status.example.com（先将 A/AAAA 记录指向本机 IP）"
                    />
                    <button
                      type="button"
                      disabled={checkingDNS}
                      onClick={() => checkDomainDNS(settings.probe_domain || settings.panel_domain || '')}
                      className="px-4 py-2 rounded-xl m-teal-pill text-xs font-semibold inline-flex items-center gap-1.5 whitespace-nowrap cursor-pointer disabled:opacity-50"
                    >
                      <SearchCheck className="w-4 h-4" />
                      {checkingDNS ? '检测中...' : '检测 DNS 解析'}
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
                        DNS 解析: {dnsCheckRes.resolved_ips?.join(', ') || '无记录'} · 主控 IPv4: {dnsCheckRes.master_ipv4 || '未上报'}
                      </div>
                    </div>
                  </div>
                )}

                <div className="sm:col-span-2">
                  <label className="block text-[13px] font-medium mb-1.5">
                    管理与订阅独立域名 (Panel Domain · 选填)
                  </label>
                  <input
                    className="m-input w-full font-mono"
                    value={settings.panel_domain || ''}
                    onChange={(e) => setVal('panel_domain', e.target.value)}
                    placeholder="留空 = 单域名伪装模式（共用探针域名）；填独立子域如 panel.example.com = 双域名严格隔离"
                  />
                </div>

                <div>
                  <label className="block text-[13px] font-medium mb-1.5">管理后台安全路径 (AdminPath)</label>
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
                      title="随机生成新安全路径"
                    >
                      <RefreshCw className="w-4 h-4" />
                    </button>
                  </div>
                </div>

                <div>
                  <label className="block text-[13px] font-medium mb-1.5">好友自助门户路径 (UserPath)</label>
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
                      title="随机生成新门户路径"
                    >
                      <RefreshCw className="w-4 h-4" />
                    </button>
                  </div>
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 pt-2 border-t m-border">
                <div className="text-xs m-muted">
                  提示：填入域名并保存后，请直接完成下方「第三步」申请证书并开启 HTTPS；留空域名时保持原 IP:端口访问。
                </div>
                <button
                  type="button"
                  disabled={savingDomain}
                  onClick={saveDomainRouting}
                  className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl m-cocoa text-[13px] font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                >
                  <Save className="w-4 h-4" />
                  {savingDomain ? '重载中...' : '保存域名与路径'}
                </button>
              </div>
            </div>

            {/* Step 3: Direct Certificate Application / Upload & One-Click HTTPS Activation */}
            <div className="m-card p-6 space-y-5" data-https-step3="true">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div>
                  <div className="text-base font-bold flex items-center gap-2">
                    <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                    <span>第三步：配置 SSL 证书并开启 HTTPS 访问</span>
                  </div>
                  <div className="text-xs sm:text-[13px] m-muted mt-1">
                    在此直接为已绑定域名申请 / 上传 SSL 证书，并一键热启动内置 HTTPS 监听（无需重启服务器或手改命令行）。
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
                      ? '外部反代 HTTPS 已标记启用'
                      : '待配置外部反代 HTTPS'
                    : httpsStatus?.active
                      ? `内置 HTTPS 运行中 (${httpsStatus.https_addr})`
                      : '内置 HTTPS 尚未开启'}
                </span>
              </div>

              {/* 3-Item Live Readiness Strip */}
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">1. 面板域名</div>
                  <div className="font-semibold font-mono truncate">
                    {effPanelDom || '尚未填写域名'}
                  </div>
                  <div className="text-[11px]" style={{ color: effPanelDom ? 'var(--m-teal)' : 'var(--m-amber)' }}>
                    {effPanelDom ? '已配置目标域名' : '请先在上方第二步填写'}
                  </div>
                </div>

                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">2. SSL 证书匹配</div>
                  <div className="font-semibold truncate">
                    {matchedPanelCert
                      ? `${matchedPanelCert.domain}（剩 ${matchedPanelCert.days_left} 天）`
                      : httpsStatus?.cert_ready
                        ? `已就绪 (${httpsStatus.matched_cert_domain || 'ACME'})`
                        : '未找到覆盖此域名的证书'}
                  </div>
                  <div
                    className="text-[11px]"
                    style={{ color: matchedPanelCert || httpsStatus?.cert_ready ? 'var(--m-teal)' : 'var(--m-amber)' }}
                  >
                    {matchedPanelCert || httpsStatus?.cert_ready
                      ? '证书已就绪，可直接开启 HTTPS'
                      : '点击下方按钮一键申请或上传'}
                  </div>
                </div>

                <div className="p-3.5 rounded-xl m-subtle space-y-1">
                  <div className="m-muted">3. 443 端口 / 接入方式</div>
                  <div className="font-semibold truncate">
                    {ingressMode === 'mode_b_external_nginx'
                      ? '外部 Nginx / 宝塔 / Caddy'
                      : httpsStatus?.active
                        ? `W-UI 监听 ${httpsStatus.https_addr}`
                        : httpsStatus?.port_443_busy
                          ? '443 已被其他服务占用'
                          : '443 空闲，可直开内置 HTTPS'}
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
                      ? '由外部反代接管 443，不冲突'
                      : httpsStatus?.port_443_busy && !httpsStatus?.active
                        ? '建议切换模式 B 或改用 :8443'
                        : '支持随时热开关，原端口不断连'}
                  </div>
                </div>
              </div>

              {/* Direct Cert Apply / Upload Actions RIGHT INSIDE Step 3 */}
              <div className="p-4 rounded-2xl border m-border flex flex-wrap items-center justify-between gap-3">
                <div className="space-y-0.5">
                  <div className="text-[13px] font-semibold">
                    {matchedPanelCert
                      ? `已检测到匹配证书：${matchedPanelCert.domain}`
                      : effPanelDom
                        ? `为 ${effPanelDom} 申请或上传 SSL 证书`
                        : '申请或上传面板 SSL/TLS 证书'}
                  </div>
                  <div className="text-xs m-muted">
                    {matchedPanelCert
                      ? '证书已自动加载到内存证书池，您也可以随时重新签发泛域名证书或更换 PEM。'
                      : '支持 Let’s Encrypt / ZeroSSL / Google CA，配置 DNS 提供商后免开 80 端口即可签发通配符证书。'}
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
                    {effPanelDom ? `为 ${effPanelDom} 申请证书` : '立即申请 ACME 证书'}
                  </button>
                  <button
                    type="button"
                    data-step3-upload-cert="true"
                    onClick={() => setUploadOpen(true)}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl m-subtle border m-border text-xs font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Upload className="w-3.5 h-3.5" />
                    上传已有证书 PEM
                  </button>
                </div>
              </div>

              {/* Port 443 Conflict Banner when Mode A / C selected on a machine already running Nginx/Caddy */}
              {ingressMode !== 'mode_b_external_nginx' && httpsStatus?.port_443_busy && !httpsStatus?.active && (
                <div className="p-3.5 rounded-xl m-amber-pill text-xs flex flex-wrap items-center justify-between gap-3">
                  <div className="flex items-start gap-2 flex-1 min-w-[240px]">
                    <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                    <div>
                      <div className="font-semibold">检测到本机 443 端口已被其他服务（如 Nginx / 宝塔 / Caddy）占用</div>
                      <div className="opacity-90 mt-0.5">
                        若本机已跑网站，建议一键切到「模式 B · 外部反代」（零冲突）；若想由 W-UI 独立提供 HTTPS，可将下方监听端口改为如 <span className="font-mono font-semibold">:8443</span>。
                      </div>
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => setVal('ingress_mode', 'mode_b_external_nginx')}
                    className="px-3.5 py-1.5 rounded-lg m-cocoa text-xs font-semibold whitespace-nowrap cursor-pointer"
                  >
                    一键切换为模式 B
                  </button>
                </div>
              )}

              {/* Built-In HTTPS Runtime Controls (Mode A / Mode C) OR Mode B Guide */}
              {ingressMode === 'mode_b_external_nginx' ? (
                <div className="p-4 rounded-2xl m-subtle flex flex-wrap items-center justify-between gap-3 text-xs">
                  <div className="space-y-1 flex-1 min-w-[240px]">
                    <div className="font-semibold text-[13px]">模式 B · 外部 Nginx / 宝塔 / Caddy 反代开启方式</div>
                    <div className="m-muted leading-relaxed">
                      W-UI 继续稳健监听本机端口 <span className="font-mono">:{currentPort}</span>；复制右侧「模式 B 现成反代配置」粘贴到您的站点并配置好证书，即可通过 <span className="font-mono">https://</span> 访问管理面板。
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => toggleExternalHTTPS(!externalHTTPS)}
                    className={`px-4 py-2 rounded-xl text-xs font-semibold cursor-pointer ${
                      externalHTTPS ? 'm-teal-pill' : 'm-cocoa'
                    }`}
                  >
                    {externalHTTPS ? '已标记外部 HTTPS 就绪' : '标记外部反代 HTTPS 已就绪'}
                  </button>
                </div>
              ) : (
                <div className="flex flex-wrap items-end justify-between gap-3 pt-1">
                  <div className="w-56">
                    <label className="block text-xs m-muted mb-1.5">内置 HTTPS 监听地址（默认 :443）</label>
                    <input
                      data-step3-https-addr="true"
                      className="m-input w-full font-mono"
                      value={httpsAddrInput}
                      onChange={(e) => setHttpsAddrInput(e.target.value)}
                      placeholder=":443 或 :8443"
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
                        停止内置 HTTPS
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
                        ? '正在启动 HTTPS...'
                        : httpsStatus?.active
                          ? '重新应用并热重载 HTTPS'
                          : '立即开启内置 HTTPS 服务'}
                    </button>
                  </div>
                </div>
              )}

              {httpsStatus?.last_error && !httpsStatus.active && (
                <div className="p-3 rounded-xl bg-red-500/10 border border-red-400/35 text-xs text-red-600 dark:text-red-300">
                  上次启动提示：{httpsStatus.last_error}
                </div>
              )}
            </div>
            </div>

            {/* Right Column: Live Switched Login URLs Preview + Mode B Reverse Proxy Config */}
            <div className="xl:col-span-5 space-y-5">
              <div className="m-card p-6 space-y-4">
                <div className="text-base font-bold flex items-center gap-2">
                  <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                  <span>切换后的域名登录入口实时预览</span>
                </div>
                <div className="text-xs m-muted">
                  {previewUrls.hasDomain
                    ? '保存域名并完成「第三步」证书与 HTTPS 开启后，使用下方 3 个 HTTPS 链接登录，务必提前收藏：'
                    : '尚未填写域名，当前仍使用 IP:端口访问；在左侧填入域名后此处将自动生成您的新 HTTPS 网址：'}
                </div>

                <div className="space-y-2.5">
                  {(
                    [
                      { key: 'admin', label: '管理后台登录地址', url: previewUrls.admin, pill: 'm-rose-pill' },
                      { key: 'probe', label: '公共探针首页 (对外伪装)', url: previewUrls.probe, pill: 'm-teal-pill' },
                      { key: 'user', label: '好友订阅自助门户', url: previewUrls.user, pill: 'm-violet-pill' },
                    ] as const
                  ).map((row) => (
                    <div key={row.key} className="p-3 rounded-xl m-subtle space-y-1.5">
                      <div className="flex items-center justify-between gap-2">
                        <span className={`px-2 py-0.5 rounded-full text-[11px] font-semibold ${row.pill}`}>
                          {row.label}
                        </span>
                        <button
                          type="button"
                          onClick={() => copyText(row.url, `url-${row.key}`, `已复制 ${row.label}`)}
                          className="inline-flex items-center gap-1 text-xs m-muted hover:opacity-80 cursor-pointer"
                        >
                          {copiedKey === `url-${row.key}` ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
                          复制
                        </button>
                      </div>
                      <div className="font-mono text-xs break-all select-all">{row.url}</div>
                    </div>
                  ))}
                </div>

                {/* Quick Checklist for switching from IP to Domain */}
                <div className="p-3.5 rounded-xl border m-border text-xs space-y-1.5 m-muted">
                  <div className="font-semibold" style={{ color: 'var(--m-text)' }}>
                    从 IP 切换为域名 HTTPS 登录 3 步走：
                  </div>
                  <div>1. 在域名商添加 A/AAAA 解析指向本机 IP，在左侧「第二步」点「检测 DNS 解析」并保存。</div>
                  <div>
                    2. {ingressMode === 'mode_b_external_nginx'
                      ? '在 Nginx / 宝塔站点配置 SSL 证书并粘贴下方反代代码，或点左侧按钮申请证书后导出 PEM。'
                      : '直接在左侧「第三步」点「申请证书」（或上传证书 PEM），确认证书显示就绪。'}
                  </div>
                  <div>
                    3. {ingressMode === 'mode_b_external_nginx'
                      ? '重载 Nginx/Caddy 后，直接用上方「管理后台登录地址」打开 HTTPS 控制台！'
                      : '点击左侧「立即开启内置 HTTPS 服务」热启动监听，然后用上方 HTTPS 网址登录！'}
                  </div>
                </div>
              </div>

              {ingressMode === 'mode_b_external_nginx' && (
                <div className="m-card p-5 space-y-3">
                  <div className="flex items-center justify-between gap-2">
                    <div className="text-sm font-bold flex items-center gap-1.5">
                      <Server className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
                      <span>模式 B 现成反代配置（一键复制）</span>
                    </div>
                    <div className="inline-flex p-0.5 rounded-xl m-subtle text-xs">
                      <button
                        type="button"
                        onClick={() => setProxyTplKind('nginx')}
                        className={`px-2.5 py-1 rounded-lg font-medium cursor-pointer ${proxyTplKind === 'nginx' ? 'm-cocoa' : 'm-muted'}`}
                      >
                        Nginx / 宝塔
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
                    <span className="font-semibold">反代可信来源配置：</span>
                    请在主控环境变量或启动参数中登记直连反代 IP（本机反代模板为 <code className="font-mono">WUI_TRUSTED_HTTPS_PROXIES=127.0.0.1</code>）：systemd 写入 <code className="font-mono">/etc/w-ui/master.env</code>，OpenRC 在 <code className="font-mono">/etc/conf.d/w-ui-master</code> 中 <code className="font-mono">export</code>，Docker Compose 在环境文件中设置。
                  </div>
                  <button
                    type="button"
                    onClick={() =>
                      copyText(
                        proxyTplKind === 'nginx' ? nginxConfigSnippet : caddyConfigSnippet,
                        'proxy-tpl',
                        `已复制 ${proxyTplKind.toUpperCase()} 反代配置`
                      )
                    }
                    className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Copy className="w-3.5 h-3.5" />
                    一键复制 {proxyTplKind === 'nginx' ? 'Nginx / 宝塔' : 'Caddy'} 配置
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
              notify('API Token 已轮换更新')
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
                  <span className="text-xs font-semibold">证书链 PEM (fullchain.pem)</span>
                  <button
                    type="button"
                    onClick={() => copyText(pemViewer.cert_pem, 'pem-cert', '已复制证书 PEM')}
                    className="text-xs m-teal-pill px-2.5 py-0.5 rounded-full cursor-pointer"
                  >
                    复制证书
                  </button>
                </div>
                <textarea readOnly rows={8} className="m-input w-full font-mono text-[11px]" value={pemViewer.cert_pem} />
              </div>
              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <span className="text-xs font-semibold">私钥 PEM (privkey.pem)</span>
                  <button
                    type="button"
                    onClick={() => copyText(pemViewer.key_pem, 'pem-key', '已复制私钥 PEM')}
                    className="text-xs m-rose-pill px-2.5 py-0.5 rounded-full cursor-pointer"
                  >
                    复制私钥
                  </button>
                </div>
                <textarea readOnly rows={7} className="m-input w-full font-mono text-[11px]" value={pemViewer.key_pem} />
              </div>
            </div>
            <div className="px-6 py-3.5 border-t m-border flex justify-end shrink-0">
              <button type="button" onClick={() => setPemViewer(null)} className="px-5 py-2 rounded-xl m-cocoa text-xs font-semibold cursor-pointer">
                关闭
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

/* ==================== APPLY SSL/TLS CERTIFICATE MODAL (Matches Screenshot 5) ==================== */
