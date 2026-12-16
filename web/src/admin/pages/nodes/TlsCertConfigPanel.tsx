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
      notify('请先填写您自己的域名（例如 hy2.yourdomain.com）', 'err')
      return
    }
    if (dom.toLowerCase() === 'www.bing.com') {
      notify('www.bing.com 不是您拥有的域名，无法申请正规证书；若无自有域名请切至「免域名自签兜底」', 'err')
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
          ? `通配符证书 ${returnedDomain} 已载入，请确保上方 SNI 域名为具体子域名（不能含 *）`
          : `正规 TLS 证书签发成功（${returnedDomain}），客户端将免 insecure 直连验证`,
      )
      apiFetch<{ certs?: ManagedCertItem[]; has_cf_token?: boolean }>('./api/certs')
        .then((r) => setManagedCerts(r?.certs || []))
        .catch(() => {})
    } catch (err: any) {
      notify('ACME 申请失败: ' + (err.message || '请确认域名已解析且 80 端口可达或已配置 CF Token'), 'err')
    } finally {
      setIssuing(false)
    }
  }

  const validateCustomCert = async () => {
    if (customInputMode === 'path') {
      notify('路径模式由目标节点 Agent 在本地读取证书，主控不直接读取磁盘文件；如需在线校验证书指纹请切换「直接粘贴 PEM」', 'ok')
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
      notify(`证书校验通过（签发方: ${res.issuer}，剩余 ${res.days_left} 天）`)
    } catch (err: any) {
      notify(err.message || '证书校验失败', 'err')
    } finally {
      setValidating(false)
    }
  }

  if (!owner && certSource !== 'self_signed') {
    return <p className="m-muted text-xs">已配置证书。更换或验证证书请联系主管理员。</p>
  }
  const hasLoadedPem = Boolean(tlsCertPem.trim() && tlsKeyPem.trim())

  return (
    <div className="space-y-2.5 p-3 rounded-2xl border m-border" style={{ background: 'var(--m-card)' }}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex items-center gap-1.5 font-semibold text-xs">
          <Lock className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
          <span>{protoLabel} TLS 证书来源</span>
        </div>
        <span className="text-[10px] m-muted">
          {certSource === 'acme'
            ? '真证书验证 · 客户端无 insecure=1'
            : certSource === 'custom'
              ? '使用已有正规证书 · 零跳过校验'
              : '免域名应急兜底 · 自动固定 SHA-256 指纹'}
        </span>
      </div>

      {/* 3-mode segmented selector */}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-1.5">
        {(
          [
            {
              id: 'acme' as TlsCertSource,
              title: '自有域名正规证书',
              sub: 'Let\'s Encrypt ACME (推荐)',
            },
            {
              id: 'custom' as TlsCertSource,
              title: '导入已有证书',
              sub: 'VPS 路径或粘贴 PEM',
            },
            {
              id: 'self_signed' as TlsCertSource,
              title: '免域名自签兜底',
              sub: '无域名可用 · SHA256 锁定',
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
                您的自有域名 (A/AAAA 指向本机或已在系统设置配置 CF DNS Token)
              </label>
              <input
                className="m-input w-full font-mono"
                value={sni}
                onChange={(e) => setSni(e.target.value)}
                placeholder="例如: hy2.yourdomain.com（请填写自己的域名）"
              />
            </div>
            <button
              type="button"
              disabled={issuing}
              onClick={() => issueAcmeCert()}
              className="px-3.5 py-2 rounded-xl m-teal-pill font-semibold inline-flex items-center justify-center gap-1.5 whitespace-nowrap disabled:opacity-50"
            >
              <ShieldCheck className="w-3.5 h-3.5" />
              {issuing ? '签发中...' : hasLoadedPem ? '重新签发 / 刷新' : '一键申请正规证书'}
            </button>
          </div>

          {hasLoadedPem && (
            <div className="px-3 py-2 rounded-xl m-teal-pill text-[11px] flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="inline-flex items-center gap-1 font-semibold">
                <CheckCircle2 className="w-3.5 h-3.5" />
                正规证书已就绪
              </span>
              {certMeta?.issuer && <span>签发方: {certMeta.issuer}</span>}
              {certMeta?.not_after && (
                <span>
                  有效期至 {certMeta.not_after}
                  {typeof certMeta.days_left === 'number' ? ` (剩 ${certMeta.days_left} 天)` : ''}
                </span>
              )}
              {certSha256 && <span className="font-mono text-[10px] opacity-80">SHA256: {certSha256.slice(0, 16)}...</span>}
            </div>
          )}

          {managedCerts.length > 0 && (
            <div className="space-y-1">
              <div className="text-[10px] m-muted">点击复用面板已签发的域名证书：</div>
              <div className="flex flex-wrap gap-1.5">
                {managedCerts.map((c) => (
                  <button
                    key={c.domain}
                    type="button"
                    onClick={() => issueAcmeCert(c.domain)}
                    className="px-2.5 py-1 rounded-full m-subtle text-[10px] font-mono hover:opacity-85 inline-flex items-center gap-1"
                  >
                    <FileKey2 className="w-3 h-3" style={{ color: 'var(--m-teal)' }} />
                    {c.domain} · 剩 {c.days_left} 天
                  </button>
                ))}
              </div>
            </div>
          )}

          <div className="text-[10px] m-muted leading-relaxed">
            支持 ACME 自动申请与续期（HTTP-01 需开放 80 端口；{hasCfToken ? '已检测到 Cloudflare DNS API Token，可直接免 80 端口 DNS-01 签发' : '可在「系统设置 -> 域名与 TLS」配置 Cloudflare API Token 实现免 80 端口签发'}）。若您当前暂无自有域名，可点击右侧切换「免域名自签兜底」。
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
                VPS 本地文件路径
              </button>
              <button
                type="button"
                onClick={() => setCustomInputMode('pem')}
                className={`px-2.5 py-1 rounded-lg text-[11px] font-medium ${
                  customInputMode === 'pem' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                直接粘贴 PEM 证书
              </button>
            </div>
            <button
              type="button"
              disabled={validating}
              onClick={validateCustomCert}
              className="px-3 py-1 rounded-xl m-subtle text-[11px] font-medium hover:opacity-85"
            >
              {validating ? '校验中...' : '校验主控本机证书'}
            </button>
          </div>

          <div>
            <label className="block m-muted mb-1 text-[11px]">证书对应的域名 (SNI，需与证书 CN/SAN 一致)</label>
            <input
              className="m-input w-full font-mono"
              value={sni}
              onChange={(e) => setSni(e.target.value)}
              placeholder="例如: node.yourdomain.com"
            />
          </div>

          {customInputMode === 'path' ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div>
                <label className="block m-muted mb-1 text-[11px]">证书链路径 (certFile)</label>
                <input
                  className="m-input w-full font-mono text-[11px]"
                  value={certFile}
                  onChange={(e) => setCertFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/domain/fullchain.pem"
                />
              </div>
              <div>
                <label className="block m-muted mb-1 text-[11px]">私钥路径 (keyFile)</label>
                <input
                  className="m-input w-full font-mono text-[11px]"
                  value={keyFile}
                  onChange={(e) => setKeyFile(e.target.value)}
                  placeholder="/etc/letsencrypt/live/domain/privkey.pem"
                />
              </div>
              <div className="sm:col-span-2 text-[10px] m-muted">
                若证书位于远端 Agent VPS，直接填远端绝对路径保存即可下发，无需在主控本机校验。
              </div>
            </div>
          ) : (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div>
                <label className="block m-muted mb-1 text-[11px]">证书链 PEM (fullchain.pem)</label>
                <textarea
                  rows={3}
                  className="m-input w-full font-mono text-[10px]"
                  value={tlsCertPem}
                  onChange={(e) => setTlsCertPem(e.target.value)}
                  placeholder="-----BEGIN CERTIFICATE-----"
                />
              </div>
              <div>
                <label className="block m-muted mb-1 text-[11px]">私钥 PEM (privkey.pem)</label>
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
                校验通过
              </span>
              {certMeta.issuer && <span>签发方: {certMeta.issuer}</span>}
              {certMeta.not_after && <span>到期: {certMeta.not_after}</span>}
              {typeof certMeta.days_left === 'number' && <span>剩余 {certMeta.days_left} 天</span>}
            </div>
          )}
        </div>
      )}

      {/* Mode 3: Self-Signed Fallback */}
      {certSource === 'self_signed' && (
        <div className="space-y-2 pt-1">
          <div className="p-2.5 rounded-xl m-subtle text-[11px] m-muted leading-relaxed">
            <strong className="font-semibold" style={{ color: 'var(--m-text)' }}>
              免域名自签说明：
            </strong>
            此处填写的 <span className="font-mono">www.bing.com</span> 仅作自签证书伪装 SNI（并非真实必应证书）。面板会自动生成 5 年自签证书并向客户端订阅下发 <span className="font-mono">pinSHA256</span> 指纹锁定以防中间人攻击；若您有自己的域名，强烈建议切换至左侧「自有域名正规证书」获得真证书零告警体验。
          </div>
          <div>
            <label className="block m-muted mb-1 text-[11px]">自签证书伪装域名 (SNI)</label>
            <input
              className="m-input w-full font-mono"
              value={sni}
              onChange={(e) => setSni(e.target.value)}
              placeholder="www.bing.com"
            />
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[10px] m-muted">快捷伪装 SNI：</span>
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

