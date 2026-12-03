import React, { useEffect, useMemo, useState } from 'react'
import { AlertTriangle, CheckCircle2, Eye, EyeOff, Flame, KeyRound, Lock, RefreshCw, ShieldCheck, Sparkles, X } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { InboundModel, NodeSummary, ToastFn } from '../../types'
import { CertMetaSummary, DEFAULT_ANYTLS_PADDING, IP_MODE_OPTIONS, ManagedCertItem, TlsCertSource } from './nodeTypes'
import { TlsCertConfigPanel } from './TlsCertConfigPanel'

export const EditInboundModal: React.FC<{
  inb: InboundModel
  notify: ToastFn
  onClose: () => void
  onSaved: () => void
}> = ({ inb, notify, onClose, onSaved }) => {
  const parsedSettings = useMemo(() => {
    try {
      return JSON.parse(inb.SettingsJSON || '{}') as Record<string, any>
    } catch {
      return {} as Record<string, any>
    }
  }, [inb.SettingsJSON])

  const protoLower = inb.Protocol.toLowerCase()
  const isReality = inb.TLSMode?.toLowerCase() === 'reality'
  const isStandardTls =
    protoLower === 'anytls' || protoLower === 'hysteria2' || inb.TLSMode?.toLowerCase() === 'tls'
  const supportsTcpBrutal = protoLower !== 'hysteria2' && protoLower !== 'hysteria'

  const initialCertSource: TlsCertSource = (() => {
    const raw = String(parsedSettings.tlsCertSource || '').toLowerCase()
    if (raw === 'acme' || raw === 'custom' || raw === 'self_signed') return raw
    if (parsedSettings.certFile && parsedSettings.keyFile) return 'custom'
    if (parsedSettings.autoTlsCert === false && parsedSettings.tlsCertPem) return 'acme'
    return 'self_signed'
  })()

  const [name, setName] = useState(inb.Name)
  const [port, setPort] = useState(inb.ListenPort)
  const [portHop, setPortHop] = useState(inb.PortHopRange || '')
  const [sni, setSni] = useState(inb.SNIOrDomain || '')
  const [certSource, setCertSource] = useState<TlsCertSource>(initialCertSource)
  const [tlsCertPem, setTlsCertPem] = useState<string>(parsedSettings.tlsCertPem || '')
  const [tlsKeyPem, setTlsKeyPem] = useState<string>(parsedSettings.tlsKeyPem || '')
  const [certSha256, setCertSha256] = useState<string>(parsedSettings.certSha256 || '')
  const [certFile, setCertFile] = useState<string>(parsedSettings.certFile || '')
  const [keyFile, setKeyFile] = useState<string>(parsedSettings.keyFile || '')
  const [customInputMode, setCustomInputMode] = useState<'path' | 'pem'>(
    parsedSettings.certFile || parsedSettings.keyFile ? 'path' : 'pem'
  )
  const [certMeta, setCertMeta] = useState<CertMetaSummary | null>(null)
  const [anytlsPadding, setAnytlsPadding] = useState<string>(parsedSettings.paddingScheme || DEFAULT_ANYTLS_PADDING)
  const [hy2ObfsPwd, setHy2ObfsPwd] = useState<string>(parsedSettings.obfsPassword || '')
  const [hy2UpMbps, setHy2UpMbps] = useState<number>(Number(parsedSettings.upMbps || 0))
  const [hy2DownMbps, setHy2DownMbps] = useState<number>(Number(parsedSettings.downMbps || 0))
  const [brutalEnabled, setBrutalEnabled] = useState<boolean>(!!parsedSettings?.tcpBrutal?.enabled)
  const [brutalEngine, setBrutalEngine] = useState<string>(String(parsedSettings?.tcpBrutal?.engine || ''))
  const [brutalStrategy, setBrutalStrategy] = useState<string>(() => {
    const raw = String(parsedSettings?.tcpBrutal?.strategy || '').toLowerCase().trim()
    if (!raw || raw === 'inherit') return ''
    return raw === 'global_pool' ? 'global_pool' : 'smart_auto'
  })
  const [brutalRateMbps, setBrutalRateMbps] = useState<number>(Number(parsedSettings?.tcpBrutal?.rate_mbps || 0))
  const [brutalCwndGain, setBrutalCwndGain] = useState<number>(Number(parsedSettings?.tcpBrutal?.cwnd_gain || 0))
  const [entryMode, setEntryMode] = useState(inb.EntryIPMode || 'dual_prefer_v4')
  const [exitMode, setExitMode] = useState(inb.ExitIPMode || 'dual_prefer_v4')
  const [tagsStr, setTagsStr] = useState(() => {
    try {
      return (JSON.parse(inb.TagsJSON || '[]') as string[]).join(', ')
    } catch {
      return ''
    }
  })
  const [sniCheckRes, setSniCheckRes] = useState<any[] | null>(null)
  const [checkingSni, setCheckingSni] = useState(false)
  const [allowCdnSni, setAllowCdnSni] = useState(false)
  const [saving, setSaving] = useState(false)

  const checkEditSNI = async () => {
    setCheckingSni(true)
    const domains = [sni.trim() || 'aws.amazon.com', 'aws.amazon.com', 'learn.microsoft.com', 'addons.mozilla.org', 'www.yahoo.com']
    try {
      const res = await apiFetch(`./api/nodes/${inb.NodeID}/cmd`, {
        method: 'POST',
        body: JSON.stringify({ action: 'check_sni', payload: { domains } }),
      })
      if (res?.ok !== false && res?.output) {
        setSniCheckRes(typeof res.output === 'string' ? JSON.parse(res.output) : res.output)
        return
      }
      throw new Error(res?.error || 'agent check_sni failed')
    } catch {
      try {
        const fb = await apiFetch(`./api/tools/check-sni?domains=${encodeURIComponent(domains.join(','))}`)
        setSniCheckRes(fb)
      } catch (err: any) {
        notify('SNI 检测失败: ' + err.message, 'err')
      }
    } finally {
      setCheckingSni(false)
    }
  }

  const typedSniRes = useMemo(() => {
    if (!sniCheckRes) return null
    const clean = sni.trim().toLowerCase().split(':')[0]
    return sniCheckRes.find((r: any) => r.domain === clean) || null
  }, [sniCheckRes, sni])

  const fastestSafeSni = useMemo(() => {
    if (!sniCheckRes) return null
    return sniCheckRes.find((r: any) => r.recommended && !r.is_cloudflare) || null
  }, [sniCheckRes])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    const numPort = Number(port)
    if (!Number.isInteger(numPort) || numPort < 1 || numPort > 65535) {
      notify('监听端口必须是 1 ~ 65535 之间的整数', 'err')
      return
    }
    if (sni.trim().includes('*')) {
      notify('TLS SNI / 域名不能包含通配符 *，请填写具体子域名（如 node.example.com）', 'err')
      return
    }
    if (isStandardTls) {
      if (certSource === 'acme' && (!sni.trim() || !tlsCertPem.trim() || !tlsKeyPem.trim())) {
        notify('请填写自有域名并先点击「一键申请正规证书」，或切换为「免域名自签兜底」', 'err')
        return
      }
      if (certSource === 'custom') {
        if (customInputMode === 'path' && (!certFile.trim() || !keyFile.trim())) {
          notify('请填写完整的证书链路径 (certFile) 与私钥路径 (keyFile)', 'err')
          return
        }
        if (customInputMode === 'pem' && (!tlsCertPem.trim() || !tlsKeyPem.trim())) {
          notify('请粘贴完整的证书链 PEM 与私钥 PEM', 'err')
          return
        }
      }
    }
    setSaving(true)
    try {
      const tags = tagsStr
        .split(/[,，]/)
        .map((s) => s.trim())
        .filter(Boolean)
      const patch: Record<string, any> = {
        name: name.trim() || inb.Name,
        listen_port: numPort,
        port_hop_range: portHop.trim(),
        sni_or_domain: sni.trim() || (isStandardTls && certSource === 'self_signed' ? 'www.bing.com' : ''),
        entry_ip_mode: entryMode,
        exit_ip_mode: exitMode,
        tags_json: JSON.stringify(tags),
        allow_cdn_sni: allowCdnSni,
      }
      const nextSettings: Record<string, any> = { ...parsedSettings }
      let settingsChanged = false

      if (isStandardTls) {
        settingsChanged = true
        nextSettings.tlsCertSource = certSource
        if (certSource === 'acme') {
          nextSettings.autoTlsCert = false
          nextSettings.tlsCertPem = tlsCertPem.trim()
          nextSettings.tlsKeyPem = tlsKeyPem.trim()
          if (certSha256) nextSettings.certSha256 = certSha256
          delete nextSettings.certFile
          delete nextSettings.keyFile
        } else if (certSource === 'custom') {
          nextSettings.autoTlsCert = false
          if (customInputMode === 'path') {
            nextSettings.certFile = certFile.trim()
            nextSettings.keyFile = keyFile.trim()
            delete nextSettings.tlsCertPem
            delete nextSettings.tlsKeyPem
            delete nextSettings.certSha256
          } else {
            nextSettings.tlsCertPem = tlsCertPem.trim()
            nextSettings.tlsKeyPem = tlsKeyPem.trim()
            if (certSha256) nextSettings.certSha256 = certSha256
            delete nextSettings.certFile
            delete nextSettings.keyFile
          }
        } else {
          nextSettings.autoTlsCert = true
          delete nextSettings.certFile
          delete nextSettings.keyFile
          if (initialCertSource !== 'self_signed') {
            delete nextSettings.tlsCertPem
            delete nextSettings.tlsKeyPem
            delete nextSettings.certSha256
          }
        }
      }

      if (protoLower === 'anytls') {
        settingsChanged = true
        nextSettings.paddingScheme = anytlsPadding.trim() || DEFAULT_ANYTLS_PADDING
      } else if (protoLower === 'hysteria2') {
        settingsChanged = true
        if (hy2ObfsPwd.trim()) nextSettings.obfsPassword = hy2ObfsPwd.trim()
        else delete nextSettings.obfsPassword
        if (hy2UpMbps > 0) nextSettings.upMbps = Number(hy2UpMbps)
        else delete nextSettings.upMbps
        if (hy2DownMbps > 0) nextSettings.downMbps = Number(hy2DownMbps)
        else delete nextSettings.downMbps
      }

      if (supportsTcpBrutal) {
        settingsChanged = true
        if (brutalEnabled || brutalEngine || brutalStrategy || brutalRateMbps > 0 || brutalCwndGain > 0) {
          nextSettings.tcpBrutal = {
            enabled: brutalEnabled,
            ...(brutalEngine ? { engine: brutalEngine } : {}),
            ...(brutalStrategy ? { strategy: brutalStrategy } : {}),
            ...(brutalRateMbps > 0 ? { rate_mbps: Number(brutalRateMbps) } : {}),
            ...(brutalCwndGain > 0 ? { cwnd_gain: Number(brutalCwndGain) } : {}),
          }
        } else {
          delete nextSettings.tcpBrutal
        }
      }

      if (settingsChanged) {
        patch.settings_json = JSON.stringify(nextSettings)
      }
      await apiFetch(`./api/inbounds/${inb.ID}`, {
        method: 'PUT',
        body: JSON.stringify(patch),
      })
      notify('入站配置已更新并热下发至 Agent')
      onSaved()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
      <form
        onSubmit={submit}
        data-edit-inbound-modal="true"
        className="m-card w-full max-w-3xl h-[min(84vh,720px)] flex flex-col overflow-hidden text-[13px]"
      >
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div className="text-base font-bold">
            编辑节点 · {inb.Name} <span className="ml-1.5 text-xs font-mono m-muted">({inb.Protocol.toUpperCase()})</span>
          </div>
          <button type="button" onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className="p-6 overflow-y-auto no-scrollbar flex-1">
        <div className="grid grid-cols-2 gap-3.5">
          <div>
            <label className="block m-muted mb-1">节点显示名称</label>
            <input className="m-input w-full" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div>
            <label className="block m-muted mb-1">监听端口</label>
            <input type="number" className="m-input w-full font-mono" value={port} onChange={(e) => setPort(Number(e.target.value))} />
          </div>

          {isStandardTls && (
            <div className="col-span-2">
              <TlsCertConfigPanel
                protoLabel={inb.Protocol.toUpperCase()}
                certSource={certSource}
                setCertSource={setCertSource}
                sni={sni}
                setSni={setSni}
                tlsCertPem={tlsCertPem}
                setTlsCertPem={setTlsCertPem}
                tlsKeyPem={tlsKeyPem}
                setTlsKeyPem={setTlsKeyPem}
                certSha256={certSha256}
                setCertSha256={setCertSha256}
                certFile={certFile}
                setCertFile={setCertFile}
                keyFile={keyFile}
                setKeyFile={setKeyFile}
                customInputMode={customInputMode}
                setCustomInputMode={setCustomInputMode}
                certMeta={certMeta}
                setCertMeta={setCertMeta}
                notify={notify}
              />
            </div>
          )}

          {isReality && (
            <div className="col-span-2 space-y-2">
              <div className="flex items-end gap-2">
                <div className="flex-1">
                  <label className="block m-muted mb-1">
                    SNI / 伪装域名（REALITY 自动拦截 Cloudflare 防偷流量）
                  </label>
                  <input
                    className="m-input w-full font-mono"
                    value={sni}
                    onChange={(e) => {
                      setSni(e.target.value)
                      setAllowCdnSni(false)
                    }}
                  />
                </div>
                <button
                  type="button"
                  onClick={checkEditSNI}
                  disabled={checkingSni}
                  className="px-3 py-2 rounded-xl m-card border m-border font-medium inline-flex items-center gap-1 whitespace-nowrap"
                >
                  <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                  {checkingSni ? '检测中...' : '一键测 SNI 延迟'}
                </button>
              </div>

              {typedSniRes?.is_cloudflare && (
                <div className="p-3 rounded-xl border border-red-400/50 bg-red-500/10 text-red-600 dark:text-red-300 space-y-2">
                  <div className="flex items-start gap-2 font-semibold">
                    <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                    <span>{typedSniRes.warning}</span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {fastestSafeSni && (
                      <button
                        type="button"
                        onClick={() => {
                          setSni(fastestSafeSni.domain)
                          setAllowCdnSni(false)
                        }}
                        className="px-2.5 py-1 rounded-lg bg-emerald-600 text-white font-medium"
                      >
                        一键换为安全目标 {fastestSafeSni.domain} ({fastestSafeSni.rtt_ms}ms)
                      </button>
                    )}
                    <label className="inline-flex items-center gap-1 text-[11px] cursor-pointer">
                      <input
                        type="checkbox"
                        checked={allowCdnSni}
                        onChange={(e) => setAllowCdnSni(e.target.checked)}
                      />
                      仍要忽略风险强制保存（不推荐）
                    </label>
                  </div>
                </div>
              )}

              {sniCheckRes && (
                <div className="flex flex-wrap gap-1.5">
                  {sniCheckRes.map((r: any, i: number) => {
                    const tag = r.is_cloudflare
                      ? 'CF高危禁偷'
                      : !r.reachable
                        ? '不可达'
                        : `${r.tls13 ? 'TLS1.3' : 'TLS1.2'}${r.h2 ? '+H2' : ''}${r.cert_chain_bytes > 5200 ? '·证书过大' : ''}`
                    return (
                      <button
                        key={i}
                        type="button"
                        title={r.warning || r.error || `IP ${r.resolved_ip || '-'} · 证书 ${r.cert_chain_bytes || 0}B`}
                        onClick={() => {
                          setSni(r.domain)
                          setAllowCdnSni(false)
                        }}
                        className={`px-2 py-0.5 rounded-full text-[10px] font-mono ${
                          r.is_cloudflare
                            ? 'bg-red-500/15 text-red-600 border border-red-400/40'
                            : r.recommended
                              ? 'm-teal-pill'
                              : 'm-card m-muted'
                        }`}
                      >
                        {r.domain} · {tag} · {r.rtt_ms}ms
                      </button>
                    )
                  })}
                </div>
              )}
            </div>
          )}

          {protoLower === 'anytls' && (
            <div className="col-span-2">
              <label className="block m-muted mb-1">AnyTLS Padding Scheme</label>
              <textarea
                rows={4}
                className="m-input w-full font-mono text-[11px]"
                value={anytlsPadding}
                onChange={(e) => setAnytlsPadding(e.target.value)}
              />
            </div>
          )}

          <div className="col-span-2">
            <label className="block m-muted mb-1">节点标签 (逗号分隔)</label>
            <input className="m-input w-full" value={tagsStr} onChange={(e) => setTagsStr(e.target.value)} />
          </div>

          {protoLower === 'hysteria2' && (
            <>
              <div className="col-span-2">
                <label className="block m-muted mb-1">UDP 端口跳跃范围</label>
                <input className="m-input w-full font-mono" value={portHop} onChange={(e) => setPortHop(e.target.value)} />
              </div>
              <div className="col-span-2">
                <label className="block m-muted mb-1">Salamander UDP 混淆密码（留空关闭）</label>
                <input className="m-input w-full font-mono" value={hy2ObfsPwd} onChange={(e) => setHy2ObfsPwd(e.target.value)} />
              </div>
              <div>
                <label className="block m-muted mb-1">服务端上行上限 (Mbps)</label>
                <input type="number" min={0} className="m-input w-full font-mono" value={hy2UpMbps} onChange={(e) => setHy2UpMbps(Number(e.target.value))} />
              </div>
              <div>
                <label className="block m-muted mb-1">服务端下行上限 (Mbps)</label>
                <input type="number" min={0} className="m-input w-full font-mono" value={hy2DownMbps} onChange={(e) => setHy2DownMbps(Number(e.target.value))} />
              </div>
            </>
          )}

          <div>
            <label className="block m-muted mb-1">入口双栈策略</label>
            <SkinSelect
              value={entryMode}
              onChange={setEntryMode}
              options={IP_MODE_OPTIONS}
              className="w-full"
              testId="edit-entry-mode"
            />
          </div>
          <div>
            <label className="block m-muted mb-1">出口双栈策略</label>
            <SkinSelect
              value={exitMode}
              onChange={setExitMode}
              options={IP_MODE_OPTIONS}
              className="w-full"
              testId="edit-exit-mode"
            />
          </div>

          {supportsTcpBrutal && (
            <div className="col-span-2 p-3.5 rounded-2xl m-subtle border m-border space-y-3">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  <Flame className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                  <div>
                    <div className="text-xs font-bold">TCP 狂暴透明接管（TCP Brutal v2 / Skyline Speeder）</div>
                    <div className="text-[11px] m-muted">
                      服务端单边暴力发包抗丢包抢带宽，客户端订阅零改动（若所属服务器未装内核，点「节点管理」右上角「狂暴加速」即可一键安装）
                    </div>
                  </div>
                </div>
                <button
                  type="button"
                  data-edit-brutal-toggle="true"
                  onClick={() => setBrutalEnabled((v) => !v)}
                  className={`px-3 py-1 rounded-full text-xs font-bold cursor-pointer ${
                    brutalEnabled ? 'm-rose-pill' : 'm-card m-muted border m-border'
                  }`}
                >
                  {brutalEnabled ? '⚡ 已开启接管' : '未开启'}
                </button>
              </div>

              {brutalEnabled && (
                <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 pt-1 text-xs">
                  <div>
                    <label className="block text-[11px] m-muted mb-1">加速引擎</label>
                    <SkinSelect
                      value={brutalEngine}
                      onChange={setBrutalEngine}
                      options={[
                        { value: '', label: '跟随服务器默认' },
                        { value: 'brutal', label: 'TCP Brutal v2' },
                        { value: 'skyline', label: 'Skyline eBPF' },
                      ]}
                      className="w-full"
                    />
                  </div>
                  <div>
                    <label className="block text-[11px] m-muted mb-1">多用户隔离模式</label>
                    <SkinSelect
                      value={brutalStrategy}
                      onChange={setBrutalStrategy}
                      options={[
                        { value: '', label: '跟随服务器默认' },
                        { value: 'smart_auto', label: '自适应融合引擎（推荐）' },
                        { value: 'global_pool', label: '单人免隔离共享池' },
                      ]}
                      className="w-full"
                    />
                  </div>
                  <div>
                    <label className="block text-[11px] m-muted mb-1">独立速率上限 (0=总池)</label>
                    <input
                      type="number"
                      min={0}
                      max={20000}
                      className="m-input w-full font-mono"
                      value={brutalRateMbps}
                      onChange={(e) => setBrutalRateMbps(Math.max(0, Number(e.target.value) || 0))}
                    />
                  </div>
                  <div>
                    <label className="block text-[11px] m-muted mb-1">窗口增益 (0=默认)</label>
                    <SkinSelect
                      value={String(brutalCwndGain || 0)}
                      onChange={(v) => setBrutalCwndGain(Number(v) || 0)}
                      options={[
                        { value: '0', label: '跟随服务器默认' },
                        { value: '15', label: '1.5× 标准' },
                        { value: '20', label: '2.0× 激进' },
                        { value: '25', label: '2.5× 强力' },
                        { value: '30', label: '3.0× 暴躁' },
                      ]}
                      className="w-full"
                    />
                  </div>
                </div>
              )}
            </div>
          )}
        </div>
        </div>
        <div className="px-6 py-4 border-t m-border flex justify-end gap-2.5 shrink-0">
          <button type="button" onClick={onClose} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
            取消
          </button>
          <button type="submit" disabled={saving} className="px-5 py-2 rounded-xl m-cocoa font-medium text-[13px] cursor-pointer">
            {saving ? '保存中...' : '保存并热同步'}
          </button>
        </div>
      </form>
    </div>
  )
}

