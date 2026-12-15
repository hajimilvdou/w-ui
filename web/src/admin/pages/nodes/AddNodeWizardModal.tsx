import React, { useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, ArrowRight, CheckCircle2, ChevronDown, ChevronUp, Eye, EyeOff, Globe, KeyRound, Lock, RefreshCw, ShieldCheck, Sparkles, X } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { RegionFlag } from '@shared/Flags'
import { SkinSelect } from '@shared/SkinSelect'
import { NodeSummary, ToastFn } from '../../types'
import { CertMetaSummary, DEFAULT_ANYTLS_PADDING, IP_MODE_OPTIONS, ManagedCertItem, TlsCertSource } from './nodeTypes'
import { TlsCertConfigPanel } from './TlsCertConfigPanel'
import { enableLocalServer } from '../servers/serverList'
import {
  buildSniCheckDomains,
  findFastestSafeSni,
  findTypedSniResult,
  parseSniCheckOutput,
  validateStandardTlsCertInput,
} from './inboundEdit'

type WizardProto = 'vless' | 'anytls' | 'hysteria2' | 'trojan' | 'vmess' | 'ss2022' | 'socks5' | 'http'

const PROTOCOL_CARDS: { id: WizardProto; title: string; sub: string; badge?: string }[] = [
  { id: 'vless', title: 'VLESS', sub: 'Vision/XHTTP/REALITY', badge: '推荐' },
  { id: 'anytls', title: 'AnyTLS', sub: '抗 TLS-in-TLS 指纹', badge: '新' },
  { id: 'hysteria2', title: 'Hysteria2', sub: '抗丢包 QUIC / UDP' },
  { id: 'trojan', title: 'Trojan', sub: '全客户端通用 TLS' },
  { id: 'vmess', title: 'VMess (AEAD)', sub: '套 CF CDN 救活 IP' },
  { id: 'ss2022', title: 'Shadowsocks', sub: '2022 · 经典 AEAD' },
  { id: 'socks5', title: 'SOCKS5 入站', sub: '指纹浏览器 / TG 直连' },
  { id: 'http', title: 'HTTP 代理', sub: '独立账号密码直连' },
]

const protoDisplaySuffix = (p: WizardProto): string => {
  switch (p) {
    case 'vless':
      return 'VLESS'
    case 'anytls':
      return 'AnyTLS'
    case 'hysteria2':
      return 'Hysteria2'
    case 'trojan':
      return 'Trojan'
    case 'vmess':
      return 'VMess'
    case 'ss2022':
      return 'SS2022'
    case 'socks5':
      return 'SOCKS5'
    case 'http':
      return 'HTTP'
  }
}

export const AddNodeWizardModal: React.FC<{
  nodes: NodeSummary[]
  notify: ToastFn
  onClose: () => void
  onCreated: () => void
  onNodesChanged?: () => void
}> = ({ nodes, notify, onClose, onCreated, onNodesChanged }) => {
  const defaultProxyNode = nodes.find((n) => !n.monitor_only) || nodes[0]
  const [step, setStep] = useState<1 | 2>(1)
  const [nodeId, setNodeId] = useState<number>(defaultProxyNode?.id || 0)
  const [proto, setProto] = useState<WizardProto>('vless')
  const [name, setName] = useState<string>(defaultProxyNode ? `${defaultProxyNode.name}-VLESS` : '')
  const [nameManuallyEdited, setNameManuallyEdited] = useState(false)
  const [transport, setTransport] = useState<'tcp' | 'xhttp' | 'ws' | 'httpupgrade' | 'grpc'>('tcp')
  const [tlsMode, setTlsMode] = useState<'reality' | 'tls' | 'none'>('reality')
  const [port, setPort] = useState(443)
  const [portHop, setPortHop] = useState('')
  const [hy2ObfsPwd, setHy2ObfsPwd] = useState('')
  const [hy2UpMbps, setHy2UpMbps] = useState<number>(0)
  const [hy2DownMbps, setHy2DownMbps] = useState<number>(0)
  const [anytlsPadding, setAnytlsPadding] = useState(DEFAULT_ANYTLS_PADDING)
  const [anytlsAlpn, setAnytlsAlpn] = useState('h2,http/1.1')
  const [sni, setSni] = useState('aws.amazon.com')
  const [certSource, setCertSource] = useState<TlsCertSource>('acme')
  const [tlsCertPem, setTlsCertPem] = useState('')
  const [tlsKeyPem, setTlsKeyPem] = useState('')
  const [certSha256, setCertSha256] = useState('')
  const [certFile, setCertFile] = useState('')
  const [keyFile, setKeyFile] = useState('')
  const [customInputMode, setCustomInputMode] = useState<'path' | 'pem'>('path')
  const [certMeta, setCertMeta] = useState<CertMetaSummary | null>(null)
  const [privateKey, setPrivateKey] = useState('')
  const [publicKey, setPublicKey] = useState('')
  const [shortId, setShortId] = useState('')
  const [ssMethod, setSsMethod] = useState('2022-blake3-aes-128-gcm')
  const [ssServerKey, setSsServerKey] = useState('')
  const [wsPath, setWsPath] = useState('/w-stream')
  const [wsHost, setWsHost] = useState('')
  const [entryMode, setEntryMode] = useState('dual_prefer_v4')
  const [exitMode, setExitMode] = useState('dual_prefer_v4')
  const [tagsStr, setTagsStr] = useState('自建')
  const [sniCheckRes, setSniCheckRes] = useState<any[] | null>(null)
  const [checkingSni, setCheckingSni] = useState(false)
  const [allowCdnSni, setAllowCdnSni] = useState(false)
  const [saving, setSaving] = useState(false)
  const [enablingLocal, setEnablingLocal] = useState(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const handleEnableLocal = async () => {
    if (enablingLocal) return
    setEnablingLocal(true)
    try {
      const res = await enableLocalServer()
      if (!mountedRef.current) return
      setNodeId(res.node.id)
      if (!nameManuallyEdited) {
        setName(`${res.node.name}-${protoDisplaySuffix(proto)}`)
      }
      notify(`已一键启用本机节点「${res.node.name}」${res.online ? '并上线就绪！' : '，正在连接中...'}`)
      onNodesChanged?.()
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || '启用本机节点失败', 'err')
    } finally {
      if (mountedRef.current) setEnablingLocal(false)
    }
  }

  const selectedServer = nodes.find((n) => n.id === nodeId)
  const isSS2022 = ssMethod.startsWith('2022-')
  const supportsTransport = proto === 'vless' || proto === 'trojan' || proto === 'vmess'
  const supportsReality = (proto === 'vless' || proto === 'trojan') && tlsMode === 'reality'
  const usesStandardTls =
    proto === 'anytls' ||
    proto === 'hysteria2' ||
    (supportsTransport && (proto === 'vmess' ? tlsMode !== 'none' : tlsMode === 'tls'))
  const needsSNI = supportsReality || usesStandardTls

  const selectProto = (p: WizardProto) => {
    setProto(p)
    setAllowCdnSni(false)
    if (!nameManuallyEdited && selectedServer) {
      setName(`${selectedServer.name}-${protoDisplaySuffix(p)}`)
    }
    switch (p) {
      case 'vless':
        setTransport('tcp')
        setTlsMode('reality')
        setPort(443)
        setSni('aws.amazon.com')
        break
      case 'anytls':
        setTlsMode('tls')
        setCertSource('acme')
        setPort(8443)
        setSni('')
        break
      case 'hysteria2':
        setTlsMode('tls')
        setCertSource('acme')
        setPort(8443)
        setSni('')
        break
      case 'trojan':
        setTransport('tcp')
        setTlsMode('tls')
        setCertSource('acme')
        setPort(443)
        setSni('')
        break
      case 'vmess':
        setTransport('ws')
        setTlsMode('tls')
        setCertSource('acme')
        setPort(8443)
        setSni('')
        setWsPath('/w-vmess')
        break
      case 'ss2022':
        setTlsMode('none')
        setPort(10443)
        break
      case 'socks5':
        setTlsMode('none')
        setPort(10808)
        break
      case 'http':
        setTlsMode('none')
        setPort(18080)
        break
    }
  }

  const handleTlsModeChange = (nextTls: 'reality' | 'tls' | 'none') => {
    setTlsMode(nextTls)
    if (nextTls === 'reality') {
      if (!sni.trim() || sni.trim() === 'www.bing.com') setSni('aws.amazon.com')
    } else if (nextTls === 'tls') {
      if (certSource === 'acme' && sni.trim() === 'aws.amazon.com') setSni('')
      if (certSource === 'self_signed' && !sni.trim()) setSni('www.bing.com')
    }
  }

  const genReality = async () => {
    try {
      const kp = await apiFetch('./api/tools/gen-reality-keys')
      setPrivateKey(kp.private_key || '')
      setPublicKey(kp.public_key || '')
      setShortId(kp.short_id || '')
      notify('已生成 X25519 REALITY 密钥对与 ShortID')
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const genSS2022 = async () => {
    try {
      const bits = ssMethod.includes('256') ? 256 : 128
      const res = await apiFetch(`./api/tools/gen-ss2022-key?bits=${bits}`)
      setSsServerKey(res.key)
      notify('已生成 SS2022 服务端密钥')
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const genSalamander = () => {
    const chars = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789'
    const buf = new Uint8Array(16)
    window.crypto.getRandomValues(buf)
    setHy2ObfsPwd(Array.from(buf, (b) => chars[b % chars.length]).join(''))
  }

  const checkRemoteSNI = async () => {
    if (!nodeId) return
    setCheckingSni(true)
    const domains = buildSniCheckDomains(sni)
    try {
      const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
        method: 'POST',
        body: JSON.stringify({
          action: 'check_sni',
          payload: { domains },
        }),
      })
      if (res?.ok !== false && res?.output) {
        setSniCheckRes(parseSniCheckOutput(res.output))
        return
      }
      throw new Error(res?.error || 'agent check_sni failed')
    } catch {
      try {
        const fb = await apiFetch(`./api/tools/check-sni?domains=${encodeURIComponent(domains.join(','))}`)
        setSniCheckRes(fb)
      } catch (err: any) {
        notify('检测失败: ' + err.message, 'err')
      }
    } finally {
      setCheckingSni(false)
    }
  }

  const typedSniRes = useMemo(() => findTypedSniResult(sniCheckRes, sni), [sniCheckRes, sni])
  const fastestSafeSni = useMemo(() => findFastestSafeSni(sniCheckRes), [sniCheckRes])

  const tlsCertSettingsFields = useMemo(() => {
    if (!usesStandardTls) return {}
    if (certSource === 'acme') {
      return {
        tlsCertSource: 'acme',
        autoTlsCert: false,
        ...(tlsCertPem.trim() ? { tlsCertPem: tlsCertPem.trim() } : {}),
        ...(tlsKeyPem.trim() ? { tlsKeyPem: tlsKeyPem.trim() } : {}),
        ...(certSha256 ? { certSha256 } : {}),
      }
    }
    if (certSource === 'custom') {
      if (customInputMode === 'path') {
        return {
          tlsCertSource: 'custom',
          autoTlsCert: false,
          ...(certFile.trim() ? { certFile: certFile.trim() } : {}),
          ...(keyFile.trim() ? { keyFile: keyFile.trim() } : {}),
        }
      }
      return {
        tlsCertSource: 'custom',
        autoTlsCert: false,
        ...(tlsCertPem.trim() ? { tlsCertPem: tlsCertPem.trim() } : {}),
        ...(tlsKeyPem.trim() ? { tlsKeyPem: tlsKeyPem.trim() } : {}),
        ...(certSha256 ? { certSha256 } : {}),
      }
    }
    return {
      tlsCertSource: 'self_signed',
      autoTlsCert: true,
    }
  }, [usesStandardTls, certSource, customInputMode, tlsCertPem, tlsKeyPem, certSha256, certFile, keyFile])

  // Build exact engine-compatible SettingsJSON for embedded Xray/AnyTLS compiler & subscription renderer
  const settingsObj = useMemo(() => {
    if (proto === 'anytls') {
      const alpnList = anytlsAlpn
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
      return {
        alpn: alpnList.length > 0 ? alpnList : ['h2', 'http/1.1'],
        paddingScheme: anytlsPadding.trim() || DEFAULT_ANYTLS_PADDING,
        fingerprint: 'chrome',
        ...tlsCertSettingsFields,
      }
    }
    if (proto === 'vless' || proto === 'trojan' || proto === 'vmess') {
      const cleanSni = (sni || (tlsMode === 'reality' ? 'aws.amazon.com' : certSource === 'self_signed' ? 'www.bing.com' : '')).trim()
      const hostOnly = cleanSni.split(':')[0]
      const effTls = proto === 'vmess' && tlsMode === 'reality' ? 'tls' : tlsMode
      const effNet = proto !== 'vless' && transport === 'xhttp' ? 'ws' : transport
      const stream: Record<string, any> = {
        network: effNet,
        security: effTls,
      }
      if (effNet === 'ws') {
        stream.wsSettings = { path: wsPath || '/w-stream', ...(wsHost.trim() ? { host: wsHost.trim() } : {}) }
      } else if (effNet === 'httpupgrade') {
        stream.httpupgradeSettings = { path: wsPath || '/w-stream', ...(wsHost.trim() ? { host: wsHost.trim() } : {}) }
      } else if (effNet === 'xhttp') {
        stream.xhttpSettings = { path: wsPath || '/w-stream', ...(wsHost.trim() ? { host: wsHost.trim() } : {}) }
      } else if (effNet === 'grpc') {
        stream.grpcSettings = { serviceName: (wsPath || 'w-grpc').replace(/^\//, '') }
      }
      if (effTls === 'reality') {
        stream.realitySettings = {
          target: cleanSni.includes(':') ? cleanSni : `${cleanSni}:443`,
          serverNames: [hostOnly],
          privateKey,
          shortIds: [shortId || ''],
          limitFallbackUpload: { afterBytes: 1048576, bytesPerSec: 16384, burstBytesPerSec: 65536 },
          limitFallbackDownload: { afterBytes: 1048576, bytesPerSec: 16384, burstBytesPerSec: 65536 },
        }
      }
      const base: Record<string, any> = {
        fingerprint: 'chrome',
        ...(wsHost.trim() ? { host: wsHost.trim() } : {}),
        ...(effTls === 'tls' ? tlsCertSettingsFields : {}),
        streamSettings: stream,
      }
      if (proto === 'vless') {
        base.flow = effNet === 'tcp' && effTls === 'reality' ? 'xtls-rprx-vision' : ''
      }
      if (effTls === 'reality') {
        base.privateKey = privateKey
        base.publicKey = publicKey
        base.shortId = shortId || ''
        base.shortIds = [shortId || '']
      }
      return base
    }
    if (proto === 'hysteria2') {
      return {
        version: 2,
        ...(hy2ObfsPwd.trim() ? { obfsPassword: hy2ObfsPwd.trim() } : {}),
        ...(hy2UpMbps > 0 ? { upMbps: Number(hy2UpMbps) } : {}),
        ...(hy2DownMbps > 0 ? { downMbps: Number(hy2DownMbps) } : {}),
        ...tlsCertSettingsFields,
        streamSettings: {
          network: 'hysteria',
          security: 'tls',
          hysteriaSettings: { version: 2 },
        },
      }
    }
    if (proto === 'ss2022') {
      return {
        method: ssMethod,
        ...(isSS2022 ? { password: ssServerKey } : {}),
        network: 'tcp,udp',
      }
    }
    return {
      auth: 'password',
      udp: proto === 'socks5',
    }
  }, [
    proto,
    transport,
    tlsMode,
    certSource,
    sni,
    privateKey,
    publicKey,
    shortId,
    wsPath,
    wsHost,
    ssMethod,
    ssServerKey,
    isSS2022,
    hy2ObfsPwd,
    hy2UpMbps,
    hy2DownMbps,
    anytlsPadding,
    anytlsAlpn,
    tlsCertSettingsFields,
  ])

  const previewConfig = useMemo(() => {
    const exitStrategyMap: Record<string, string> = {
      ipv4_only: 'UseIPv4',
      ipv6_only: 'UseIPv6',
      dual_prefer_v4: 'UseIPv4v6',
      dual_prefer_v6: 'UseIPv6v4',
    }
    const coreProto =
      proto === 'hysteria2'
        ? 'hysteria'
        : proto === 'ss2022'
          ? 'shadowsocks'
          : proto === 'socks5'
            ? 'socks'
            : proto
    const redactedSettings: Record<string, any> = { ...settingsObj }
    if (typeof redactedSettings.tlsCertPem === 'string' && redactedSettings.tlsCertPem.length > 60) {
      redactedSettings.tlsCertPem = `[PEM 已载入 · ${redactedSettings.tlsCertPem.length} bytes]`
    }
    if (typeof redactedSettings.tlsKeyPem === 'string' && redactedSettings.tlsKeyPem.length > 60) {
      redactedSettings.tlsKeyPem = `[PRIVATE KEY 已载入 · ${redactedSettings.tlsKeyPem.length} bytes]`
    }
    return {
      engine: proto === 'anytls' ? 'sing-anytls (in-process) + Xray WuiDispatcher' : 'xray-core (in-process)',
      tag: `${proto}-${port}`,
      listen: entryMode === 'ipv4_only' ? '0.0.0.0' : '::',
      port,
      protocol: coreProto,
      entryIPMode: entryMode,
      exitOutboundStrategy: exitStrategyMap[exitMode] || 'UseIPv4v6',
      ...(needsSNI
        ? {
            sniOrDomain:
              sni.trim() || (usesStandardTls && certSource === 'self_signed' ? 'www.bing.com' : '<待填自有域名>'),
          }
        : {}),
      ...(proto === 'hysteria2' && portHop ? { portHopRange: portHop } : {}),
      settings: redactedSettings,
    }
  }, [proto, port, entryMode, exitMode, sni, needsSNI, usesStandardTls, certSource, portHop, settingsObj])

  const submit = async () => {
    if (!nodeId) {
      notify('请先选择一台服务器', 'err')
      return
    }
    if (selectedServer?.monitor_only) {
      notify('所选服务器为「纯监控探针」模式，未启用代理核心，请更换完整纳管服务器', 'err')
      return
    }
    const numPort = Number(port)
    if (!Number.isInteger(numPort) || numPort < 1 || numPort > 65535) {
      notify('监听端口必须是 1 ~ 65535 之间的整数', 'err')
      return
    }
    if (needsSNI && sni.trim().includes('*')) {
      notify('TLS SNI / 域名不能包含通配符 *，请填写具体子域名（如 node.example.com）', 'err')
      return
    }
    if (supportsReality && !privateKey) {
      notify('请点击「生成密钥」以填充 X25519 私钥', 'err')
      return
    }
    if (proto === 'ss2022' && isSS2022 && !ssServerKey) {
      notify('请点击「生成密钥」生成 SS2022 服务端密钥', 'err')
      return
    }
    if (usesStandardTls) {
      const certErr = validateStandardTlsCertInput({
        certSource,
        customInputMode,
        sni,
        tlsCertPem,
        tlsKeyPem,
        certFile,
        keyFile,
      })
      if (certErr) {
        notify(certErr, 'err')
        return
      }
    }
    setSaving(true)
    try {
      const tags = tagsStr
        .split(/[,，]/)
        .map((s) => s.trim())
        .filter(Boolean)
      const effectiveTls =
        proto === 'anytls' || proto === 'hysteria2'
          ? 'tls'
          : proto === 'ss2022' || proto === 'socks5' || proto === 'http'
            ? 'none'
            : proto === 'vmess' && tlsMode === 'reality'
              ? 'tls'
              : tlsMode
      const submitProto = proto === 'ss2022' && !isSS2022 ? 'shadowsocks' : proto
      const effectiveSni = needsSNI
        ? sni.trim() || (usesStandardTls && certSource === 'self_signed' ? 'www.bing.com' : '')
        : ''
      await apiFetch('./api/inbounds', {
        method: 'POST',
        body: JSON.stringify({
          NodeID: nodeId,
          Name: name.trim() || `${selectedServer?.name || 'Node'}-${protoDisplaySuffix(proto)}`,
          Protocol: submitProto,
          ListenPort: numPort,
          PortHopRange: proto === 'hysteria2' ? portHop.trim() : '',
          TLSMode: effectiveTls,
          SNIOrDomain: effectiveSni,
          EntryIPMode: entryMode,
          ExitIPMode: exitMode,
          TagsJSON: JSON.stringify(tags),
          SettingsJSON: JSON.stringify(settingsObj),
          Enabled: true,
          allow_cdn_sni: allowCdnSni,
        }),
      })
      notify('代理节点已创建，等待节点同步')
      onCreated()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  const transportOptions = useMemo(() => {
    const opts = [{ value: 'tcp', label: proto === 'vless' ? 'TCP (Vision)' : 'TCP' }]
    if (proto === 'vless') opts.push({ value: 'xhttp', label: 'XHTTP (抗干扰)' })
    opts.push(
      { value: 'ws', label: 'WebSocket (套 CF)' },
      { value: 'httpupgrade', label: 'HTTPUpgrade (轻量 CDN)' },
      { value: 'grpc', label: 'gRPC' }
    )
    return opts
  }, [proto])

  const tlsModeOptions = useMemo(() => {
    const opts = []
    if (proto === 'vless' || proto === 'trojan') {
      opts.push({ value: 'reality', label: 'REALITY (免证书)' })
    }
    opts.push(
      { value: 'tls', label: '标准 TLS (自有证书 / 自签)' },
      { value: 'none', label: '无加密 (中转 / CF 回源)' }
    )
    return opts
  }, [proto])

  return (
    <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
      <div
        data-node-wizard-modal="true"
        className="m-card w-full max-w-6xl h-[min(92vh,890px)] flex flex-col overflow-hidden"
      >
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div className="flex items-center gap-3">
            <Sparkles className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <div className="text-base font-bold">新增自建代理节点 · 步骤 {step} / 2</div>
          </div>
          <button onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-75 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="p-5 sm:p-6 flex-1 min-h-0 overflow-hidden flex flex-col">
          {step === 1 ? (
            <div className="space-y-4 overflow-y-auto no-scrollbar flex-1 text-[13px]">
              <div className="text-[13px] m-muted">第一步：选择要部署此入站节点的 VPS 服务器（支持双栈检测状态预览）</div>
              {nodes.length === 0 ? (
                <div className="py-10 px-4 text-center space-y-3 rounded-xl m-subtle">
                  <div className="text-[13px] m-muted">
                    当前还没有可用服务器，可直接一键启用本机内置节点，或先在「服务管理」添加远程 VPS
                  </div>
                  <button
                    type="button"
                    disabled={enablingLocal}
                    onClick={handleEnableLocal}
                    data-wizard-enable-local-btn="true"
                    className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa text-xs font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    <Sparkles className="w-3.5 h-3.5" />
                    {enablingLocal ? '正在启用本机节点...' : '一键启用本机节点（免命令直连）'}
                  </button>
                </div>
              ) : (
                <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3.5">
                  {nodes.map((srv) => {
                    const active = srv.id === nodeId
                    return (
                      <button
                        key={srv.id}
                        type="button"
                        disabled={Boolean(srv.monitor_only)}
                        onClick={() => {
                          if (srv.monitor_only) return
                          setNodeId(srv.id)
                          if (!nameManuallyEdited) {
                            setName(`${srv.name}-${protoDisplaySuffix(proto)}`)
                          }
                        }}
                        className={`text-left p-4 rounded-2xl border transition ${
                          srv.monitor_only
                            ? 'm-border m-subtle opacity-45 cursor-not-allowed'
                            : active
                              ? 'border-[var(--m-rose)] m-rose-pill cursor-pointer'
                              : 'm-border m-subtle hover:opacity-90 cursor-pointer'
                        }`}
                      >
                        <div className="flex items-center justify-between mb-1.5">
                          <div className="flex items-center gap-2">
                            <RegionFlag code={srv.region_code} />
                            <span className="text-[13px] font-semibold">{srv.name}</span>
                            {srv.monitor_only && (
                              <span className="px-1.5 py-0.5 rounded text-[10px] m-teal-pill">纯监控</span>
                            )}
                          </div>
                          <span
                            className="w-2 h-2 rounded-full"
                            style={{ background: srv.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                          />
                        </div>
                        <div className="text-xs font-mono opacity-80 truncate">
                          {srv.monitor_only
                            ? '纯监控探针不支持代理入站'
                            : srv.public_host || srv.public_ipv4 || srv.public_ipv6 || '待上报 IP'}
                        </div>
                        <div className="flex items-center gap-1.5 mt-2">
                          {srv.has_ipv4 && (
                            <span className="px-1.5 py-0.5 rounded text-[11px] bg-black/10">IPv4</span>
                          )}
                          {srv.has_ipv6 && (
                            <span className="px-1.5 py-0.5 rounded text-[11px] bg-black/10">IPv6</span>
                          )}
                          <span className="text-[11px] opacity-75 ml-auto">倍率 {srv.traffic_multiplier}x</span>
                        </div>
                      </button>
                    )
                  })}
                </div>
              )}
            </div>
          ) : (
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-5 flex-1 min-h-0">
              {/* Left: Protocol & Dual-Stack Form (zero middle scrollbar layout jump) */}
              <div
                data-wizard-left-col="true"
                className="lg:col-span-7 overflow-y-auto no-scrollbar space-y-3.5 text-[13px]"
              >
                <div className="grid grid-cols-2 gap-3">
                  <div>
                    <label className="block m-muted mb-1">节点显示名称</label>
                    <input
                      className="m-input w-full"
                      value={name}
                      onChange={(e) => {
                        setName(e.target.value)
                        setNameManuallyEdited(e.target.value.trim() !== '')
                      }}
                      placeholder={`例如: ${selectedServer?.name || '日本大阪'}-${protoDisplaySuffix(proto)}`}
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">节点标签 (套餐按标签过滤)</label>
                    <input
                      className="m-input w-full"
                      value={tagsStr}
                      onChange={(e) => setTagsStr(e.target.value)}
                      placeholder="自建, 日本, 流媒体"
                    />
                  </div>
                </div>

                {/* 8 Mainstream Protocol Cards (2 rows of 4) */}
                <div>
                  <label className="block m-muted mb-1.5">核心代理协议（支持全部主流入站类型）</label>
                  <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
                    {PROTOCOL_CARDS.map((card) => (
                      <button
                        key={card.id}
                        type="button"
                        data-proto-card={card.id}
                        onClick={() => selectProto(card.id)}
                        className={`p-2.5 rounded-xl border text-left transition cursor-pointer ${
                          proto === card.id ? 'm-cocoa border-transparent shadow-xs' : 'm-subtle m-border hover:opacity-90'
                        }`}
                      >
                        <div className="flex items-center justify-between gap-1">
                          <span className="font-semibold text-xs">{card.title}</span>
                          {card.badge && (
                            <span
                              className={`px-1.5 py-0.2 rounded text-[10px] font-medium ${
                                proto === card.id ? 'bg-white/20 text-white' : 'm-rose-pill'
                              }`}
                            >
                              {card.badge}
                            </span>
                          )}
                        </div>
                        <div className="text-[11px] opacity-75 mt-0.5 truncate">{card.sub}</div>
                      </button>
                    ))}
                  </div>
                </div>

                {/* Port & Transport / Security */}
                <div className="grid grid-cols-3 gap-3">
                  <div>
                    <label className="block m-muted mb-1">监听端口</label>
                    <input
                      type="number"
                      className="m-input w-full font-mono"
                      value={port}
                      onChange={(e) => setPort(Number(e.target.value))}
                    />
                  </div>

                  {supportsTransport && (
                    <>
                      <div>
                        <label className="block m-muted mb-1">传输方式</label>
                        <SkinSelect
                          value={transport}
                          onChange={(v) => setTransport(v as any)}
                          options={transportOptions}
                          className="w-full"
                          testId="wizard-transport"
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">安全加密</label>
                        <SkinSelect
                          value={proto === 'vmess' && tlsMode === 'reality' ? 'tls' : tlsMode}
                          onChange={(v) => handleTlsModeChange(v as any)}
                          options={tlsModeOptions}
                          className="w-full"
                          testId="wizard-tls-mode"
                        />
                      </div>
                    </>
                  )}

                  {proto === 'anytls' && (
                    <div className="col-span-2">
                      <label className="block m-muted mb-1">TLS ALPN 协议协商</label>
                      <SkinSelect
                        value={anytlsAlpn}
                        onChange={setAnytlsAlpn}
                        options={[
                          { value: 'h2,http/1.1', label: 'h2, http/1.1 (官方推荐)' },
                          { value: 'http/1.1', label: 'http/1.1' },
                          { value: 'h2', label: 'h2' },
                        ]}
                        className="w-full font-mono"
                        testId="wizard-anytls-alpn"
                      />
                    </div>
                  )}

                  {proto === 'hysteria2' && (
                    <div className="col-span-2">
                      <label className="block m-muted mb-1">UDP 端口跳跃范围 (自动写 nftables/iptables)</label>
                      <input
                        className="m-input w-full font-mono"
                        value={portHop}
                        onChange={(e) => setPortHop(e.target.value)}
                        placeholder="留空不开启，例如 20000-29999"
                      />
                    </div>
                  )}

                  {proto === 'ss2022' && (
                    <div className="col-span-2">
                      <label className="block m-muted mb-1">加密套件 (支持 SS2022 及经典 AEAD 多用户)</label>
                      <SkinSelect
                        value={ssMethod}
                        onChange={(nextMethod) => {
                          const prevBits = ssMethod.includes('256') ? 256 : 128
                          const nextBits = nextMethod.includes('256') ? 256 : 128
                          if (!nextMethod.startsWith('2022-') || prevBits !== nextBits) {
                            setSsServerKey('')
                          }
                          setSsMethod(nextMethod)
                        }}
                        options={[
                          { value: '2022-blake3-aes-128-gcm', label: '2022-blake3-aes-128-gcm (SS2022 推荐)' },
                          { value: '2022-blake3-aes-256-gcm', label: '2022-blake3-aes-256-gcm (SS2022)' },
                          { value: 'aes-256-gcm', label: 'aes-256-gcm (经典 AEAD 兼容旧客户端)' },
                          { value: 'aes-128-gcm', label: 'aes-128-gcm (经典 AEAD)' },
                          { value: 'chacha20-ietf-poly1305', label: 'chacha20-ietf-poly1305 (移动端无 AES-NI)' },
                        ]}
                        className="w-full font-mono"
                        testId="wizard-ss-method"
                      />
                    </div>
                  )}

                  {(proto === 'socks5' || proto === 'http') && (
                    <div className="col-span-2 flex items-end">
                      <div className="w-full px-3 py-2 rounded-xl m-teal-pill text-[11px]">
                        强制多用户账密认证 · 自动接入 W-UI 限速 / 30s 计费 / 链式出口
                      </div>
                    </div>
                  )}
                </div>

                {/* AnyTLS Special Section: Built-in sing-anytls + 3-mode Cert + Padding Scheme */}
                {proto === 'anytls' && (
                  <div className="p-3.5 rounded-2xl m-subtle space-y-2.5">
                    <div className="flex items-start gap-2 text-[11px] m-muted">
                      <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-teal)' }} />
                      <span>
                        内置官方 <span className="font-mono font-semibold">sing-anytls</span> 引擎（与 Xray 同进程，单二进制部署）；遵循官方规范使用标准 TLS（不搭配 REALITY），原生支持 Mihomo、sing-box 1.12+、Shadowrocket 2.2.65+ 及 NekoBox。
                      </span>
                    </div>
                    <TlsCertConfigPanel
                      protoLabel="AnyTLS"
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
                    <div>
                      <div className="flex items-center justify-between mb-1">
                        <label className="m-muted">Padding Scheme（流量长度填充策略，抵御 TLS-in-TLS 长度特征）</label>
                        <button
                          type="button"
                          onClick={() => setAnytlsPadding(DEFAULT_ANYTLS_PADDING)}
                          className="text-[10px] underline m-muted hover:opacity-80"
                        >
                          恢复官方默认
                        </button>
                      </div>
                      <textarea
                        rows={4}
                        className="m-input w-full font-mono text-[11px]"
                        style={{ background: 'var(--m-card)' }}
                        value={anytlsPadding}
                        onChange={(e) => setAnytlsPadding(e.target.value)}
                      />
                    </div>
                  </div>
                )}

                {/* Hysteria2 Special Section: 3-mode Cert + Salamander Obfs + Brutal Bandwidth */}
                {proto === 'hysteria2' && (
                  <div className="p-3.5 rounded-2xl m-subtle space-y-2.5">
                    <TlsCertConfigPanel
                      protoLabel="Hysteria2"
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
                    <div className="flex items-end gap-2">
                      <div className="flex-1">
                        <label className="block m-muted mb-1">Salamander UDP 混淆密码（可选，留空关闭；抵御 QUIC 特征封锁）</label>
                        <input
                          className="m-input w-full font-mono"
                          style={{ background: 'var(--m-card)' }}
                          value={hy2ObfsPwd}
                          onChange={(e) => setHy2ObfsPwd(e.target.value)}
                          placeholder="留空不启用混淆"
                        />
                      </div>
                      <button
                        type="button"
                        onClick={genSalamander}
                        className="px-3 py-2 rounded-xl m-card border m-border font-medium whitespace-nowrap"
                      >
                        随机生成
                      </button>
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <label className="block m-muted mb-1">服务端上行上限 / 客户端下载 (Mbps，0=自适应)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          style={{ background: 'var(--m-card)' }}
                          value={hy2UpMbps}
                          onChange={(e) => setHy2UpMbps(Number(e.target.value))}
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">服务端下行上限 / 客户端上传 (Mbps，0=自适应)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          style={{ background: 'var(--m-card)' }}
                          value={hy2DownMbps}
                          onChange={(e) => setHy2DownMbps(Number(e.target.value))}
                        />
                      </div>
                    </div>
                  </div>
                )}

                {/* VLESS / Trojan / VMess Transport & TLS/REALITY Section */}
                {supportsTransport && (
                  <div className="p-3.5 rounded-2xl m-subtle space-y-2.5">
                    {usesStandardTls && (
                      <TlsCertConfigPanel
                        protoLabel={protoDisplaySuffix(proto)}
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
                    )}

                    {supportsReality && (
                      <div className="flex items-end gap-2">
                        <div className="flex-1">
                          <label className="block m-muted mb-1">REALITY 偷取目标域名 (SNI)</label>
                          <input
                            className="m-input w-full font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={sni}
                            onChange={(e) => {
                              setSni(e.target.value)
                              setAllowCdnSni(false)
                            }}
                          />
                        </div>
                        <button
                          type="button"
                          onClick={checkRemoteSNI}
                          disabled={checkingSni}
                          className="px-3 py-2 rounded-xl m-card border m-border font-medium inline-flex items-center gap-1 whitespace-nowrap"
                        >
                          <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                          {checkingSni ? '测速中...' : '一键测 SNI 延迟'}
                        </button>
                        <button
                          type="button"
                          onClick={genReality}
                          className="px-3 py-2 rounded-xl m-rose-pill font-medium inline-flex items-center gap-1 whitespace-nowrap"
                        >
                          <KeyRound className="w-3.5 h-3.5" />
                          生成密钥
                        </button>
                      </div>
                    )}

                    {supportsReality && (
                      <div className="flex items-center gap-1.5 text-[11px] m-muted">
                        <ShieldCheck className="w-3.5 h-3.5 shrink-0" style={{ color: 'var(--m-teal)' }} />
                        <span>已启用双层防偷流量保护：自动拦截 Cloudflare 域名 + 内置 Xray 回落限速（超 1MB 限 16KB/s）</span>
                      </div>
                    )}

                    {supportsReality && typedSniRes?.is_cloudflare && (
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
                              一键换为安全域名 {fastestSafeSni.domain} ({fastestSafeSni.rtt_ms}ms)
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

                    {supportsReality && (
                      <div className="grid grid-cols-3 gap-2">
                        <input
                          className="m-input font-mono text-[11px]"
                          style={{ background: 'var(--m-card)' }}
                          placeholder="PrivateKey"
                          value={privateKey}
                          onChange={(e) => setPrivateKey(e.target.value)}
                        />
                        <input
                          className="m-input font-mono text-[11px]"
                          style={{ background: 'var(--m-card)' }}
                          placeholder="PublicKey"
                          value={publicKey}
                          onChange={(e) => setPublicKey(e.target.value)}
                        />
                        <input
                          className="m-input font-mono text-[11px]"
                          style={{ background: 'var(--m-card)' }}
                          placeholder="ShortID"
                          value={shortId}
                          onChange={(e) => setShortId(e.target.value)}
                        />
                      </div>
                    )}

                    {supportsReality && sniCheckRes && (
                      <div className="flex flex-wrap gap-1.5 pt-1">
                        {sniCheckRes.map((r: any, i: number) => {
                          const protoTag = r.is_cloudflare
                            ? 'CF高危禁偷'
                            : !r.reachable
                              ? '不可达'
                              : `${r.tls13 ? 'TLS1.3' : 'TLS1.2'}${r.h2 ? '+H2' : ''}${r.cert_chain_bytes > 5200 ? '·证书过大' : ''}`
                          return (
                            <button
                              key={i}
                              type="button"
                              title={r.warning || r.error || `IP ${r.resolved_ip || '-'} · 证书链 ${r.cert_chain_bytes || 0}B`}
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
                              {r.domain} · {protoTag} · {r.rtt_ms}ms
                            </button>
                          )
                        })}
                      </div>
                    )}

                    {(transport === 'ws' || transport === 'httpupgrade' || transport === 'xhttp' || transport === 'grpc') && (
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <label className="block m-muted mb-1">
                            {transport === 'grpc' ? 'gRPC ServiceName' : '传输路径 (Path)'}
                          </label>
                          <input
                            className="m-input w-full font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={wsPath}
                            onChange={(e) => setWsPath(e.target.value)}
                          />
                        </div>
                        {transport !== 'grpc' && (
                          <div>
                            <label className="block m-muted mb-1">伪装 Host 域名（套 CF CDN 时填写，可留空）</label>
                            <input
                              className="m-input w-full font-mono"
                              style={{ background: 'var(--m-card)' }}
                              value={wsHost}
                              onChange={(e) => setWsHost(e.target.value)}
                              placeholder="例如 cdn.example.com"
                            />
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {/* Shadowsocks 2022 vs Classic AEAD */}
                {proto === 'ss2022' && (
                  isSS2022 ? (
                    <div className="flex items-end gap-2">
                      <div className="flex-1">
                        <label className="block m-muted mb-1">SS2022 Server Pre-Shared Key</label>
                        <input
                          className="m-input w-full font-mono"
                          value={ssServerKey}
                          onChange={(e) => setSsServerKey(e.target.value)}
                        />
                      </div>
                      <button
                        type="button"
                        onClick={genSS2022}
                        className="px-3.5 py-2 rounded-xl m-rose-pill font-medium inline-flex items-center gap-1 whitespace-nowrap"
                      >
                        <KeyRound className="w-3.5 h-3.5" />
                        生成密钥
                      </button>
                    </div>
                  ) : (
                    <div className="p-3 rounded-xl m-subtle text-[11px] m-muted">
                      经典 AEAD 模式（{ssMethod}）将自动为每位用户派生独立密码，无需服务端共享密钥，兼容老版 Shadowsocks 客户端。
                    </div>
                  )
                )}

                {/* SOCKS5 / HTTP Security Notice */}
                {(proto === 'socks5' || proto === 'http') && (
                  <div className="p-3.5 rounded-2xl m-subtle text-[11px] m-muted flex items-start gap-2">
                    <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-teal)' }} />
                    <span>
                      安全保障：自动为每位有效用户绑定独立账号（UUID）与高熵派生密码，若当前无启用用户则自动锁定拒绝匿名访问。可直接用于指纹浏览器、Telegram 代理、或作为链式代理的住宅 IP 落地节点。
                    </span>
                  </div>
                )}

                {/* Dual-Stack IPv4/IPv6 Entry & Exit Priority + Failover */}
                <div className="p-4 rounded-2xl border m-border space-y-3" style={{ background: 'var(--m-subtle)' }}>
                  <div>
                    <div className="font-semibold">双栈 IPv4 / IPv6 入口与出口策略（故障自动转移）</div>
                    <div className="text-[11px] m-muted mt-0.5">
                      独立控制客户端接入协议栈与 VPS 落地出站协议栈。例如：入口选「优先 V4」走优化线路、出口选「优先 V6」用干净 IPv6 落地并自动回退 V4。
                    </div>
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block font-medium mb-1">入口端策略 (客户端 → VPS)</label>
                      <SkinSelect
                        value={entryMode}
                        onChange={setEntryMode}
                        options={IP_MODE_OPTIONS}
                        className="w-full"
                        testId="wizard-entry-mode"
                      />
                    </div>
                    <div>
                      <label className="block font-medium mb-1">出口端策略 (VPS → 目标网站)</label>
                      <SkinSelect
                        value={exitMode}
                        onChange={setExitMode}
                        options={IP_MODE_OPTIONS}
                        className="w-full"
                        testId="wizard-exit-mode"
                      />
                    </div>
                  </div>
                </div>
              </div>

              {/* Right: Live Inbound Engine Config Preview */}
              <div className="lg:col-span-5 flex flex-col min-h-0">
                <div className="text-[13px] font-semibold mb-2 shrink-0">实时入站引擎配置预览</div>
                <pre className="flex-1 min-h-0 rounded-2xl p-4 text-xs font-mono overflow-auto skin-dark-scroll whitespace-pre-wrap break-words bg-[#1b1714] text-[#f3e9df] leading-relaxed">
                  {JSON.stringify(previewConfig, null, 2)}
                </pre>
              </div>
            </div>
          )}
        </div>

        <div className="px-6 py-4 border-t m-border flex items-center justify-between shrink-0">
          <div>
            {step === 2 && (
              <button
                type="button"
                onClick={() => setStep(1)}
                className="px-4 py-2 rounded-xl m-subtle text-[13px] font-medium cursor-pointer"
              >
                上一步：更换服务器
              </button>
            )}
          </div>
          <div className="flex items-center gap-2.5">
            <button onClick={onClose} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
              取消
            </button>
            {step === 1 ? (
              <button
                type="button"
                disabled={!nodeId}
                onClick={() => setStep(2)}
                className="px-5 py-2 rounded-xl m-cocoa text-[13px] font-medium disabled:opacity-40 cursor-pointer"
              >
                下一步：配置协议与双栈
              </button>
            ) : (
              <button
                type="button"
                disabled={saving}
                onClick={submit}
                className="px-5 py-2 rounded-xl m-cocoa text-[13px] font-medium disabled:opacity-40 cursor-pointer"
              >
                {saving ? '下发中...' : '创建并热同步'}
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}


