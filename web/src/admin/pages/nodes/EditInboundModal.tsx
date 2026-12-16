import { useAccess } from '../../adminRole'
import { tr } from '../../../shared/language.ts'
import { useSniCheck } from './useSniCheck'
import React, { useEffect, useMemo, useState } from 'react'
import { AlertTriangle, CheckCircle2, Eye, EyeOff, Flame, KeyRound, Lock, RefreshCw, ShieldCheck, Sparkles, X } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { InboundModel, NodeSummary, ToastFn } from '../../types'
import { CertMetaSummary, DEFAULT_ANYTLS_PADDING, IP_MODE_OPTIONS, ManagedCertItem, TlsCertSource } from './nodeTypes'
import {
  accelerationLevels,
  bandwidthModes,
  serverBandwidthMode,
  buildInboundEditRequest,
  createInboundEditInitial,
} from './inboundEdit'
import { parseMasterBrutalConfig } from '../drool/brutalTask'
import { TlsCertConfigPanel } from './TlsCertConfigPanel'

export const EditInboundModal: React.FC<{
  inb: InboundModel
  server?: NodeSummary
  notify: ToastFn
  onClose: () => void
  onSaved: () => void
}> = ({ inb, server, notify, onClose, onSaved }) => {
  const access = useAccess()
  const defaults = useMemo(() => parseMasterBrutalConfig(server?.brutal_config_json), [server?.brutal_config_json])
  const mode = serverBandwidthMode(defaults?.strategy)
  const modeLabel = bandwidthModes.find(item => item.value === mode)?.label
  const inheritedGain = ((defaults?.cwnd_gain || 20) / 10).toFixed(1)
  const initial = useMemo(() => createInboundEditInitial(inb), [inb])
  const { settingsValid, isStandardTls, supportsTcpBrutal, protoLower } = initial
  const isReality = inb.TLSMode?.toLowerCase() === 'reality'

  const [name, setName] = useState(initial.draft.name)
  const [port, setPort] = useState(initial.draft.port)
  const [portHop, setPortHop] = useState(initial.draft.portHop)
  const [sni, setSni] = useState(initial.draft.sni)
  const [certSource, setCertSource] = useState<TlsCertSource>(initial.draft.certSource)
  const [tlsCertPem, setTlsCertPem] = useState<string>(initial.draft.tlsCertPem)
  const [tlsKeyPem, setTlsKeyPemState] = useState<string>(initial.draft.tlsKeyPem)
  const [keyPemModified, setKeyPemModified] = useState<boolean>(false)
  const [certSha256, setCertSha256] = useState<string>(initial.draft.certSha256)
  const [certFile, setCertFile] = useState<string>(initial.draft.certFile)
  const [keyFile, setKeyFile] = useState<string>(initial.draft.keyFile)
  const [customInputMode, setCustomInputMode] = useState<'path' | 'pem'>(initial.draft.customInputMode)
  const [certMeta, setCertMeta] = useState<CertMetaSummary | null>(null)
  const [anytlsPadding, setAnytlsPadding] = useState<string>(initial.draft.anytlsPadding)
  const [hy2ObfsPwd, setHy2ObfsPwd] = useState<string>(initial.draft.hy2ObfsPwd)
  const [hy2UpMbps, setHy2UpMbps] = useState<number>(initial.draft.hy2UpMbps)
  const [hy2DownMbps, setHy2DownMbps] = useState<number>(initial.draft.hy2DownMbps)
  const [brutalEnabled, setBrutalEnabled] = useState<boolean>(initial.draft.brutalEnabled)
  const [brutalStrategy, setBrutalStrategy] = useState<string>(initial.draft.brutalStrategy)
  const [brutalRateMbps, setBrutalRateMbps] = useState<number>(initial.draft.brutalRateMbps)
  const [brutalCwndGain, setBrutalCwndGain] = useState<number>(initial.draft.brutalCwndGain)
  const [entryMode, setEntryMode] = useState(initial.draft.entryMode)
  const [exitMode, setExitMode] = useState(initial.draft.exitMode)
  const [tagsStr, setTagsStr] = useState(initial.draft.tagsStr)
  const [allowCdnSni, setAllowCdnSni] = useState(false)
  const [saving, setSaving] = useState(false)

  const setTlsKeyPem = (value: string) => {
    setKeyPemModified(true)
    setTlsKeyPemState(value)
  }

  const { typedSniRes, sniCheckRes, fastestSafeSni, checkingSni, sniStatus, checkSni } = useSniCheck(
    inb.NodeID, sni, isReality,
  )
  useEffect(() => setAllowCdnSni(false), [inb.NodeID, isReality, sni])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    const built = buildInboundEditRequest(
      inb,
      initial,
      {
        name,
        port,
        portHop,
        sni,
        certSource,
        tlsCertPem,
        tlsKeyPem,
        keyPemModified,
        certSha256,
        certFile,
        keyFile,
        customInputMode,
        anytlsPadding,
        hy2ObfsPwd,
        hy2UpMbps,
        hy2DownMbps,
        brutalEnabled,
        brutalEngine: '',
        brutalStrategy,
        brutalRateMbps,
        brutalCwndGain,
        entryMode,
        exitMode,
        tagsStr,
      },
      { allowCdnSni },
    )
    if (!built.ok) {
      notify(built.error, 'err')
      return
    }
    if (!built.hasChanges) {
      notify(tr('配置未发生变化', 'No configuration changes'))
      onClose()
      return
    }
    setSaving(true)
    try {
      await apiFetch(`./api/inbounds/${inb.ID}`, {
        method: 'PUT',
        headers: built.headers,
        body: JSON.stringify(built.patch),
      })
      notify(tr('配置已保存，等待节点同步', 'Settings saved. Waiting for node sync.'))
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
            {tr('编辑节点 ·', 'Edit node ·')} {inb.Name} <span className="ml-1.5 text-xs font-mono m-muted">({inb.Protocol.toUpperCase()})</span>
          </div>
          <button type="button" onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className="p-6 overflow-y-auto no-scrollbar flex-1">
        {!settingsValid && (
          <div className="mb-3.5 p-3 rounded-xl border border-amber-400/50 bg-amber-500/10 text-amber-700 dark:text-amber-300 text-xs flex items-start gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <span>{tr('当前入站的高级设置 JSON 格式已损坏，已锁定证书与协议高级参数以防静默重建覆盖；仍可修改名称、标签等基础字段。', 'Invalid advanced inbound JSON. Certificate and advanced protocol settings are locked to avoid overwriting them. You can still edit basic fields such as name and tags.')}</span>
          </div>
        )}
        <div className="grid grid-cols-2 gap-3.5">
          <div>
            <label className="block m-muted mb-1">{tr('节点显示名称', 'Node display name')}</label>
            <input className="m-input w-full" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('监听端口', 'Listening port')}</label>
            <input type="number" className="m-input w-full font-mono" value={port} onChange={(e) => setPort(Number(e.target.value))} />
          </div>

          {isStandardTls && settingsValid && (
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
                    {tr('REALITY 目标域名（SNI）', 'REALITY target domain (SNI)')}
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
                  onClick={checkSni}
                  disabled={checkingSni}
                  className="px-3 py-2 rounded-xl m-card border m-border font-medium inline-flex items-center gap-1 whitespace-nowrap"
                >
                  <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                  {checkingSni ? tr('检测中...', 'Checking…') : tr('比较候选域名', 'Compare domains')}
                </button>
              </div>

              <p role="status" className="text-xs m-muted">{sniStatus}</p>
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
                        {tr('一键换为安全目标', 'Switch to a safe target')} {fastestSafeSni.domain} ({fastestSafeSni.rtt_ms}ms)
                      </button>
                    )}
                    <label className="inline-flex items-center gap-1 text-[11px] cursor-pointer">
                      <input
                        type="checkbox"
                        checked={allowCdnSni}
                        onChange={(e) => setAllowCdnSni(e.target.checked)}
                      />
                      {tr('仍要忽略风险强制保存（不推荐）', 'Save despite risks (not recommended)')}
                    </label>
                  </div>
                </div>
              )}

              {sniCheckRes && (
                <div className="flex flex-wrap gap-1.5">
                  {sniCheckRes.map((r: any, i: number) => {
                    const tag = r.is_cloudflare
                      ? tr('CF高危禁偷', 'High-risk CF target')
                      : !r.reachable
                        ? tr('不可达', 'Unreachable')
                        : `${r.tls13 ? 'TLS1.3' : 'TLS1.2'}${r.h2 ? '+H2' : ''}${r.cert_chain_bytes > 5200 ? tr('·证书过大', '· Certificate too large') : ''}`
                    return (
                      <button
                        key={i}
                        type="button"
                        title={r.warning || r.error || tr('IP {0} · 证书 {1}B', 'IP {0} · Certificate {1}B', r.resolved_ip || '-', r.cert_chain_bytes || 0)}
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

          {protoLower === 'anytls' && settingsValid && (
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
            <label className="block m-muted mb-1">{tr('节点标签 (逗号分隔)', 'Node tags (comma-separated)')}</label>
            <input className="m-input w-full" value={tagsStr} onChange={(e) => setTagsStr(e.target.value)} />
          </div>

          {protoLower === 'hysteria2' && (
            <>
              <div className="col-span-2">
                <label className="block m-muted mb-1">{tr('UDP 端口跳跃范围', 'UDP port hopping range')}</label>
                <input className="m-input w-full font-mono" value={portHop} onChange={(e) => setPortHop(e.target.value)} />
              </div>
              {settingsValid && (
                <>
                  <div className="col-span-2">
                    <label className="block m-muted mb-1">{tr('Salamander UDP 混淆密码（留空关闭）', 'Salamander UDP obfuscation password (blank to disable)')}</label>
                    <input className="m-input w-full font-mono" value={hy2ObfsPwd} onChange={(e) => setHy2ObfsPwd(e.target.value)} />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('服务端上行上限 (Mbps)', 'Server upload limit (Mbps)')}</label>
                    <input type="number" min={0} className="m-input w-full font-mono" value={hy2UpMbps} onChange={(e) => setHy2UpMbps(Number(e.target.value))} />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('服务端下行上限 (Mbps)', 'Server download limit (Mbps)')}</label>
                    <input type="number" min={0} className="m-input w-full font-mono" value={hy2DownMbps} onChange={(e) => setHy2DownMbps(Number(e.target.value))} />
                  </div>
                </>
              )}
            </>
          )}

          <div>
            <label className="block m-muted mb-1">{tr('入口双栈策略', 'Dual-stack entry')}</label>
            <SkinSelect
              value={entryMode}
              onChange={setEntryMode}
              options={IP_MODE_OPTIONS}
              className="w-full"
              testId="edit-entry-mode"
            />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('出口双栈策略', 'Dual-stack exit')}</label>
            <SkinSelect
              value={exitMode}
              onChange={setExitMode}
              options={IP_MODE_OPTIONS}
              className="w-full"
              testId="edit-exit-mode"
            />
          </div>

          {access.servers === 'write' && supportsTcpBrutal && settingsValid && (
            <div className="col-span-2 p-3.5 rounded-2xl m-subtle border m-border space-y-3">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  <Flame className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                  <div>
                    <div className="text-sm font-bold">{tr('节点加速 · S13 TCP Brutal', 'Node acceleration · S13 TCP Brutal')}</div>
                    <div className="text-xs m-muted mt-1">
                      {tr('先在「节点管理」右上角的「狂暴加速」里安装加速引擎、设置服务器带宽。开启后不用重新导入订阅。', 'Open Acceleration at the top right of Nodes to install the engine and set bandwidth. You won’t need to reimport subscriptions.')}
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
                  {brutalEnabled ? tr('⚡ 已开启加速', '⚡ Acceleration on') : tr('未开启', 'Off')}
                </button>
              </div>

              {brutalEnabled && (
                <div className="grid grid-cols-1 md:grid-cols-3 gap-3 pt-1 text-xs">
                  <div>
                    <label className="block text-[13px] mb-1.5">{tr('带宽分配方式', 'Bandwidth allocation')}</label>
                    <SkinSelect
                      ariaLabel={tr('节点带宽分配方式', 'Node bandwidth allocation')}
                      value={brutalStrategy}
                      onChange={setBrutalStrategy}
                      options={[
                        { value: '', label: server ? tr('跟随服务器 · {0}', 'Use server setting · {0}', modeLabel) : tr('跟随服务器', 'Use server setting'), description: tr('服务器改设置时一起更新。', 'Updates when the server setting changes.') },
                        ...bandwidthModes,
                      ]}
                      className="w-full"
                    />
                  </div>
                  <div>
                    <label className="block text-[13px] mb-1.5" htmlFor="node-rate">{tr('节点限速 (Mbps)', 'Node speed limit (Mbps)')}</label>
                    <input
                      type="number"
                      min={0}
                      max={20000}
                      id="node-rate"
                      placeholder={tr('留空共用服务器带宽', 'Blank to share server bandwidth')}
                      className="m-input w-full font-mono"
                      value={brutalRateMbps ? String(brutalRateMbps) : ''}
                      onChange={(e) => {
                        const v = e.target.value.trim()
                        setBrutalRateMbps(Number(v))
                      }}
                    />
                  </div>
                  <div>
                    <label className="block text-[13px] mb-1.5">{tr('加速力度', 'Acceleration level')}</label>
                    <SkinSelect
                      ariaLabel={tr('节点加速力度', 'Node acceleration level')}
                      value={String(brutalCwndGain || 0)}
                      onChange={(v) => setBrutalCwndGain(Number(v))}
                      options={[
                        { value: '0', label: server ? tr('跟随服务器 · {0}×', 'Use server setting · {0}×', inheritedGain) : tr('跟随服务器', 'Use server setting') },
                        ...accelerationLevels,
                      ]}
                      className="w-full"
                    />
                  </div>
                  <p className="md:col-span-3 text-xs m-muted leading-relaxed">
                    {server && <>「{server.name}{tr('」默认采用', '” defaults to')}{modeLabel}。 </>}
                    {brutalStrategy ? tr('已单独指定分配方式，服务器改设置时不跟着变。', 'This node has its own allocation policy. Server changes will not affect it.') : tr('在「狂暴加速」里修改服务器默认分配方式。', 'Change the server default under Acceleration.')}
                    {tr('节点限速留空就共用服务器带宽，单独限速可填 5–20000 的整数。', 'Leave blank to share server bandwidth or enter a whole number from 5 to 20000 for a dedicated limit.')}
                  </p>
                </div>
              )}
            </div>
          )}
        </div>
        </div>
        <div className="px-6 py-4 border-t m-border flex justify-end gap-2.5 shrink-0">
          <button type="button" onClick={onClose} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
            {tr('取消', 'Cancel')}
          </button>
          <button type="submit" disabled={saving} className="px-5 py-2 rounded-xl m-cocoa font-medium text-[13px] cursor-pointer">
            {saving ? tr('保存中...', 'Saving…') : tr('保存配置', 'Save configuration')}
          </button>
        </div>
      </form>
    </div>
  )
}

