import { tr } from '../../../shared/language.ts'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, CheckCircle2, FileKey2, Globe, KeyRound, Lock, RefreshCw, ShieldCheck, Upload, X } from 'lucide-react'
import { apiFetch, copyToClipboard } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { ToastFn } from '../../types'
import { CA_OPTIONS, CHALLENGE_OPTIONS, DNS_PROVIDER_META, DNS_PROVIDER_OPTIONS, DNSProviderRow, DNSProviderType, ToggleSwitch } from './certTypes'

export const ApplyCertModal: React.FC<{
  initialDomain?: string
  dnsProviders: DNSProviderRow[]
  autoSelectedDNSID: number
  notify: ToastFn
  onOpenAddDNS: () => void
  onClose: () => void
  onIssued: () => void
}> = ({ initialDomain = '', dnsProviders, autoSelectedDNSID, notify, onOpenAddDNS, onClose, onIssued }) => {
  const [domain, setDomain] = useState(initialDomain)
  const [email, setEmail] = useState('')
  const [caProvider, setCaProvider] = useState('letsencrypt')
  const [challengeType, setChallengeType] = useState<'dns01' | 'http01'>('dns01')
  const [dnsProviderId, setDnsProviderId] = useState<number>(dnsProviders[0]?.id || 0)
  const [includeWildcard, setIncludeWildcard] = useState(true)
  const [autoRenew, setAutoRenew] = useState(true)
  const [autoDeploy, setAutoDeploy] = useState(true)
  const [issuing, setIssuing] = useState(false)

  useEffect(() => {
    if (initialDomain) {
      setDomain(initialDomain)
    }
  }, [initialDomain])

  useEffect(() => {
    if (autoSelectedDNSID > 0) {
      setDnsProviderId(autoSelectedDNSID)
    } else if (dnsProviderId === 0 && dnsProviders.length > 0) {
      setDnsProviderId(dnsProviders[0].id)
    }
  }, [autoSelectedDNSID, dnsProviders, dnsProviderId])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!domain.trim()) {
      notify(tr('请填写域名（例如 example.com 或 *.example.com）', 'Enter a domain (e.g. example.com or *.example.com)'), 'err')
      return
    }
    if (challengeType === 'dns01' && dnsProviderId === 0 && dnsProviders.length === 0) {
      notify(tr('DNS-01 验证需要先添加一个 DNS 提供商，请点击「+ 新增 DNS 提供商」', 'DNS-01 requires a DNS provider. Select “+ Add DNS provider” first.'), 'err')
      return
    }
    setIssuing(true)
    try {
      const res = await apiFetch<{ domain: string; days_left: number; deployed_nodes: number }>('./api/certs/apply', {
        method: 'POST',
        body: JSON.stringify({
          domain: domain.trim(),
          email: email.trim(),
          ca_provider: caProvider,
          challenge_type: challengeType,
          dns_provider_id: challengeType === 'dns01' ? dnsProviderId : 0,
          include_wildcard: challengeType === 'dns01' && includeWildcard,
          auto_renew: autoRenew,
          auto_deploy: autoDeploy,
        }),
      })
      notify(
        tr('证书 {0} 签发成功（有效期 {1} 天）{2}', 'Certificate issued for {0} (valid for {1} days){2}', res.domain, res.days_left, res.deployed_nodes > 0 ? tr('，已更新 {0} 个节点的配置', '. Updated {0} nodes', res.deployed_nodes) : '')
      )
      onIssued()
    } catch (err: any) {
      notify(err.message || tr('申请证书失败', 'Couldn\'t issue certificate'), 'err')
    } finally {
      setIssuing(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
      <form
        onSubmit={submit}
        data-cert-apply-modal="true"
        className="m-card w-full max-w-2xl h-[min(86vh,740px)] flex flex-col overflow-hidden"
      >
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div>
            <div className="text-base font-bold">{tr('申请 SSL/TLS 证书', 'Request SSL/TLS certificate')}</div>
            <div className="text-xs m-muted mt-0.5">{tr('支持通配符证书 (*.example.com)、DNS 验证和多 CA', 'Supports wildcard certificates (*.example.com), DNS validation and multiple certificate authorities')}</div>
          </div>
          <button type="button" onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4 text-[13px]">
          <div>
            <div className="flex items-center gap-2 mb-1.5">
              <label className="font-semibold">{tr('域名 *', 'Domain *')}</label>
              <span className="text-xs m-muted">{tr('建议申请通配符证书', 'Wildcard certificate recommended')}</span>
            </div>
            <input
              className="m-input w-full font-mono"
              value={domain}
              onChange={(e) => setDomain(e.target.value)}
              placeholder="example.com / *.example.com"
              autoFocus
            />
            <div className="text-[11px] m-muted mt-1">{tr('通配符证书 (*.example.com) 需使用 DNS-01 验证', 'Wildcard certificates (*.example.com) require DNS-01 validation')}</div>
          </div>

          <div>
            <label className="block font-semibold mb-1.5">{tr('邮箱 *', 'Email *')}</label>
            <input
              type="email"
              className="m-input w-full"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder={tr('admin@example.com（用于 CA 到期提醒，可留空）', 'admin@example.com (optional expiry reminders from your CA)')}
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <label className="block font-semibold mb-1.5">{tr('CA 提供商', 'Certificate authority')}</label>
              <SkinSelect
                value={caProvider}
                onChange={setCaProvider}
                options={CA_OPTIONS}
                className="w-full"
                testId="cert-ca-provider"
              />
            </div>
            <div>
              <label className="block font-semibold mb-1.5">{tr('验证方式', 'Validation method')}</label>
              <SkinSelect
                value={challengeType}
                onChange={(v) => setChallengeType(v as 'dns01' | 'http01')}
                options={CHALLENGE_OPTIONS}
                className="w-full"
                testId="cert-challenge-type"
              />
            </div>
          </div>

          {challengeType === 'dns01' && (
            <div>
              <div className="flex items-center justify-between mb-1.5">
                <label className="font-semibold">{tr('DNS 提供商', 'DNS providers')}</label>
                <button
                  type="button"
                  onClick={onOpenAddDNS}
                  className="text-xs font-semibold hover:opacity-80 cursor-pointer"
                  style={{ color: 'var(--m-rose)' }}
                >
                  {tr('+ 新增 DNS 提供商', '+ Add DNS provider')}
                </button>
              </div>
              <SkinSelect
                value={dnsProviderId}
                onChange={(v) => setDnsProviderId(Number(v))}
                placeholder={tr('请选择已配置的 DNS 提供商...', 'Select a configured DNS provider…')}
                options={dnsProviders.map((p) => ({
                  value: p.id,
                  label: `${p.name} (${DNS_PROVIDER_META[p.provider_type]?.label || p.provider_type})`,
                }))}
                className="w-full"
                testId="cert-dns-provider"
              />
              {dnsProviders.length === 0 && (
                <div className="text-[11px] m-muted mt-1">
                  {tr('还没有 DNS 提供商，点击右上角「+ 新增 DNS 提供商」直接添加，添加后会自动选中。', 'No DNS provider yet. Select “+ Add DNS provider” at the top right. The new provider will be selected automatically.')}
                </div>
              )}
            </div>
          )}

          {/* Wildcard + Auto Renew + Auto Deploy Toggles matching Screenshot 5 */}
          <div className="p-4 rounded-2xl border m-border flex items-start justify-between gap-3">
            <div className="space-y-1">
              <div className="font-semibold text-[13px]">{tr('同时申请根域名和泛域名', 'Request the root and wildcard domains together')}</div>
              <div className="text-xs m-muted leading-relaxed">
                {tr('填写', 'Enter')} <span className="font-mono">example.com</span>{tr('，即可同时申请', 'to request both')} <span className="font-mono">example.com</span> {tr('和', 'and')} <span className="font-mono">*.example.com</span>。
                <span className="block" style={{ color: 'var(--m-amber)' }}>
                  {tr('泛域名证书只能使用 DNS-01 验证。', 'Wildcard certificates require DNS-01 validation.')}
                </span>
              </div>
            </div>
            <ToggleSwitch
              checked={challengeType === 'dns01' && includeWildcard}
              disabled={challengeType !== 'dns01'}
              onChange={setIncludeWildcard}
              ariaLabel={tr('同时申请根域名和泛域名', 'Request the root and wildcard domains together')}
            />
          </div>

          <div className="flex items-center justify-between py-1">
            <div>
              <div className="font-semibold text-[13px]">{tr('自动续期', 'Auto-renew')}</div>
              <div className="text-xs m-muted">{tr('证书到期前 30 天内自动通过 ACME 静默续签', 'Renew automatically via ACME in the last 30 days before expiry')}</div>
            </div>
            <ToggleSwitch checked={autoRenew} onChange={setAutoRenew} ariaLabel={tr('自动续期', 'Auto-renew')} />
          </div>

          <div className="flex items-center justify-between py-1">
            <div>
              <div className="font-semibold text-[13px]">{tr('自动部署', 'Auto-deploy')}</div>
              <div className="text-xs m-muted">{tr('签发或续期后自动热同步至面板 TLS 与所有匹配此域名的代理节点', 'After issue or renewal, apply to panel TLS and matching proxy nodes without restarting')}</div>
            </div>
            <ToggleSwitch checked={autoDeploy} onChange={setAutoDeploy} ariaLabel={tr('自动部署', 'Auto-deploy')} />
          </div>
        </div>

        <div className="px-6 py-4 border-t m-border flex items-center justify-end gap-2.5 shrink-0">
          <button
            type="button"
            onClick={onClose}
            className="px-4 py-2 rounded-xl m-subtle text-xs sm:text-[13px] font-medium cursor-pointer"
          >
            {tr('取消', 'Cancel')}
          </button>
          <button
            type="submit"
            disabled={issuing}
            className="px-5 py-2 rounded-xl m-cocoa text-xs sm:text-[13px] font-semibold disabled:opacity-50 cursor-pointer"
          >
            {issuing ? tr('正在向 CA 申请...', 'Requesting certificate…') : tr('申请证书', 'Request certificate')}
          </button>
        </div>
      </form>
    </div>
  )
}

/* ==================== UPLOAD CERTIFICATE MODAL (Matches Screenshot 6) ==================== */
export const UploadCertModal: React.FC<{
  certAPIToken: string
  onRotateToken: () => void
  notify: ToastFn
  onClose: () => void
  onUploaded: () => void
}> = ({ certAPIToken, onRotateToken, notify, onClose, onUploaded }) => {
  const [domain, setDomain] = useState('')
  const [certPem, setCertPem] = useState('')
  const [keyPem, setKeyPem] = useState('')
  const [autoDeploy, setAutoDeploy] = useState(true)
  const [uploading, setUploading] = useState(false)
  const certFileRef = useRef<HTMLInputElement | null>(null)
  const keyFileRef = useRef<HTMLInputElement | null>(null)

  const readFileInto = (e: React.ChangeEvent<HTMLInputElement>, setter: (v: string) => void) => {
    const f = e.target.files?.[0]
    if (!f) return
    const reader = new FileReader()
    reader.onload = () => setter(String(reader.result || ''))
    reader.readAsText(f)
    e.target.value = ''
  }

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!certPem.trim() || !keyPem.trim()) {
      notify(tr('请填写完整的证书内容 (PEM) 和私钥内容 (PEM)', 'Enter the complete certificate and private key in PEM format'), 'err')
      return
    }
    setUploading(true)
    try {
      const res = await apiFetch<{ domain: string; days_left: number; deployed_nodes: number }>('./api/certs/upload', {
        method: 'POST',
        body: JSON.stringify({
          domain: domain.trim(),
          cert_pem: certPem.trim(),
          key_pem: keyPem.trim(),
          auto_deploy: autoDeploy,
        }),
      })
      notify(
        tr('证书 {0} 上传并校验通过（剩余 {1} 天）{2}', 'Certificate for {0} uploaded and verified ({1} days left){2}', res.domain, res.days_left, res.deployed_nodes > 0 ? tr('，已更新 {0} 个节点的配置', '. Updated {0} nodes', res.deployed_nodes) : '')
      )
      onUploaded()
    } catch (err: any) {
      notify(err.message || tr('上传证书失败', 'Certificate upload failed'), 'err')
    } finally {
      setUploading(false)
    }
  }

  const apiEndpoint =
    typeof window !== 'undefined'
      ? `${window.location.origin}${window.location.pathname.replace(/\/+$/, '')}/api/certs/upload-api`
      : 'POST /<AdminPath>/api/certs/upload-api'

  return (
    <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
      <form
        onSubmit={submit}
        data-cert-upload-modal="true"
        className="m-card w-full max-w-2xl h-[min(86vh,740px)] flex flex-col overflow-hidden"
      >
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div>
            <div className="text-base font-bold">{tr('上传证书', 'Upload certificate')}</div>
            <div className="text-xs m-muted mt-0.5">{tr('手动上传 SSL/TLS 证书，粘贴 PEM 格式或从本地导入证书与私钥', 'Upload an SSL/TLS certificate by pasting PEM or importing certificate and private key files')}</div>
          </div>
          <button type="button" onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4 text-[13px]">
          {/* Blue API Upload Guide Card matching Screenshot 6 */}
          <div
            className="p-3.5 rounded-2xl text-xs space-y-1.5 border"
            style={{
              background: 'color-mix(in srgb, var(--m-blue, #2e7cf6) 10%, var(--m-card))',
              borderColor: 'color-mix(in srgb, var(--m-blue, #2e7cf6) 28%, transparent)',
              color: 'var(--m-blue, #2e7cf6)',
            }}
          >
            <div className="font-bold flex items-center justify-between gap-2">
              <span>{tr('API 上传（支持 acme.sh / 自动化脚本推送）', 'API upload (supports acme.sh and automation scripts)')}</span>
              <div className="flex items-center gap-1.5">
                {certAPIToken && (
                  <button
                    type="button"
                    onClick={async () => {
                      const ok = await copyToClipboard(certAPIToken)
                      notify(ok ? tr('已复制证书上传 API Token', 'Certificate upload API token copied') : tr('复制失败，请手动复制', 'Couldn\'t copy automatically. Copy manually.'), ok ? 'ok' : 'err')
                    }}
                    className="px-2 py-0.5 rounded-md bg-white/70 dark:bg-black/25 text-[11px] font-semibold cursor-pointer"
                  >
                    {tr('复制 Token', 'Copy token')}
                  </button>
                )}
                <button
                  type="button"
                  onClick={onRotateToken}
                  className="px-2 py-0.5 rounded-md bg-white/70 dark:bg-black/25 text-[11px] font-semibold cursor-pointer"
                >
                  {tr('重置 Token', 'Reset token')}
                </button>
              </div>
            </div>
            <div className="leading-relaxed opacity-90 font-mono text-[11px] break-all">
              POST {apiEndpoint} · Header: Authorization: Bearer {certAPIToken || '<API Token>'} · Body JSON: {tr('{"domain":"example.com","cert_pem":"<PEM或base64>","key_pem":"<PEM或base64>"}', '{"domain":"example.com","cert_pem":"<PEM or base64>","key_pem":"<PEM or base64>"}')}
            </div>
          </div>

          <div>
            <label className="block font-semibold mb-1.5">{tr('域名（选填，留空自动从证书 SAN 提取）', 'Domain (optional, leave blank to use the certificate SAN)')}</label>
            <input
              className="m-input w-full font-mono"
              value={domain}
              onChange={(e) => setDomain(e.target.value)}
              placeholder="example.com / *.example.com"
            />
          </div>

          <div>
            <div className="flex items-center justify-between mb-1.5">
              <label className="font-semibold">{tr('证书内容 (PEM) *', 'Certificate (PEM) *')}</label>
              <input ref={certFileRef} type="file" accept=".pem,.crt,.cer" className="hidden" onChange={(e) => readFileInto(e, setCertPem)} />
              <button
                type="button"
                onClick={() => certFileRef.current?.click()}
                className="text-xs m-teal-pill px-2.5 py-0.5 rounded-full font-medium cursor-pointer"
              >
                {tr('导入 .crt / .pem 文件', 'Import .crt or .pem file')}
              </button>
            </div>
            <textarea
              rows={5}
              className="m-input w-full font-mono text-xs"
              value={certPem}
              onChange={(e) => setCertPem(e.target.value)}
              placeholder={'-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----'}
            />
          </div>

          <div>
            <div className="flex items-center justify-between mb-1.5">
              <label className="font-semibold">{tr('私钥内容 (PEM) *', 'Private key (PEM) *')}</label>
              <input ref={keyFileRef} type="file" accept=".key,.pem" className="hidden" onChange={(e) => readFileInto(e, setKeyPem)} />
              <button
                type="button"
                onClick={() => keyFileRef.current?.click()}
                className="text-xs m-teal-pill px-2.5 py-0.5 rounded-full font-medium cursor-pointer"
              >
                {tr('导入 .key 文件', 'Import .key file')}
              </button>
            </div>
            <textarea
              rows={5}
              className="m-input w-full font-mono text-xs"
              value={keyPem}
              onChange={(e) => setKeyPem(e.target.value)}
              placeholder={'-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----'}
            />
          </div>

          <div className="flex items-center justify-between pt-1">
            <div>
              <div className="font-semibold text-[13px]">{tr('上传后自动部署至匹配节点', 'Deploy to matching nodes after upload')}</div>
              <div className="text-xs m-muted">{tr('同时热加载至面板 HTTPS 内存证书池并推送至匹配该域名的代理节点', 'Reload the panel’s HTTPS certificate and push it to proxy nodes matching this domain')}</div>
            </div>
            <ToggleSwitch checked={autoDeploy} onChange={setAutoDeploy} ariaLabel={tr('上传后自动部署', 'Deploy automatically after upload')} />
          </div>
        </div>

        <div className="px-6 py-4 border-t m-border flex items-center justify-end gap-2.5 shrink-0">
          <button
            type="button"
            onClick={onClose}
            className="px-4 py-2 rounded-xl m-subtle text-xs sm:text-[13px] font-medium cursor-pointer"
          >
            {tr('取消', 'Cancel')}
          </button>
          <button
            type="submit"
            disabled={uploading}
            className="px-5 py-2 rounded-xl m-cocoa text-xs sm:text-[13px] font-semibold disabled:opacity-50 cursor-pointer"
          >
            {uploading ? tr('校验并上传中...', 'Checking and uploading…') : tr('上传证书', 'Upload certificate')}
          </button>
        </div>
      </form>
    </div>
  )
}

/* ==================== ADD / EDIT DNS PROVIDER MODAL (Matches Screenshots 7 & 8) ==================== */
export const DNSProviderModal: React.FC<{
  existing: DNSProviderRow | null
  notify: ToastFn
  onClose: () => void
  onSaved: (createdId?: number) => void
}> = ({ existing, notify, onClose, onSaved }) => {
  const [name, setName] = useState(existing?.name || '')
  const [providerType, setProviderType] = useState<DNSProviderType>(existing?.provider_type || 'cloudflare')
  const [creds, setCreds] = useState<Record<string, string>>({})
  const [saving, setSaving] = useState(false)

  const spec = DNS_PROVIDER_META[providerType] || DNS_PROVIDER_META.cloudflare

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!name.trim()) {
      notify(tr('请填写 DNS 提供商名称', 'Enter a DNS provider name'), 'err')
      return
    }
    setSaving(true)
    try {
      if (existing) {
        await apiFetch(`./api/dns-providers/${existing.id}`, {
          method: 'PUT',
          body: JSON.stringify({ name: name.trim(), provider_type: providerType, credentials: creds }),
        })
        notify(tr('DNS 提供商已更新', 'DNS provider updated'))
        onSaved(existing.id)
      } else {
        const res = await apiFetch<{ id: number }>('./api/dns-providers', {
          method: 'POST',
          body: JSON.stringify({ name: name.trim(), provider_type: providerType, credentials: creds }),
        })
        notify(tr('DNS 提供商已添加', 'DNS provider added'))
        onSaved(res.id)
      }
    } catch (err: any) {
      notify(err.message || tr('保存失败', 'Couldn\'t save'), 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="fixed inset-0 z-[60] bg-black/50 backdrop-blur-sm flex items-center justify-center p-4">
      <form
        onSubmit={submit}
        data-dns-provider-modal="true"
        className="m-card w-full max-w-xl h-[min(84vh,640px)] flex flex-col overflow-hidden"
      >
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div>
            <div className="text-base font-bold">{existing ? tr('编辑 DNS 提供商', 'Edit DNS provider') : tr('添加 DNS 提供商', 'Add DNS provider')}</div>
            <div className="text-xs m-muted mt-0.5">{tr('配置 DNS API 凭证，用于 DNS-01 自动验证签发通配符证书', 'Configure DNS API credentials to validate wildcard certificates automatically via DNS-01')}</div>
          </div>
          <button type="button" onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4 text-[13px]">
          <div>
            <label className="block font-semibold mb-1.5">{tr('名称', 'Name')}</label>
            <input
              className="m-input w-full"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={tr('我的 API 凭证（如 Cloudflare 主号）', 'My API credentials (e.g. main Cloudflare account)')}
              autoFocus
            />
          </div>

          <div>
            <label className="block font-semibold mb-1.5">{tr('提供商类型', 'Provider type')}</label>
            <SkinSelect
              value={providerType}
              onChange={(v) => {
                setProviderType(v as DNSProviderType)
                setCreds({})
              }}
              options={DNS_PROVIDER_OPTIONS}
              className="w-full"
              testId="dns-provider-type"
            />
          </div>

          <div className="space-y-3 pt-1">
            <div className="font-semibold text-[13px]">{tr('API 凭证', 'API credentials')}</div>
            {spec.fields.map((f) => (
              <div key={f.key}>
                <label className="block text-xs m-muted mb-1">{f.label}</label>
                <input
                  type={f.secret ? 'password' : 'text'}
                  className="m-input w-full font-mono"
                  value={creds[f.key] || ''}
                  onChange={(e) => setCreds((prev) => ({ ...prev, [f.key]: e.target.value }))}
                  placeholder={existing ? tr('留空保持原值（当前 {0}）', 'Leave blank to keep the current value ({0})', existing.masked_credentials?.[f.key] || tr('已配置', 'Configured')) : f.placeholder}
                />
                <div className="text-[11px] font-mono m-muted mt-1">{f.envHint}</div>
              </div>
            ))}
            <div className="text-xs m-muted pt-1">
              {tr('请填写当前服务商要求的全部字段，系统会自动校验并安全持久化配置。', 'Enter all fields required by the provider. W-UI will validate and save them.')}
            </div>
          </div>
        </div>

        <div className="px-6 py-4 border-t m-border flex items-center justify-end gap-2.5 shrink-0">
          <button
            type="button"
            onClick={onClose}
            className="px-4 py-2 rounded-xl m-subtle text-xs sm:text-[13px] font-medium cursor-pointer"
          >
            {tr('取消', 'Cancel')}
          </button>
          <button
            type="submit"
            disabled={saving}
            className="px-5 py-2 rounded-xl m-cocoa text-xs sm:text-[13px] font-semibold disabled:opacity-50 cursor-pointer"
          >
            {saving ? tr('保存中...', 'Saving…') : existing ? tr('保存修改', 'Save changes') : tr('添加', 'Add')}
          </button>
        </div>
      </form>
    </div>
  )
}
