import { tr } from '../../../shared/language.ts'
import { useOwner } from '@admin/adminRole'
import { PortManagement } from './NetworkPanel'
import { useSniCheck } from './useSniCheck'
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
  validateStandardTlsCertInput,
} from './inboundEdit'

type WizardProto = 'vless' | 'anytls' | 'hysteria2' | 'trojan' | 'vmess' | 'ss2022' | 'socks5' | 'http'

const PROTOCOL_CARDS: { id: WizardProto; title: string; sub: string; badge?: string }[] = [
  { id: 'vless', title: 'VLESS', sub: 'Vision/XHTTP/REALITY', badge: tr('推荐', 'Recommended') },
  { id: 'anytls', title: 'AnyTLS', sub: tr('抗 TLS-in-TLS 指纹', 'TLS-in-TLS fingerprint protection'), badge: tr('新', 'New') },
  { id: 'hysteria2', title: 'Hysteria2', sub: tr('抗丢包 QUIC / UDP', 'Loss-tolerant QUIC / UDP') },
  { id: 'trojan', title: 'Trojan', sub: tr('全客户端通用 TLS', 'TLS for all clients') },
  { id: 'vmess', title: 'VMess (AEAD)', sub: tr('套 CF CDN 救活 IP', 'Recover IP via Cloudflare CDN') },
  { id: 'ss2022', title: 'Shadowsocks', sub: tr('2022 · 经典 AEAD', '2022 · Classic AEAD') },
  { id: 'socks5', title: tr('SOCKS5 入站', 'SOCKS5 inbound'), sub: tr('指纹浏览器 / TG 直连', 'Browser profiles / direct Telegram') },
  { id: 'http', title: tr('HTTP 代理', 'HTTP proxy'), sub: tr('独立账号密码直连', 'Direct access with individual credentials') },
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
  onCreated: (nodeID: number, entry: number) => void
  onNodesChanged: (forceBrutalRefresh?: boolean) => Promise<void>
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
  const defaultCertSource = useOwner() ? 'acme' : 'self_signed'
  const [certSource, setCertSource] = useState<TlsCertSource>(defaultCertSource)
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
  const [tagsStr, setTagsStr] = useState(tr('自建', 'Self-hosted'))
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
      notify(tr('已一键启用本机节点「{0}」{1}', 'Enabled local node “{0}”{1}', res.node.name, res.online ? tr('并上线就绪！', 'and ready!') : tr('，正在连接中...', ', connecting…')))
      await onNodesChanged(true)
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || tr('启用本机节点失败', 'Could not enable local node'), 'err')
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
    setCertSource(defaultCertSource)
    switch (p) {
      case 'vless':
        setTransport('tcp')
        setTlsMode('reality')
        setPort(443)
        setSni('aws.amazon.com')
        break
      case 'anytls':
        setTlsMode('tls')
        setPort(8443)
        setSni('')
        break
      case 'hysteria2':
        setTlsMode('tls')
        setPort(8443)
        setSni('')
        break
      case 'trojan':
        setTransport('tcp')
        setTlsMode('tls')
        setPort(443)
        setSni('')
        break
      case 'vmess':
        setTransport('ws')
        setTlsMode('tls')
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
      notify(tr('已生成 X25519 REALITY 密钥对与 ShortID', 'Generated X25519 REALITY key pair and ShortID'))
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const genSS2022 = async () => {
    try {
      const bits = ssMethod.includes('256') ? 256 : 128
      const res = await apiFetch(`./api/tools/gen-ss2022-key?bits=${bits}`)
      setSsServerKey(res.key)
      notify(tr('已生成 SS2022 服务端密钥', 'Generated SS2022 server key'))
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

  const { typedSniRes, sniCheckRes, fastestSafeSni, checkingSni, sniStatus, checkSni } = useSniCheck(
    nodeId, sni, supportsReality && step === 2,
  )
  useEffect(() => setAllowCdnSni(false), [nodeId, supportsReality, sni])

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
      redactedSettings.tlsCertPem = tr('[PEM 已载入 · {0} bytes]', '[PEM loaded · {0} bytes]', redactedSettings.tlsCertPem.length)
    }
    if (typeof redactedSettings.tlsKeyPem === 'string' && redactedSettings.tlsKeyPem.length > 60) {
      redactedSettings.tlsKeyPem = tr('[PRIVATE KEY 已载入 · {0} bytes]', '[PRIVATE KEY loaded · {0} bytes]', redactedSettings.tlsKeyPem.length)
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
              sni.trim() || (usesStandardTls && certSource === 'self_signed' ? 'www.bing.com' : tr('<待填自有域名>', '<your domain>')),
          }
        : {}),
      ...(proto === 'hysteria2' && portHop ? { portHopRange: portHop } : {}),
      settings: redactedSettings,
    }
  }, [proto, port, entryMode, exitMode, sni, needsSNI, usesStandardTls, certSource, portHop, settingsObj])

  const submit = async () => {
    if (!nodeId) {
      notify(tr('请先选择一台服务器', 'Select a server first'), 'err')
      return
    }
    if (selectedServer?.monitor_only) {
      notify(tr('所选服务器为「纯监控探针」模式，未启用代理核心，请更换完整纳管服务器', 'This server is for monitoring only and has no proxy core. Choose a fully managed server.'), 'err')
      return
    }
    const numPort = Number(port)
    if (!Number.isInteger(numPort) || numPort < 1 || numPort > 65535) {
      notify(tr('监听端口必须是 1 ~ 65535 之间的整数', 'Listening port must be an integer from 1 to 65535'), 'err')
      return
    }
    if (needsSNI && sni.trim().includes('*')) {
      notify(tr('TLS SNI / 域名不能包含通配符 *，请填写具体子域名（如 node.example.com）', 'TLS SNI / domain cannot contain *. Enter a specific subdomain such as node.example.com.'), 'err')
      return
    }
    if (supportsReality && !privateKey) {
      notify(tr('请点击「生成密钥」以填充 X25519 私钥', 'Select Generate keys to fill the X25519 private key'), 'err')
      return
    }
    if (proto === 'ss2022' && isSS2022 && !ssServerKey) {
      notify(tr('请点击「生成密钥」生成 SS2022 服务端密钥', 'Select Generate keys to create the SS2022 server key'), 'err')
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
      const created = await apiFetch<{ ID: number }>('./api/inbounds?summary=1', {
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
      notify(tr('代理节点已创建，等待节点同步', 'Proxy node created. Waiting for sync.'))
      onCreated(nodeId, created.ID)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  const transportOptions = useMemo(() => {
    const opts = [{ value: 'tcp', label: proto === 'vless' ? 'TCP (Vision)' : 'TCP' }]
    if (proto === 'vless') opts.push({ value: 'xhttp', label: tr('XHTTP (抗干扰)', 'XHTTP (interference resistant)') })
    opts.push(
      { value: 'ws', label: tr('WebSocket (套 CF)', 'WebSocket (Cloudflare)') },
      { value: 'httpupgrade', label: tr('HTTPUpgrade (轻量 CDN)', 'HTTPUpgrade (lightweight CDN)') },
      { value: 'grpc', label: 'gRPC' }
    )
    return opts
  }, [proto])

  const tlsModeOptions = useMemo(() => {
    const opts = []
    if (proto === 'vless' || proto === 'trojan') {
      opts.push({ value: 'reality', label: tr('REALITY (免证书)', 'REALITY (no certificate)') })
    }
    opts.push(
      { value: 'tls', label: tr('标准 TLS (自有证书 / 自签)', 'Standard TLS (own or self-signed certificate)') },
      { value: 'none', label: tr('无加密 (中转 / CF 回源)', 'No encryption (relay / Cloudflare origin)') }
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
            <div className="text-base font-bold">{tr('新增自建代理节点 · 步骤', 'Add self-hosted proxy node · Step')} {step} / 2</div>
          </div>
          <button onClick={onClose} className="p-1.5 rounded-lg m-muted hover:opacity-75 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="p-5 sm:p-6 flex-1 min-h-0 overflow-hidden flex flex-col">
          {step === 1 ? (
            <div className="space-y-4 overflow-y-auto no-scrollbar flex-1 text-[13px]">
              <div className="text-[13px] m-muted">{tr('第一步：选择要部署此入站节点的 VPS 服务器（支持双栈检测状态预览）', 'Step 1: Choose a VPS for this inbound node and review dual-stack status')}</div>
              {nodes.length === 0 ? (
                <div className="py-10 px-4 text-center space-y-3 rounded-xl m-subtle">
                  <div className="text-[13px] m-muted">
                    {tr('当前还没有可用服务器，可直接一键启用本机内置节点，或先在「服务管理」添加远程 VPS', 'No servers available. Enable the local node or add a remote VPS under Servers.')}
                  </div>
                  <button
                    type="button"
                    disabled={enablingLocal}
                    onClick={handleEnableLocal}
                    data-wizard-enable-local-btn="true"
                    className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa text-xs font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    <Sparkles className="w-3.5 h-3.5" />
                    {enablingLocal ? tr('正在启用本机节点...', 'Enabling local node…') : tr('一键启用本机节点（免命令直连）', 'Enable local node (no commands)')}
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
                              <span className="px-1.5 py-0.5 rounded text-[10px] m-teal-pill">{tr('纯监控', 'Monitor only')}</span>
                            )}
                          </div>
                          <span
                            className="w-2 h-2 rounded-full"
                            style={{ background: srv.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                          />
                        </div>
                        <div className="text-xs font-mono opacity-80 truncate">
                          {srv.monitor_only
                            ? tr('纯监控探针不支持代理入站', 'Monitoring-only servers do not support proxy inbounds')
                            : srv.public_host || srv.public_ipv4 || srv.public_ipv6 || tr('待上报 IP', 'Waiting for IP')}
                        </div>
                        <div className="flex items-center gap-1.5 mt-2">
                          {srv.has_ipv4 && (
                            <span className="px-1.5 py-0.5 rounded text-[11px] bg-black/10">IPv4</span>
                          )}
                          {srv.has_ipv6 && (
                            <span className="px-1.5 py-0.5 rounded text-[11px] bg-black/10">IPv6</span>
                          )}
                          <span className="text-[11px] opacity-75 ml-auto">{tr('倍率', 'Multiplier')} {srv.traffic_multiplier}x</span>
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
                    <label className="block m-muted mb-1">{tr('节点显示名称', 'Node display name')}</label>
                    <input
                      className="m-input w-full"
                      value={name}
                      onChange={(e) => {
                        setName(e.target.value)
                        setNameManuallyEdited(e.target.value.trim() !== '')
                      }}
                      placeholder={tr('例如: {0}-{1}', 'Example: {0}-{1}', selectedServer?.name || tr('日本大阪', 'Osaka, Japan'), protoDisplaySuffix(proto))}
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('节点标签 (套餐按标签过滤)', 'Node tags (for plan filters)')}</label>
                    <input
                      className="m-input w-full"
                      value={tagsStr}
                      onChange={(e) => setTagsStr(e.target.value)}
                      placeholder={tr('自建, 日本, 流媒体', 'Self-hosted, Japan, Streaming')}
                    />
                  </div>
                </div>

                {/* 8 Mainstream Protocol Cards (2 rows of 4) */}
                <div>
                  <label className="block m-muted mb-1.5">{tr('核心代理协议（支持全部主流入站类型）', 'Proxy protocol (all major inbound types)')}</label>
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
                    <label className="block m-muted mb-1">{tr('监听端口', 'Listening port')}</label>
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
                        <label className="block m-muted mb-1">{tr('传输方式', 'Transport')}</label>
                        <SkinSelect
                          value={transport}
                          onChange={(v) => setTransport(v as any)}
                          options={transportOptions}
                          className="w-full"
                          testId="wizard-transport"
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">{tr('安全加密', 'Encryption')}</label>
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
                      <label className="block m-muted mb-1">{tr('TLS ALPN 协议协商', 'TLS ALPN negotiation')}</label>
                      <SkinSelect
                        value={anytlsAlpn}
                        onChange={setAnytlsAlpn}
                        options={[
                          { value: 'h2,http/1.1', label: tr('h2, http/1.1 (官方推荐)', 'h2, http/1.1 (recommended)') },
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
                      <label className="block m-muted mb-1">{tr('UDP 端口跳跃范围 (自动写 nftables/iptables)', 'UDP port hopping range (updates nftables/iptables automatically)')}</label>
                      <input
                        className="m-input w-full font-mono"
                        value={portHop}
                        onChange={(e) => setPortHop(e.target.value)}
                        placeholder={tr('留空不开启，例如 20000-29999', 'Blank to disable, e.g. 20000-29999')}
                      />
                    </div>
                  )}

                  {proto === 'ss2022' && (
                    <div className="col-span-2">
                      <label className="block m-muted mb-1">{tr('加密套件 (支持 SS2022 及经典 AEAD 多用户)', 'Cipher (SS2022 and classic multi-user AEAD)')}</label>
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
                          { value: '2022-blake3-aes-128-gcm', label: tr('2022-blake3-aes-128-gcm (SS2022 推荐)', '2022-blake3-aes-128-gcm (recommended for SS2022)') },
                          { value: '2022-blake3-aes-256-gcm', label: '2022-blake3-aes-256-gcm (SS2022)' },
                          { value: 'aes-256-gcm', label: tr('aes-256-gcm (经典 AEAD 兼容旧客户端)', 'aes-256-gcm (classic AEAD for older clients)') },
                          { value: 'aes-128-gcm', label: tr('aes-128-gcm (经典 AEAD)', 'aes-128-gcm (classic AEAD)') },
                          { value: 'chacha20-ietf-poly1305', label: tr('chacha20-ietf-poly1305 (移动端无 AES-NI)', 'chacha20-ietf-poly1305 (mobile devices without AES-NI)') },
                        ]}
                        className="w-full font-mono"
                        testId="wizard-ss-method"
                      />
                    </div>
                  )}

                  {(proto === 'socks5' || proto === 'http') && (
                    <div className="col-span-2 flex items-end">
                      <div className="w-full px-3 py-2 rounded-xl m-teal-pill text-[11px]">
                        {tr('强制多用户账密认证 · 自动接入 W-UI 限速 / 30s 计费 / 链式出口', 'Multi-user password sign-in required · W-UI speed limits, 30s metering and chained exits')}
                      </div>
                    </div>
                  )}
                </div>

                {selectedServer && <PortManagement key={selectedServer.id} node={selectedServer} reload={onNodesChanged} />}

                {/* AnyTLS Special Section: Built-in sing-anytls + 3-mode Cert + Padding Scheme */}
                {proto === 'anytls' && (
                  <div className="p-3.5 rounded-2xl m-subtle space-y-2.5">
                    <div className="flex items-start gap-2 text-[11px] m-muted">
                      <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-teal)' }} />
                      <span>
                        {tr('内置官方', 'Built-in official')} <span className="font-mono font-semibold">sing-anytls</span> {tr('引擎（与 Xray 同进程，单二进制部署）；遵循官方规范使用标准 TLS（不搭配 REALITY），原生支持 Mihomo、sing-box 1.12+、Shadowrocket 2.2.65+ 及 NekoBox。', 'engine runs alongside Xray in one binary. Uses standard TLS without REALITY. Supports Mihomo, sing-box 1.12+, Shadowrocket 2.2.65+ and NekoBox.')}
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
                        <label className="m-muted">{tr('Padding Scheme（流量长度填充策略，抵御 TLS-in-TLS 长度特征）', 'Padding scheme (masks TLS-in-TLS packet length patterns)')}</label>
                        <button
                          type="button"
                          onClick={() => setAnytlsPadding(DEFAULT_ANYTLS_PADDING)}
                          className="text-[10px] underline m-muted hover:opacity-80"
                        >
                          {tr('恢复官方默认', 'Restore official defaults')}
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
                        <label className="block m-muted mb-1">{tr('Salamander UDP 混淆密码（可选，留空关闭；抵御 QUIC 特征封锁）', 'Salamander UDP obfuscation password (optional, blank to disable)')}</label>
                        <input
                          className="m-input w-full font-mono"
                          style={{ background: 'var(--m-card)' }}
                          value={hy2ObfsPwd}
                          onChange={(e) => setHy2ObfsPwd(e.target.value)}
                          placeholder={tr('留空不启用混淆', 'Leave blank to disable obfuscation')}
                        />
                      </div>
                      <button
                        type="button"
                        onClick={genSalamander}
                        className="px-3 py-2 rounded-xl m-card border m-border font-medium whitespace-nowrap"
                      >
                        {tr('随机生成', 'Generate randomly')}
                      </button>
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <label className="block m-muted mb-1">{tr('服务端上行上限 / 客户端下载 (Mbps，0=自适应)', 'Server upload / client download limit (Mbps, 0 = adaptive)')}</label>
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
                        <label className="block m-muted mb-1">{tr('服务端下行上限 / 客户端上传 (Mbps，0=自适应)', 'Server download / client upload limit (Mbps, 0 = adaptive)')}</label>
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
                          <label className="block m-muted mb-1">{tr('REALITY 偷取目标域名 (SNI)', 'REALITY target domain (SNI)')}</label>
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
                          onClick={checkSni}
                          disabled={checkingSni}
                          className="px-3 py-2 rounded-xl m-card border m-border font-medium inline-flex items-center gap-1 whitespace-nowrap"
                        >
                          <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                          {checkingSni ? tr('测速中...', 'Testing…') : tr('比较候选域名', 'Compare domains')}
                        </button>
                        <button
                          type="button"
                          onClick={genReality}
                          className="px-3 py-2 rounded-xl m-rose-pill font-medium inline-flex items-center gap-1 whitespace-nowrap"
                        >
                          <KeyRound className="w-3.5 h-3.5" />
                          {tr('生成密钥', 'Generate keys')}
                        </button>
                      </div>
                    )}

                    {supportsReality && (
                      <div className="flex items-center gap-1.5 text-[11px] m-muted">
                        <ShieldCheck className="w-3.5 h-3.5 shrink-0" style={{ color: 'var(--m-teal)' }} />
                        <span role="status">{sniStatus}</span>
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
                              {tr('一键换为安全域名', 'Switch to a safe domain')} {fastestSafeSni.domain} ({fastestSafeSni.rtt_ms}ms)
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
                            ? tr('CF高危禁偷', 'High-risk CF target')
                            : !r.reachable
                              ? tr('不可达', 'Unreachable')
                              : `${r.tls13 ? 'TLS1.3' : 'TLS1.2'}${r.h2 ? '+H2' : ''}${r.cert_chain_bytes > 5200 ? tr('·证书过大', '· Certificate too large') : ''}`
                          return (
                            <button
                              key={i}
                              type="button"
                              title={r.warning || r.error || tr('IP {0} · 证书链 {1}B', 'IP {0} · Certificate chain {1}B', r.resolved_ip || '-', r.cert_chain_bytes || 0)}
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
                            {transport === 'grpc' ? 'gRPC ServiceName' : tr('传输路径 (Path)', 'Transport path')}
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
                            <label className="block m-muted mb-1">{tr('伪装 Host 域名（套 CF CDN 时填写，可留空）', 'Host domain (optional, for Cloudflare CDN)')}</label>
                            <input
                              className="m-input w-full font-mono"
                              style={{ background: 'var(--m-card)' }}
                              value={wsHost}
                              onChange={(e) => setWsHost(e.target.value)}
                              placeholder={tr('例如 cdn.example.com', 'e.g. cdn.example.com')}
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
                        {tr('生成密钥', 'Generate keys')}
                      </button>
                    </div>
                  ) : (
                    <div className="p-3 rounded-xl m-subtle text-[11px] m-muted">
                      {tr('经典 AEAD 模式（', 'Classic AEAD (')}{ssMethod}{tr('）将自动为每位用户派生独立密码，无需服务端共享密钥，兼容老版 Shadowsocks 客户端。', ') derives a unique password per user without a shared server key. Works with older Shadowsocks clients.')}
                    </div>
                  )
                )}

                {/* SOCKS5 / HTTP Security Notice */}
                {(proto === 'socks5' || proto === 'http') && (
                  <div className="p-3.5 rounded-2xl m-subtle text-[11px] m-muted flex items-start gap-2">
                    <ShieldCheck className="w-4 h-4 shrink-0 mt-0.5" style={{ color: 'var(--m-teal)' }} />
                    <span>
                      {tr('安全保障：自动为每位有效用户绑定独立账号（UUID）与高熵派生密码，若当前无启用用户则自动锁定拒绝匿名访问。可直接用于指纹浏览器、Telegram 代理、或作为链式代理的住宅 IP 落地节点。', 'Each active user has a unique UUID and a strong derived password. With no active users, anonymous access is blocked. Supports browser profiles, Telegram and residential IP exits in proxy chains.')}
                    </span>
                  </div>
                )}

                {/* Dual-Stack IPv4/IPv6 Entry & Exit Priority + Failover */}
                <div className="p-4 rounded-2xl border m-border space-y-3" style={{ background: 'var(--m-subtle)' }}>
                  <div>
                    <div className="font-semibold">{tr('双栈 IPv4 / IPv6 入口与出口策略（故障自动转移）', 'Dual-stack IPv4 / IPv6 entry and exit policies (automatic failover)')}</div>
                    <div className="text-[11px] m-muted mt-0.5">
                      {tr('独立控制客户端接入协议栈与 VPS 落地出站协议栈。例如：入口选「优先 V4」走优化线路、出口选「优先 V6」用干净 IPv6 落地并自动回退 V4。', 'Set client entry and server exit IP versions separately. For example, prefer IPv4 on entry and IPv6 on exit, with automatic fallback to IPv4.')}
                    </div>
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block font-medium mb-1">{tr('入口端策略 (客户端 → VPS)', 'Entry (client → VPS)')}</label>
                      <SkinSelect
                        value={entryMode}
                        onChange={setEntryMode}
                        options={IP_MODE_OPTIONS}
                        className="w-full"
                        testId="wizard-entry-mode"
                      />
                    </div>
                    <div>
                      <label className="block font-medium mb-1">{tr('出口端策略 (VPS → 目标网站)', 'Exit (VPS → destination)')}</label>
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
                <div className="text-[13px] font-semibold mb-2 shrink-0">{tr('实时入站引擎配置预览', 'Live inbound configuration preview')}</div>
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
                {tr('上一步：更换服务器', 'Back: Change server')}
              </button>
            )}
          </div>
          <div className="flex items-center gap-2.5">
            <button onClick={onClose} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
              {tr('取消', 'Cancel')}
            </button>
            {step === 1 ? (
              <button
                type="button"
                disabled={!nodeId}
                onClick={() => setStep(2)}
                className="px-5 py-2 rounded-xl m-cocoa text-[13px] font-medium disabled:opacity-40 cursor-pointer"
              >
                {tr('下一步：配置协议与双栈', 'Next: Protocol and dual stack')}
              </button>
            ) : (
              <button
                type="button"
                disabled={saving}
                onClick={submit}
                className="px-5 py-2 rounded-xl m-cocoa text-[13px] font-medium disabled:opacity-40 cursor-pointer"
              >
                {saving ? tr('下发中...', 'Sending…') : tr('创建并热同步', 'Create and sync')}
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}


