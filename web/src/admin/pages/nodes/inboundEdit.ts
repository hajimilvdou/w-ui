import { tr } from '../../../shared/language.ts'
import type { InboundBrutalSpec, InboundModel, NodeSummary } from '../../types'
import { DEFAULT_ANYTLS_PADDING, type TlsCertSource } from './nodeTypes.ts'

// --- 节点编辑、快捷开关与加速工作台共用同一速率范围 ---
export const MIN_BRUTAL_RATE_MBPS = 5
export const MAX_BRUTAL_RATE_MBPS = 20000
export const PORT_RATE_HINT = tr('端口限速请填 5–20000 的整数（Mbps），留空或 0 表示共用本机带宽', 'Enter a port limit of 5–20000 Mbps as a whole number. Leave blank or enter 0 to share server bandwidth.')

export function validPortRate(rate = 0): boolean {
  return rate === 0 || (Number.isInteger(rate) && rate >= MIN_BRUTAL_RATE_MBPS && rate <= MAX_BRUTAL_RATE_MBPS)
}

export interface ParsedInboundSettings {
  ok: boolean
  settings: Record<string, any>
}

export interface InboundEditDraft {
  name: string
  port: number
  portHop: string
  sni: string
  certSource: TlsCertSource
  tlsCertPem: string
  tlsKeyPem: string
  keyPemModified: boolean
  certSha256: string
  certFile: string
  keyFile: string
  customInputMode: 'path' | 'pem'
  anytlsPadding: string
  hy2ObfsPwd: string
  hy2UpMbps: number
  hy2DownMbps: number
  brutalEnabled: boolean
  brutalEngine: string
  brutalStrategy: string
  brutalRateMbps: number
  brutalCwndGain: number
  entryMode: string
  exitMode: string
  tagsStr: string
}

export interface InboundEditInitial {
  settingsValid: boolean
  isStandardTls: boolean
  supportsTcpBrutal: boolean
  protoLower: string
  draft: InboundEditDraft
}

export type InboundEditBuildResult =
  | { ok: false; error: string }
  | { ok: true; hasChanges: boolean; patch: Record<string, any>; headers?: Record<string, string> }

export interface NodeConfigSyncBadge {
  state: 'offline' | 'error' | 'applied' | 'pending'
  label: string
  detail?: string
}

export interface StandardTlsCertInput {
  certSource: TlsCertSource
  customInputMode: 'path' | 'pem'
  sni: string
  tlsCertPem: string
  tlsKeyPem: string
  certFile: string
  keyFile: string
}

/** 新增与编辑入站共用的标准 TLS 证书输入校验。 */
export function validateStandardTlsCertInput(input: StandardTlsCertInput): string | null {
  if (
    input.certSource === 'acme' &&
    (!input.sni.trim() || !input.tlsCertPem.trim() || !input.tlsKeyPem.trim())
  ) {
    return tr('请填写自有域名并先点击「一键申请正规证书」，或切换为「免域名自签兜底」', 'Enter your domain and select Request a trusted certificate, or switch to self-signed without a domain')
  }
  if (input.certSource === 'custom') {
    if (input.customInputMode === 'path' && (!input.certFile.trim() || !input.keyFile.trim())) {
      return tr('请填写完整的证书链路径 (certFile) 与私钥路径 (keyFile)', 'Enter full certificate chain (certFile) and private key (keyFile) paths')
    }
    if (input.customInputMode === 'pem' && (!input.tlsCertPem.trim() || !input.tlsKeyPem.trim())) {
      return tr('请粘贴完整的证书链 PEM 与私钥 PEM', 'Paste both the full certificate chain and private key in PEM format')
    }
  }
  return null
}

/** 构造 REALITY SNI 检测域名列表（新增与编辑共用）。 */
export function buildSniCheckDomains(sni: string): string[] {
  return [
    sni.trim() || 'aws.amazon.com',
    'aws.amazon.com',
    'learn.microsoft.com',
    'addons.mozilla.org',
    'www.yahoo.com',
  ]
}

export function parseSniCheckOutput(output: unknown): any[] {
  const parsed = typeof output === 'string' ? JSON.parse(output) : output
  return Array.isArray(parsed) ? parsed : []
}

export function findTypedSniResult(results: any[] | null, sni: string): any | null {
  if (!results) return null
  const clean = sni.trim().toLowerCase().split(':')[0]
  return results.find((r: any) => r?.domain === clean) || null
}

export function findFastestSafeSni(results: any[] | null): any | null {
  if (!results) return null
  return results.find((r: any) => r?.recommended && !r?.is_cloudflare) || null
}

/** 严格解析入站 SettingsJSON，损坏或非对象值不静默退回空对象。 */
export function parseInboundSettings(raw?: string): ParsedInboundSettings {
  const text = String(raw ?? '').trim()
  if (!text) return { ok: true, settings: {} }
  try {
    const parsed = JSON.parse(text)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return { ok: true, settings: parsed as Record<string, any> }
    }
    return { ok: false, settings: {} }
  } catch {
    return { ok: false, settings: {} }
  }
}

export function normalizeBrutalStrategy(raw?: string): '' | 'smart_auto' | 'global_pool' {
  const s = String(raw || '').toLowerCase().trim()
  if (!s || s === 'inherit') return ''
  return s === 'global_pool' ? 'global_pool' : 'smart_auto'
}

// --- 服务器和单个节点共用选项，空值始终表示跟随，不能写成当前的默认值 ---
export const bandwidthModes = [
  { value: 'smart_auto', label: tr('多人公平分配', 'Fair sharing'), description: tr('适合多人使用。按来源 IP 分带宽，同一网络下的设备可能算作一组。空闲带宽可以让其他人用。', 'For multiple users. Shares bandwidth by source IP, so devices on one network may count as one group. Others can use spare bandwidth.') },
  { value: 'global_pool', label: tr('自由共用', 'Shared pool'), description: tr('适合自己使用。所有连接一起用，不按人分配。大文件下载可能影响其他设备。', 'For personal use. Connections share bandwidth without per-user allocation. Large downloads may slow other devices.') },
] as const

export function serverBandwidthMode(strategy?: string) {
  return normalizeBrutalStrategy(strategy) || 'smart_auto'
}

export const accelerationLevels = [
  { value: '15', label: tr('1.5× 温和', '1.5× Mild') },
  { value: '20', label: tr('2.0× 推荐', '2.0× Recommended') },
  { value: '25', label: tr('2.5× 较强', '2.5× Stronger') },
  { value: '30', label: tr('3.0× 强', '3.0× Strong') },
  { value: '40', label: tr('4.0× 最强', '4.0× Maximum') },
]

export function normalizeInboundTags(raw: string): string[] {
  return raw
    .split(/[,，]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function createInboundEditInitial(inb: InboundModel): InboundEditInitial {
  const parsed = parseInboundSettings(inb.SettingsJSON)
  const s = parsed.settings
  const protoLower = String(inb.Protocol || '').toLowerCase()
  const isStandardTls =
    protoLower === 'anytls' || protoLower === 'hysteria2' || String(inb.TLSMode || '').toLowerCase() === 'tls'
  const supportsTcpBrutal = protoLower !== 'hysteria2' && protoLower !== 'hysteria'

  const certSource: TlsCertSource = (() => {
    const raw = String(s.tlsCertSource || '').toLowerCase()
    if (raw === 'acme' || raw === 'custom' || raw === 'self_signed') return raw
    if (s.certFile && s.keyFile) return 'custom'
    if (s.autoTlsCert === false && s.tlsCertPem) return 'acme'
    return 'self_signed'
  })()

  let tagsStr = ''
  try {
    const arr = JSON.parse(inb.TagsJSON || '[]')
    if (Array.isArray(arr)) tagsStr = arr.join(', ')
  } catch {
    tagsStr = ''
  }

  return {
    settingsValid: parsed.ok,
    isStandardTls,
    supportsTcpBrutal,
    protoLower,
    draft: {
      name: inb.Name,
      port: inb.ListenPort,
      portHop: inb.PortHopRange || '',
      sni: inb.SNIOrDomain || '',
      certSource,
      tlsCertPem: s.tlsCertPem || '',
      tlsKeyPem: s.tlsKeyPem || '',
      keyPemModified: false,
      certSha256: s.certSha256 || '',
      certFile: s.certFile || '',
      keyFile: s.keyFile || '',
      customInputMode: s.certFile || s.keyFile ? 'path' : 'pem',
      anytlsPadding: s.paddingScheme || DEFAULT_ANYTLS_PADDING,
      hy2ObfsPwd: s.obfsPassword || '',
      hy2UpMbps: Number(s.upMbps || 0),
      hy2DownMbps: Number(s.downMbps || 0),
      brutalEnabled: !!s?.tcpBrutal?.enabled,
      brutalEngine: s?.tcpBrutal?.engine ? 'brutal' : '',
      brutalStrategy: normalizeBrutalStrategy(s?.tcpBrutal?.strategy),
      brutalRateMbps: Number(s?.tcpBrutal?.rate_mbps || 0),
      brutalCwndGain: Number(s?.tcpBrutal?.cwnd_gain || 0),
      entryMode: inb.EntryIPMode || 'dual_prefer_v4',
      exitMode: inb.ExitIPMode || 'dual_prefer_v4',
      tagsStr,
    },
  }
}

function sameBrutal(a: InboundEditDraft, b: InboundEditDraft): boolean {
  return (
    a.brutalEnabled === b.brutalEnabled &&
    a.brutalEngine === b.brutalEngine &&
    a.brutalStrategy === b.brutalStrategy &&
    Number(a.brutalRateMbps || 0) === Number(b.brutalRateMbps || 0) &&
    Number(a.brutalCwndGain || 0) === Number(b.brutalCwndGain || 0)
  )
}

function certSectionChanged(initial: InboundEditDraft, next: InboundEditDraft): boolean {
  // 私钥内容不参与比较，只依据界面修改标记判断是否变更。
  return (
    initial.certSource !== next.certSource ||
    initial.customInputMode !== next.customInputMode ||
    initial.tlsCertPem.trim() !== next.tlsCertPem.trim() ||
    next.keyPemModified ||
    initial.certSha256 !== next.certSha256 ||
    initial.certFile.trim() !== next.certFile.trim() ||
    initial.keyFile.trim() !== next.keyFile.trim()
  )
}

/** 仅提交实际改动的顶层字段和受控 settings_patch，未改设置时不发送整段 settings_json。 */
export function buildInboundEditRequest(
  inb: InboundModel,
  init: InboundEditInitial,
  next: InboundEditDraft,
  opts?: { allowCdnSni?: boolean },
): InboundEditBuildResult {
  const numPort = Number(next.port)
  if (!Number.isInteger(numPort) || numPort < 1 || numPort > 65535) {
    return { ok: false, error: tr('监听端口必须是 1 ~ 65535 之间的整数', 'Listening port must be an integer from 1 to 65535') }
  }
  const nextSniTrim = next.sni.trim()
  if (nextSniTrim.includes('*')) {
    return { ok: false, error: tr('TLS SNI / 域名不能包含通配符 *，请填写具体子域名（如 node.example.com）', 'TLS SNI / domain cannot contain *. Enter a specific subdomain such as node.example.com.') }
  }

  const base = init.draft
  const tlsChanged = init.isStandardTls && certSectionChanged(base, next)
  const anytlsChanged = init.protoLower === 'anytls' && next.anytlsPadding.trim() !== base.anytlsPadding.trim()
  const hy2ObfsChanged = init.protoLower === 'hysteria2' && next.hy2ObfsPwd.trim() !== base.hy2ObfsPwd.trim()
  const hy2UpChanged = init.protoLower === 'hysteria2' && Number(next.hy2UpMbps || 0) !== Number(base.hy2UpMbps || 0)
  const hy2DownChanged = init.protoLower === 'hysteria2' && Number(next.hy2DownMbps || 0) !== Number(base.hy2DownMbps || 0)
  const brutalChanged = init.supportsTcpBrutal && !sameBrutal(base, next)
  if (brutalChanged && !validPortRate(next.brutalRateMbps)) return { ok: false, error: PORT_RATE_HINT }
  const anySettingsEdited = tlsChanged || anytlsChanged || hy2ObfsChanged || hy2UpChanged || hy2DownChanged || brutalChanged

  if (!init.settingsValid && anySettingsEdited) {
    return { ok: false, error: tr('当前入站设置 JSON 已损坏，禁止隐式重建高级配置，请先修复原配置', 'Invalid inbound JSON. Repair the original settings before rebuilding advanced options.') }
  }

  if (init.isStandardTls && init.settingsValid && tlsChanged) {
    const certErr = validateStandardTlsCertInput({
      certSource: next.certSource,
      customInputMode: next.customInputMode,
      sni: nextSniTrim,
      tlsCertPem: next.tlsCertPem,
      tlsKeyPem: next.tlsKeyPem,
      certFile: next.certFile,
      keyFile: next.keyFile,
    })
    if (certErr) return { ok: false, error: certErr }
  }

  const patch: Record<string, any> = {}
  const nextName = next.name.trim() || inb.Name
  if (nextName !== inb.Name) patch.name = nextName
  if (numPort !== inb.ListenPort) patch.listen_port = numPort
  if (next.portHop.trim() !== (inb.PortHopRange || '').trim()) patch.port_hop_range = next.portHop.trim()

  const sniEdited = nextSniTrim !== (inb.SNIOrDomain || '').trim()
  const effectiveSni = nextSniTrim || (init.isStandardTls && next.certSource === 'self_signed' ? 'www.bing.com' : '')
  if (sniEdited || (tlsChanged && next.certSource === 'self_signed' && !inb.SNIOrDomain)) {
    if (effectiveSni !== (inb.SNIOrDomain || '')) patch.sni_or_domain = effectiveSni
  }
  if (next.entryMode !== (inb.EntryIPMode || 'dual_prefer_v4')) patch.entry_ip_mode = next.entryMode
  if (next.exitMode !== (inb.ExitIPMode || 'dual_prefer_v4')) patch.exit_ip_mode = next.exitMode

  const nextTagsJSON = JSON.stringify(normalizeInboundTags(next.tagsStr))
  const baseTagsJSON = JSON.stringify(normalizeInboundTags(base.tagsStr))
  if (nextTagsJSON !== baseTagsJSON) patch.tags_json = nextTagsJSON

  if (opts?.allowCdnSni && 'sni_or_domain' in patch) patch.allow_cdn_sni = true

  if (init.settingsValid && anySettingsEdited) {
    const settingsPatch: Record<string, any> = {}
    if (tlsChanged) {
      settingsPatch.tlsCertSource = next.certSource
      if (next.certSource === 'acme') {
        settingsPatch.autoTlsCert = false
        settingsPatch.tlsCertPem = next.tlsCertPem.trim()
        settingsPatch.tlsKeyPem = next.tlsKeyPem.trim()
        settingsPatch.certSha256 = next.certSha256 || null
        settingsPatch.certFile = null
        settingsPatch.keyFile = null
      } else if (next.certSource === 'custom') {
        settingsPatch.autoTlsCert = false
        if (next.customInputMode === 'path') {
          settingsPatch.certFile = next.certFile.trim()
          settingsPatch.keyFile = next.keyFile.trim()
          settingsPatch.tlsCertPem = null
          settingsPatch.tlsKeyPem = null
          settingsPatch.certSha256 = null
        } else {
          settingsPatch.tlsCertPem = next.tlsCertPem.trim()
          settingsPatch.tlsKeyPem = next.tlsKeyPem.trim()
          settingsPatch.certSha256 = next.certSha256 || null
          settingsPatch.certFile = null
          settingsPatch.keyFile = null
        }
      } else {
        settingsPatch.autoTlsCert = true
        settingsPatch.certFile = null
        settingsPatch.keyFile = null
        if (base.certSource !== 'self_signed') {
          settingsPatch.tlsCertPem = null
          settingsPatch.tlsKeyPem = null
          settingsPatch.certSha256 = null
        }
      }
    }
    if (anytlsChanged) {
      settingsPatch.paddingScheme = next.anytlsPadding.trim() || DEFAULT_ANYTLS_PADDING
    }
    if (hy2ObfsChanged) {
      settingsPatch.obfsPassword = next.hy2ObfsPwd.trim() || null
    }
    if (hy2UpChanged) {
      settingsPatch.upMbps = Number(next.hy2UpMbps) > 0 ? Number(next.hy2UpMbps) : null
    }
    if (hy2DownChanged) {
      settingsPatch.downMbps = Number(next.hy2DownMbps) > 0 ? Number(next.hy2DownMbps) : null
    }
    if (brutalChanged) {
      if (
        next.brutalEnabled ||
        next.brutalEngine ||
        next.brutalStrategy ||
        Number(next.brutalRateMbps) > 0 ||
        Number(next.brutalCwndGain) > 0
      ) {
        const spec: InboundBrutalSpec = {
          enabled: next.brutalEnabled,
          ...(next.brutalEngine ? { engine: next.brutalEngine as InboundBrutalSpec['engine'] } : {}),
          ...(next.brutalStrategy ? { strategy: next.brutalStrategy as InboundBrutalSpec['strategy'] } : {}),
          ...(Number(next.brutalRateMbps) > 0 ? { rate_mbps: Number(next.brutalRateMbps) } : {}),
          ...(Number(next.brutalCwndGain) > 0 ? { cwnd_gain: Number(next.brutalCwndGain) } : {}),
        }
        settingsPatch.tcpBrutal = spec
      } else {
        settingsPatch.tcpBrutal = null
      }
    }
    if (Object.keys(settingsPatch).length > 0) {
      patch.settings_patch = settingsPatch
    }
  }

  const headers = inb.EditVersion ? { 'If-Match': JSON.stringify(inb.EditVersion) } : undefined
  return { ok: true, hasChanges: Object.keys(patch).length > 0, patch, headers }
}

/** 构造列表快捷切换 TCP Brutal 的局部补丁，损坏配置时拒绝覆盖。 */
export function buildInboundBrutalTogglePatch(
  inb: InboundModel,
  nextEnabled: boolean,
): InboundEditBuildResult {
  const parsed = parseInboundSettings(inb.SettingsJSON)
  if (!parsed.ok) {
    return { ok: false, error: tr('当前入站设置 JSON 已损坏，无法切换狂暴加速，请先修复原配置', 'Fix the invalid inbound JSON before changing node acceleration.') }
  }
  const cur =
    parsed.settings.tcpBrutal && typeof parsed.settings.tcpBrutal === 'object'
      ? parsed.settings.tcpBrutal
      : {}
  if (nextEnabled && !validPortRate(cur.rate_mbps)) return { ok: false, error: PORT_RATE_HINT }
  const headers = inb.EditVersion ? { 'If-Match': JSON.stringify(inb.EditVersion) } : undefined
  return {
    ok: true,
    hasChanges: true,
    patch: {
      settings_patch: {
        tcpBrutal: { ...cur, enabled: nextEnabled },
      },
    },
    headers,
  }
}

/** 按节点在线状态、错误与已确认版本号区分“已保存”和“节点已应用”。 */
export function describeNodeConfigSync(
  node?: Pick<NodeSummary, 'online' | 'config_version' | 'applied_config_version' | 'last_config_error'> | null,
): NodeConfigSyncBadge {
  if (!node || !node.online) {
    return { state: 'offline', label: tr('节点离线，待上线同步', 'Node offline. Will sync when online.') }
  }
  const err = String(node.last_config_error || '').trim()
  if (err) {
    return { state: 'error', label: tr('同步失败', 'Sync failed'), detail: err }
  }
  const target = Number(node.config_version || 0)
  const applied = Number(node.applied_config_version || 0)
  if (target > 0 && applied >= target) {
    return { state: 'applied', label: tr('已应用 v{0}', 'Applied v{0}', applied) }
  }
  return { state: 'pending', label: tr('等待节点同步', 'Waiting for node sync') }
}
