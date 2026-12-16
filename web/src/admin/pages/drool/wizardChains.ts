import { tr } from '../../../shared/language.ts'
import { apiFetch } from '../../../shared/format.ts'
import type { NodeSummary } from '../../types'
import type { PreflightResp } from './droolPresets'
import { createdID, makeUniqueName } from './wizardRun.ts'
import { createWizardInbound, loadWizardInbounds, type WizardInbound } from './wizardInbounds.ts'

/** 单入口保留原名，多协议用协议名区分同一出口的不同入口。 */
export function wizardChainEntries(inbounds: WizardInbound[], name: string, existing: string[]) {
  if (!inbounds.length) throw new Error(tr('缺少已确认的入口节点', 'No confirmed entry node'))
  const names = [...existing]
  return inbounds.map(inb => {
    const base = inbounds.length === 1 ? name : `${name} · ${inb.Protocol.toUpperCase()}`
    const Name = makeUniqueName(base, names)
    names.push(Name)
    return { Name, TransitInboundID: createdID(inb, tr('入口', 'Entry')) }
  })
}

/** 仅在需要两机链路时读取最新入站。复用已有入站时，不改变其他套餐的落地可见性。 */
export async function wizardLanding(node: NodeSummary, planTag: string, active: () => boolean) {
  const inbounds = await loadWizardInbounds(node.id)
  if (!active()) throw new Error(tr('已离开向导，停止选择落地节点', 'Wizard closed. Exit node selection stopped.'))
  // --- 新建回执丢失后，优先找回本次落地。独立标签避免被入口套餐直接选中 ---
  const tag = 'landing-' + planTag
  const tags = JSON.stringify([tr('链式落地', 'Chain exit'), tag])
  const own = inbounds.find(x => x.Tag === tag)
  if (own && (!own.Enabled || own.Protocol !== 'trojan' || own.TagsJSON !== tags)) {
    throw new Error(tr('本次落地入站已变更，请先核对节点', 'The exit inbound changed. Check the node first.'))
  }
  const existing = own ?? inbounds.find(x => x.Enabled && ['vless', 'trojan', 'anytls'].includes(x.Protocol))
  if (existing) return { LandingInboundID: createdID(existing, tr('落地节点', 'Exit node')), HideLandingNode: !!own }

  const landPre = await apiFetch<PreflightResp>('./api/wizard/preflight', {
    method: 'POST',
    body: JSON.stringify({ node_id: node.id, check_sni: false, port_count: 4 }),
  })
  if (landPre?.node?.id !== node.id) throw new Error(tr('落地服务器体检结果不匹配', 'Exit server check results do not match'))
  const landPort = landPre.suggested_port_map?.trojan
  if (!Number.isInteger(landPort) || landPort < 1 || landPort > 65535) throw new Error(tr('落地服务器没有可用的端口建议', 'No suggested ports available on the exit server'))
  if (!active()) throw new Error(tr('已离开向导，停止创建落地节点', 'Wizard closed. Exit node creation stopped.'))
  const createdLand = await createWizardInbound({
    NodeID: node.id, Protocol: 'trojan', ListenPort: landPort, Tag: tag, TagsJSON: tags,
  }, {
    Name: tr('{0}-落地', '{0}-Exit', node.name || tr('落地机', 'Exit server')),
    TLSMode: 'tls',
    SNIOrDomain: 'www.bing.com',
    EntryIPMode: 'dual_prefer_v4',
    ExitIPMode: 'dual_prefer_v4',
    SettingsJSON: JSON.stringify({ fingerprint: 'chrome', streamSettings: { network: 'tcp', security: 'tls' } }),
  })
  return { LandingInboundID: createdLand.ID, HideLandingNode: true }
}
