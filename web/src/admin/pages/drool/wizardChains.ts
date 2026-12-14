import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache } from '../../../shared/swrCache.ts'
import type { InboundModel, NodeSummary } from '../../types'
import type { PreflightResp } from './droolPresets'
import { confirmedInbound, createdID, makeUniqueName } from './wizardRun.ts'

/** 单入口保留原名，多协议用协议名区分同一出口的不同入口。 */
export function wizardChainEntries(inbounds: InboundModel[], name: string, existing: string[]) {
  if (!inbounds.length) throw new Error('缺少已确认的入口节点')
  const names = [...existing]
  return inbounds.map(inb => {
    const base = inbounds.length === 1 ? name : `${name} · ${inb.Protocol.toUpperCase()}`
    const Name = makeUniqueName(base, names)
    names.push(Name)
    return { Name, TransitInboundID: createdID(inb, '入口') }
  })
}

/** 仅在需要两机链路时读取最新入站。复用已有入站时，不改变其他套餐的落地可见性。 */
export async function wizardLanding(node: NodeSummary, planTag: string, active: () => boolean) {
  const inbounds = await apiFetch<InboundModel[]>('./api/inbounds')
  if (!Array.isArray(inbounds)) throw new Error('落地入站列表无效，请重新加载')
  if (!active()) throw new Error('已离开向导，停止选择落地节点')
  const available = inbounds.filter(x => x?.NodeID === node.id && x.Enabled === true && ['vless', 'trojan', 'anytls'].includes(x.Protocol))
  // --- 新建回执丢失后，优先找回本次落地。独立标签避免被入口套餐直接选中 ---
  const tags = JSON.stringify(['链式落地', 'landing-' + planTag])
  const own = available.find(x => x.Protocol === 'trojan' && x.TagsJSON === tags)
  const existing = own ?? available[0]
  if (existing) return { LandingInboundID: createdID(existing, '落地节点'), HideLandingNode: !!own }

  const landPre = await apiFetch<PreflightResp>('./api/wizard/preflight', {
    method: 'POST',
    body: JSON.stringify({ node_id: node.id, check_sni: false, port_count: 4 }),
  })
  if (landPre?.node?.id !== node.id) throw new Error('落地服务器体检结果不匹配')
  const landPort = landPre.suggested_port_map?.trojan
  if (!Number.isInteger(landPort) || landPort < 1 || landPort > 65535) throw new Error('落地服务器没有可用的端口建议')
  if (!active()) throw new Error('已离开向导，停止创建落地节点')
  const createdLand = await apiFetch<InboundModel>('./api/inbounds', {
    method: 'POST',
    body: JSON.stringify({
      NodeID: node.id,
      Name: `${node.name || '落地机'}-落地`,
      Protocol: 'trojan',
      ListenPort: landPort,
      TLSMode: 'tls',
      SNIOrDomain: 'www.bing.com',
      EntryIPMode: 'dual_prefer_v4',
      ExitIPMode: 'dual_prefer_v4',
      TagsJSON: tags,
      SettingsJSON: JSON.stringify({ fingerprint: 'chrome', streamSettings: { network: 'tcp', security: 'tls' } }),
      Enabled: true,
    }),
  })
  clearSwrCache(['./api/inbounds'])
  return { LandingInboundID: confirmedInbound(createdLand, node.id, 'trojan', landPort), HideLandingNode: true }
}
