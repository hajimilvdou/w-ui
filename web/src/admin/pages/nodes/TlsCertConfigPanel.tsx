import { tr } from '../../../shared/language.ts'
import { useOwner } from '@admin/adminRole'
import React, { useEffect, useState } from 'react'
import { AlertTriangle, CheckCircle2, FileKey2, KeyRound, Lock, RefreshCw, ShieldCheck } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { ToastFn } from '../../types'
import { CertMetaSummary, ManagedCertItem, TlsCertSource } from './nodeTypes'

export const TlsCertConfigPanel: React.FC<{
  protoLabel: string
  certSource: TlsCertSource
  setCertSource: (src: TlsCertSource) => void
  sni: string
  setSni: (v: string) => void
  tlsCertPem: string
  setTlsCertPem: (v: string) => void
  tlsKeyPem: string
  setTlsKeyPem: (v: string) => void
  certSha256: string
  setCertSha256: (v: string) => void
  certFile: string
  setCertFile: (v: string) => void
  keyFile: string
  setKeyFile: (v: string) => void
  customInputMode: 'path' | 'pem'
  setCustomInputMode: (v: 'path' | 'pem') => void
  certMeta: CertMetaSummary | null
  setCertMeta: (m: CertMetaSummary | null) => void
  notify: ToastFn
}> = ({
  protoLabel,
  certSource,
  setCertSource,
  sni,
  setSni,
  tlsCertPem,
  setTlsCertPem,
  tlsKeyPem,
  setTlsKeyPem,
  certSha256,
  setCertSha256,
  certFile,
  setCertFile,
  keyFile,
  setKeyFile,
  customInputMode,
  setCustomInputMode,
  certMeta,
  setCertMeta,
  notify,
}) => {
  const owner = useOwner()
  const [managedCerts, setManagedCerts] = useState<ManagedCertItem[]>([])
  const [hasCfToken, setHasCfToken] = useState(false)
  const [issuing, setIssuing] = useState(false)
  const [validating, setValidating] = useState(false)

  useEffect(() => {
    if (!owner) return
    apiFetch<{ certs?: ManagedCertItem[]; has_cf_token?: boolean }>('./api/certs')
      .then((res) => {
        setManagedCerts(res?.certs || [])
        setHasCfToken(Boolean(res?.has_cf_token))
      })
      .catch(() => {
        // non-fatal
      })
  }, [owner])

  const switchSource = (next: TlsCertSource) => {
    setCertSource(next)
    if (next === 'acme') {
      if (sni.trim().toLowerCase() === 'www.bing.com') {
        setSni('')
      }
    } else if (next === 'self_signed') {
      if (!sni.trim()) {
        setSni('www.bing.com')
      }
    }
  }

  const issueAcmeCert = async (targetDomain?: string) => {
    const dom = (targetDomain ?? sni).trim()
    if (!dom) {
      notify(tr('请先填写您自己的域名（例如 hy2.yourdomain.com）', 'Enter your own domain first (e.g. hy2.yourdomain.com)'), 'err')
      return
    }
    if (dom.toLowerCase() === 'www.bing.com') {
      notify(tr('www.bing.com 不是您拥有的域名，无法申请正规证书；若无自有域名请切至「免域名自签兜底」', 'You cannot request a trusted certificate for www.bing.com. If you have no domain, choose Self-signed.'), 'err')
      return
    }
    setIssuing(true)
    try {
      const res = await apiFetch<{
        ok: boolean
        domain: string
        cert_pem: string
        key_pem: string
        sha256: string
        summary?: { issuer?: string; not_after?: string; days_left?: number }
      }>('./api/certs/issue', {
        method: 'POST',
        body: JSON.stringify({ domain: dom }),
      })
      const returnedDomain = (res.domain || dom).trim()
      if (returnedDomain.startsWith('*.')) {
        const bare = returnedDomain.slice(2)
        const curSni = sni.trim()
        const curMatches = curSni && !curSni.includes('*') && (curSni === bare || curSni.endsWith('.' + bare))
        if (!curMatches) {
          setSni(`node.${bare}`)
        }
      } else {
        setSni(returnedDomain)
      }
      setTlsCertPem(res.cert_pem || '')
      setTlsKeyPem(res.key_pem || '')
      setCertSha256(res.sha256 || '')
      setCertMeta({
        issuer: res.summary?.issuer || "Let's Encrypt",
        not_after: res.summary?.not_after,
        days_left: res.summary?.days_left,
        sha256: res.sha256,
      })
      notify(
        returnedDomain.startsWith('*.')
          ? tr('通配符证书 {0} 已载入，请确保上方 SNI 域名为具体子域名（不能含 *）', 'Wildcard certificate {0} loaded. Use a specific subdomain for SNI without *.', returnedDomain)
          : tr('正规 TLS 证书签发成功（{0}），客户端将免 insecure 直连验证', 'Trusted TLS certificate issued ({0}). Clients can verify it without insecure mode.', returnedDomain),
      )
      apiFetch<{ certs?: ManagedCertItem[]; has_cf_token?: boolean }>('./api/certs')
        .then((r) => setManagedCerts(r?.certs || []))
        .catch(() => {})
    } catch (err: any) {
      notify(tr('ACME 申请失败: ', 'ACME request failed: ') + (err.message || tr('请确认域名已解析且 80 端口可达或已配置 CF Token', 'Check that the domain resolves and either port 80 is accessible or a Cloudflare token is configured')), 'err')
    } finally {
      setIssuing(false)
    }
  }

  const validateCustomCert = async () => {
    if (customInputMode === 'path') {
      notify(tr('路径模式由目标节点 Agent 在本地读取证书，主控不直接读取磁盘文件；如需在线校验证书指纹请切换「直接粘贴 PEM」', 'The target Agent reads certificate paths locally. The controller does not read those files. Choose Paste PEM to verify the fingerprint online.'), 'ok')
      return
    }
    setValidating(true)
    try {
      const payload = { cert_pem: tlsCertPem.trim(), key_pem: tlsKeyPem.trim() }
      const res = await apiFetch<{
        ok: boolean
        sha256: string
        issuer: string
        not_after: string
        days_left: number
      }>('./api/certs/validate', {
        method: 'POST',
        body: JSON.stringify(payload),
      })
      setCertSha256(res.sha256 || '')
      setCertMeta({
        issuer: res.issuer,
        not_after: res.not_after,
        days_left: res.days_left,
        sha256: res.sha256,
      })
      notify(tr('证书校验通过（签发方: {0}，剩余 {1} 天）', 'Certificate verified (issuer: {0}, {1} days left)', res.issuer, res.days_left))
    } catch (err: any) {
      notify(err.message || tr('证书校验失败', 'Certificate verification failed'), 'err')
    } finally {
      setValidating(false)
    }
  }

  if (!owner && certSource !== 'self_signed') {
    return <p className="m-muted text-xs">{tr('已配置证书。更换或验证证书请联系主管理员。', 'Certificate configured. Contact the owner to replace or verify it.')}</p>
  }
  const hasLoadedPem = Boolean(tlsCertPem.trim() && tlsKeyPem.trim())

  return (
    <div className="space-y-2.5 p-3 rounded-2xl border m-border" style={{ background: 'var(--m-card)' }}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex items-center gap-1.5 font-semibold text-xs">
          <Lock className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
          <span>{protoLabel} {tr('TLS 证书来源', 'TLS certificate source')}</span>
        </div>
        <span className="text-[10px] m-muted">
          {certSource === 'acme'
            ? tr('真证书验证 · 客户端无 insecure=1', 'Trusted certificate · No insecure=1 on clients')
            : certSource === 'custom'
              ? tr('使用已有正规证书 · 零跳过校验', 'Use an existing trusted certificate with full verification')
              : tr('免域名应急兜底 · 自动固定 SHA-256 指纹', 'No domain required · Automatic SHA-256 fingerprint pinning')}
        </span>
      </div>

      {/* 3-mode segmented selector */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-1.5">
        {(
          [
            {
              id: 'acme' as TlsCertSource,
              title: tr('自有域名正规证书', 'Trusted certificate for your domain'),
              sub: tr('Let\'s Encrypt ACME (推荐)', 'Let\'s Encrypt ACME (recommended)'),
            },
            {
              id: 'custom' as TlsCertSource,
              title: tr('导入已有证书', 'Import existing certificate'),
              sub: tr('VPS 路径或粘贴 PEM', 'VPS path or paste PEM'),
            },
            {
              id: 'self_signed' as TlsCertSource,
              title: tr('免域名自签兜底', 'Self-signed (no domain)'),
              sub: tr('无域名可用 · SHA256 锁定', 'No domain needed · SHA-256 pinning'),
            },
          ] as const
        ).map((item) => {
          if (!owner && item.id !== 'self_signed') return null
          const active = certSource === item.id
          return (
            <button
              key={item.id}
              type="button"
              data-cert-source={item.id}
              onClick={() => switchSource(item.id)}
              className={`px-2.5 py-2 rounded-xl border text-left transition ${
                active ? 'm-cocoa border-transparent shadow-xs' : 'm-subtle m-border hover:opacity-90'
              }`}
            >
              <div className="text-[11px] font-semibold leading-tight">{item.title}</div>
              <div className={`text-[10px] mt-0.5 leading-tight ${active ? 'opacity-85' : 'm-muted'}`}>
                {item.sub}
              </div>
            </button>
          )
        })}
      </div>

      {/* Mode 1: ACME Own Domain */}
      {certSource === 'acme' && (
        <div className="space-y-2 pt-1">
          <div className="flex flex-col sm:flex-row sm:items-end gap-2">
            <div className="flex-1">
              <label className="block m-muted mb-1 text-[11px]">
                {tr('您的自有域名 (A/AAAA 指向本机或已在系统设置配置 CF DNS Token)', 'Your domain (point A/AAAA records to this server or configure the Cloudflare DNS token in Settings)')}
              </label>
              <input
                className="m-input w-full font-mono"
                value={sni}
                onChange={(e) => setSni(e.target.value)}
                placeholder={tr('例如: hy2.yourdomain.com（请填写自己的域名）', 'e.g. hy2.yourdomain.com (enter your own domain)')}
              />
            </div>
            <button
              type="button"
              disabled={issuing}
              onClick={() => issueAcmeCert()}
              className="px-3.5 py-2 rounded-xl m-teal-pill font-semibold inline-flex items-center justify-center gap-1.5 whitespace-nowrap disabled:opacity-50"
            >
              <ShieldCheck className="w-3.5 h-3.5" />
              {issuing ? tr('签发中...', 'Issuing…') : hasLoadedPem ? tr('重新签发 / 刷新', 'Reissue / Refresh') : tr('一键申请正规证书', 'Request a trusted certificate')}
            </button>
          </div>

          {hasLoadedPem && (
            <div className="px-3 py-2 rounded-xl m-teal-pill text-[11px] flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="inline-flex items-center gap-1 font-semibold">
                <CheckCircle2 className="w-3.5 h-3.5" />
                {tr('正规证书已就绪', 'Trusted certificate ready')}
              </span>
              {certMeta?.issuer && <span>{tr('签发方:', 'Issuer:')} {certMeta.issuer}</span>}
              {certMeta?.not_after && (
                <span>
                  {tr('有效期至', 'Valid until')} {certMeta.not_after}
                  {typeof certMeta.days_left === 'number' ? tr(' (剩 {0} 天)', ' ({0} days left)', certMeta.days_left) : ''}
                </span>
              )}
              {certSha256 && <span className="font-mono text-[10px] opacity-80">SHA256: {certSha256.slice(0, 16)}...</span>}
            </div>
          )}

          {managedCerts.length > 0 && (
            <div className="space-y-1">
              <div className="text-[10px] m-muted">{tr('点击复用面板已签发的域名证书：', 'Reuse a certificate issued by the panel:')}</div>
              <div className="flex flex-wrap gap-1.5">
                {managedCerts.map((c) => (
                  <button
                    key={c.domain}
                    type="button"
                    onClick={() => issueAcmeCert(c.domain)}
                    className="px-2.5 py-1 rounded-full m-subtle text-[10px] font-mono hover:opacity-85 inline-flex items-center gap-1"
                  >
                    <FileKey2 className="w-3 h-3" style={{ color: 'var(--m-teal)' }} />
                    {c.domain} {tr('· 剩', '· Left')} {c.days_left} {tr('天', 'days')}
                  </button>
                ))}
              </div>
            </div>
          )}

          <div className="text-[10px] m-muted leading-relaxed">
            {tr('支持 ACME 自动申请与续期（HTTP-01 需开放 80 端口；', 'ACME automatically issues and renews certificates. HTTP-01 requires port 80 (')}{hasCfToken ? tr('已检测到 Cloudflare DNS API Token，可直接免 80 端口 DNS-01 签发', 'Cloudflare DNS token detected. DNS-01 works without port 80') : tr('可在「系统设置 -> 域名与 TLS」配置 Cloudflare API Token 实现免 80 端口签发', 'configure a Cloudflare API token under Settings → Domains & TLS to issue without port 80')}{tr('）。若您当前暂无自有域名，可点击右侧切换「免域名自签兜底」。', '). If you have no domain, select Self-signed on the right.')}
          </div>
        </div>
      )}

      {/* Mode 2: Custom Cert (Server File Path or Pasted PEM) */}
      {certSource === 'custom' && (
        <div className="space-y-2.5 pt-1">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="inline-flex p-0.5 rounded-xl m-subtle">
              <button
                type="button"
                onClick={() => setCustomInputMode('path')}
                className={`px-2.5 py-1 rounded-lg text-[11px] font-medium ${
                  customInputMode === 'path' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                {tr('VPS 本地文件路径', 'Local VPS file paths')}
              </button>
              <button
                type="button"
                onClick={() => setCustomInputMode('pem')}
                className={`px-2.5 py-1 rounded-lg text-[11px] font-medium ${
                  customInputMode === 'pem' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                {tr('直接粘贴 PEM 证书', 'Paste PEM certificate')}
              </button>
            </div>
            <button
              type="button"
              disabled={validating}
              onClick={validateCustomCert}
              className="px-3 py-1 rounded-xl m-subtle text-[11px] font-medium hover:opacity-85"
            >
              {validating ? tr('校验中...', 'Verifying…') : tr('校验主控本机证书', 'Verify certificate on controller')}
            </button>
          </div>

          <div>
            <label className="block m-muted mb-1 text-[11px]">{tr('证书对应的域名 (SNI，需与证书 CN/SAN 一致)', 'Certificate domain (SNI, must match the certificate CN/SAN)')}</label>
            <input
              className="m-input w-full font-mono"
              value={sni}
              onChange={(e) => setSni(e.target.value)}
              placeholder={tr('例如: node.yourdomain.com', 'e.g. node.yourdomain.com')}
            />
          </div>

          {customInputMode === 'path' ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div>
                <label className="block m-muted mb-1 text-[11px]">{tr('证书链路径 (certFile)', 'Certificate chain path (certFile)')}</label>
                <input
                  className="m-input w-full font-mono text-[11px]"
                  value={certFile}
                  onChange={(e) => setCertFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/domain/fullchain.pem"
                />
              </div>
              <div>
                <label className="block m-muted mb-1 text-[11px]">{tr('私钥路径 (keyFile)', 'Private key path (keyFile)')}</label>
                <input
                  className="m-input w-full font-mono text-[11px]"
                  value={keyFile}
                  onChange={(e) => setKeyFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/domain/privkey.pem"
                />
              </div>
              <div className="sm:col-span-2 text-[10px] m-muted">
                {tr('若证书位于远端 Agent VPS，直接填远端绝对路径保存即可下发，无需在主控本机校验。', 'If the certificate is on a remote Agent, enter the absolute paths there and save. No controller verification needed.')}
              </div>
            </div>
          ) : (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div>
                <label className="block m-muted mb-1 text-[11px]">{tr('证书链 PEM (fullchain.pem)', 'Certificate chain PEM (fullchain.pem)')}</label>
                <textarea
                  rows={3}
                  className="m-input w-full font-mono text-[10px]"
                  value={tlsCertPem}
                  onChange={(e) => setTlsCertPem(e.target.value)}
                  placeholder="-----BEGIN CERTIFICATE-----"
                />
              </div>
              <div>
                <label className="block m-muted mb-1 text-[11px]">{tr('私钥 PEM (privkey.pem)', 'Private key PEM (privkey.pem)')}</label>
                <textarea
                  rows={3}
                  className="m-input w-full font-mono text-[10px]"
                  value={tlsKeyPem}
                  onChange={(e) => setTlsKeyPem(e.target.value)}
                  placeholder="-----BEGIN PRIVATE KEY-----"
                />
              </div>
            </div>
          )}

          {certMeta && (
            <div className="px-3 py-1.5 rounded-xl m-teal-pill text-[11px] flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="inline-flex items-center gap-1 font-semibold">
                <CheckCircle2 className="w-3.5 h-3.5" />
                {tr('校验通过', 'Verified')}
              </span>
              {certMeta.issuer && <span>{tr('签发方:', 'Issuer:')} {certMeta.issuer}</span>}
              {certMeta.not_after && <span>{tr('到期:', 'Expires:')} {certMeta.not_after}</span>}
              {typeof certMeta.days_left === 'number' && <span>{tr('剩余', 'Remaining')} {certMeta.days_left} {tr('天', 'days')}</span>}
            </div>
          )}
        </div>
      )}

      {/* Mode 3: Self-Signed Fallback */}
      {certSource === 'self_signed' && (
        <div className="space-y-2 pt-1">
          <div className="p-2.5 rounded-xl m-subtle text-[11px] m-muted leading-relaxed">
            <strong className="font-semibold" style={{ color: 'var(--m-text)' }}>
              {tr('免域名自签说明：', 'About self-signed certificates:')}
            </strong>
            {tr('此处填写的', 'The value')} <span className="font-mono">www.bing.com</span> {tr('仅作自签证书伪装 SNI（并非真实必应证书）。面板会自动生成 5 年自签证书并向客户端订阅下发', 'only sets the SNI for your self-signed certificate. This is not an actual Bing certificate. W-UI generates a five-year self-signed certificate and sends clients a')} <span className="font-mono">pinSHA256</span> {tr('指纹锁定以防中间人攻击；若您有自己的域名，强烈建议切换至左侧「自有域名正规证书」获得真证书零告警体验。', 'fingerprint pin to prevent interception. If you own a domain, select Trusted certificate for your domain for standard verification without warnings.')}
          </div>
          <div>
            <label className="block m-muted mb-1 text-[11px]">{tr('自签证书伪装域名 (SNI)', 'Self-signed certificate SNI')}</label>
            <input
              className="m-input w-full font-mono"
              value={sni}
              onChange={(e) => setSni(e.target.value)}
              placeholder="www.bing.com"
            />
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[10px] m-muted">{tr('快捷伪装 SNI：', 'Quick SNI choices:')}</span>
            {['www.bing.com', 'www.apple.com', 'aws.amazon.com'].map((cand) => (
              <button
                key={cand}
                type="button"
                onClick={() => setSni(cand)}
                className={`px-2 py-0.5 rounded-full text-[10px] font-mono ${
                  sni.trim() === cand ? 'm-teal-pill' : 'm-subtle m-muted'
                }`}
              >
                {cand}
              </button>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

