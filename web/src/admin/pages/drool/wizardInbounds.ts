import { tr } from '../../../shared/language.ts'
import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache } from '../../../shared/swrCache.ts'
import type { InboundModel } from '../../types'
import { confirmedInbound } from './wizardRun.ts'

export type WizardInbound = Pick<InboundModel, 'ID' | 'NodeID' | 'Tag' | 'Name' | 'Protocol' | 'ListenPort' | 'TagsJSON' | 'Enabled'>
type Identity = Pick<WizardInbound, 'NodeID' | 'Tag' | 'Protocol' | 'ListenPort' | 'TagsJSON'>
type Details = Pick<InboundModel, 'Name' | 'TLSMode' | 'SNIOrDomain' | 'EntryIPMode' | 'ExitIPMode' | 'SettingsJSON'> & { PortHopRange?: string }
type Entry = { protocol: string; port: number; build: () => Promise<Details> }

const summaryURL = './api/inbounds?summary=1'

/** 仅按所选服务器读取最新摘要，读取失败时禁止按空列表继续写入。 */
export async function loadWizardInbounds(nodeID: number) {
  const rows = await apiFetch<WizardInbound[]>(summaryURL + '&node_id=' + nodeID)
  if (!Array.isArray(rows) || rows.some(row => row?.NodeID !== nodeID || !Number.isSafeInteger(row.ID) || row.ID <= 0 ||
    typeof row.Tag !== 'string' || typeof row.TagsJSON !== 'string' || typeof row.Name !== 'string' ||
    typeof row.Protocol !== 'string' || typeof row.Enabled !== 'boolean' || !Number.isInteger(row.ListenPort)) ||
    new Set(rows.map(row => row.Tag)).size !== rows.length || new Set(rows.map(row => row.ID)).size !== rows.length) {
    throw new Error(tr('入站列表无效，请重新加载', 'Invalid inbound list. Reload it.'))
  }
  return rows
}

function confirmIdentity(row: WizardInbound, expected: Identity) {
  confirmedInbound(row, expected.NodeID, expected.Protocol, expected.ListenPort)
  if (row.Tag !== expected.Tag || row.TagsJSON !== expected.TagsJSON || typeof row.Name !== 'string') {
    throw new Error(tr('入站标识与本次任务不一致，请核对已创建的节点', 'Inbound ID does not match this task. Check the nodes already created.'))
  }
  return row
}

/** 入口和落地共用精简回执。响应中断时也要让旧列表失效。 */
export async function createWizardInbound(identity: Identity, details: Details) {
  try {
    const row = await apiFetch<WizardInbound>(summaryURL, {
      method: 'POST',
      body: JSON.stringify({ ...details, ...identity, Enabled: true }),
    })
    return confirmIdentity(row, identity)
  } finally {
    clearSwrCache(['./api/inbounds', './api/plans/catalog'])
  }
}

/** 重试先按本次任务的固定标识核对已保存入口，再按原顺序补建缺失项。 */
export function wizardInboundStep(nodeID: number, planTag: string, entries: Entry[], active: () => boolean) {
  // --- 标签参与任务身份核对，切换界面语言时保持原值。 ---
  const tags = JSON.stringify([planTag, '流口水模式'])
  const planned = entries.map(({ protocol, port, build }) => ({
    identity: { NodeID: nodeID, Protocol: protocol, ListenPort: port, Tag: planTag + '-' + protocol, TagsJSON: tags },
    build,
  }))
  const confirmed = new Map<string, number>()
  let submitted = false
  return async () => {
    const rows = submitted ? await loadWizardInbounds(nodeID) : []
    const saved = new Map(rows.map(row => [row.Tag, row]))
    // --- 已确认的记录被删除、替换或停用时，不自动重建或覆盖 ---
    for (const { identity } of planned) {
      const row = saved.get(identity.Tag)
      const id = confirmed.get(identity.Tag)
      if (id && row?.ID !== id) throw new Error(tr('已确认的入口发生变化，请先核对节点', 'The confirmed entry changed. Check the node first.'))
      if (row) confirmIdentity(row, identity)
    }
    const result: WizardInbound[] = []
    for (const { identity, build } of planned) {
      if (!active()) throw new Error(tr('已离开向导，停止创建入口', 'Wizard closed. Entry creation stopped.'))
      let row = saved.get(identity.Tag)
      if (!row) {
        const details = await build()
        if (!active()) throw new Error(tr('已离开向导，停止创建入口', 'Wizard closed. Entry creation stopped.'))
        submitted = true
        row = await createWizardInbound(identity, details)
      }
      confirmed.set(identity.Tag, row.ID)
      result.push(row)
    }
    return result
  }
}
