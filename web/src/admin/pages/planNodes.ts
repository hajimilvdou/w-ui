import type { ChainRouteModel } from '../types'

export interface CatalogNodeItem {
  key: string
  source: 'self' | 'ext'
  group: string
  name: string
  protocol: string
  server_name: string
  multiplier: number
  tags: string[] | null
}

export interface PlanCatalog {
  nodes: CatalogNodeItem[]
  chains: Pick<ChainRouteModel, 'ID' | 'Name' | 'ChainType' | 'DeliveryMode'>[]
}

export interface NodeOverrideItem {
  alias?: string
  multiplier?: number
  speed_mbps?: number
  max_conns?: number
  quota_gb?: number
}

export interface NodeOverridesDoc {
  explicit_selection?: boolean
  selected_keys?: string[]
  items?: Record<string, NodeOverrideItem>
}

/** 区分成功返回的空目录与缺失、损坏的响应。 */
export function validPlanCatalog(data: PlanCatalog | undefined): data is PlanCatalog {
  if (!Array.isArray(data?.nodes) || !Array.isArray(data?.chains)) return false
  const seen = new Set<string>()
  for (const node of data.nodes) {
    if (!node?.key || seen.has(node.key) || typeof node.name !== 'string' ||
        typeof node.server_name !== 'string' || typeof node.protocol !== 'string' ||
        (node.tags != null && (!Array.isArray(node.tags) || !node.tags.every((tag) => typeof tag === 'string')))) return false
    seen.add(node.key)
  }
  return data.chains.every((chain) => chain?.ID > 0 && typeof chain.Name === 'string')
}

function explicitSelection(doc: NodeOverridesDoc) {
  return doc.explicit_selection ?? Boolean(doc.selected_keys?.length)
}

function taggedNodes(tags: string[], catalog: CatalogNodeItem[]) {
  if (!tags.length) return catalog
  const allowed = new Set(tags.map((tag) => tag.trim().toLowerCase()))
  return catalog.filter((item) => allowed.has(item.server_name.toLowerCase()) ||
    item.tags?.some((tag) => allowed.has(tag.trim().toLowerCase())))
}

/** 卡片只统计当前可用节点，默认全选时直接取目录长度。 */
export function planNodeSummary(doc: NodeOverridesDoc, tags: string[], catalog: CatalogNodeItem[], keys: Set<string>) {
  const explicitNodes = explicitSelection(doc)
  const selectedCount = explicitNodes
    ? [...new Set(doc.selected_keys)].filter((key) => keys.has(key)).length
    : taggedNodes(tags, catalog).length
  return { explicitNodes, selectedCount }
}

/** 与订阅端一致，显式开关优先于旧版选择列表，自动模式按来源名或标签匹配。 */
export function planNodeDraft(doc: NodeOverridesDoc, tags: string[], catalog: CatalogNodeItem[]) {
  const explicitNodeSelection = explicitSelection(doc)
  const selectedKeys = explicitNodeSelection
    ? [...new Set(doc.selected_keys)]
    : taggedNodes(tags, catalog).map((item) => item.key)
  return { explicitNodeSelection, selectedKeys, nodeItems: { ...doc.items } }
}

/** 保存时不按目录裁剪。暂时停用的节点仍属于原套餐，只有管理员可移除。 */
export function planNodeFields(draft: ReturnType<typeof planNodeDraft>): NodeOverridesDoc {
  return {
    explicit_selection: draft.explicitNodeSelection,
    selected_keys: draft.explicitNodeSelection ? draft.selectedKeys : [],
    items: draft.nodeItems,
  }
}
