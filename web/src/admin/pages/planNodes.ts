import type { ChainRouteModel, PlanModel } from '../types'
import { billingNumber } from './nodeBilling.ts'
import { planCount, PlanInputError } from './planLimits.ts'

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

export interface NodeOverrideItem<T = number> {
  alias?: string
  multiplier?: T
  speed_mbps?: T
  max_conns?: T
  quota_gb?: T
}

export type NodeOverrideDraft = NodeOverrideItem<string | number>

export interface NodeOverridesDoc {
  explicit_selection?: boolean
  selected_keys?: string[]
  items?: Record<string, NodeOverrideItem>
}

/** 定位被搜索或分组筛选隐藏的错误行。 */
export class NodeInputError extends PlanInputError {
  readonly key: string

  constructor(key: string, message: string) {
    super('nodes', `${key} 的${message}`)
    this.key = key
  }
}

export const nodeNumberFields = [
  ['multiplier', '倍率'],
  ['speed_mbps', '限速 Mbps'],
  ['max_conns', '连接数'],
  ['quota_gb', '节点流量 (GB)'],
] as const

// --- 输入时保留小数和未完成的文本，保存时才解析。空白倍率恢复继承，显式零免费 ---
function nodeItemFields(key: string, source: NodeOverrideDraft) {
  const { multiplier, speed_mbps, max_conns, quota_gb, ...rest } = source
  const item: NodeOverrideItem = rest
  for (const [field, label] of nodeNumberFields) {
    const raw = source[field]
    if (typeof raw !== 'string') {
      if (raw !== undefined) item[field] = raw
    } else if (raw.trim()) {
      try {
        const value = field === 'max_conns' ? planCount(raw.trim()) : billingNumber(raw, label)
        if (value === null) throw new Error('连接数请填写 0 或正整数')
        item[field] = value
      } catch (err) {
        throw new NodeInputError(key, err instanceof Error ? err.message : `${label}无效`)
      }
    }
  }
  return item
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

/** 只读取服务端校验过的字段，损坏的自动分配规则从不授权开始修复。 */
export function planPolicyView(plan: PlanModel | null) {
  let badTags = plan?.InvalidNodeTags
  let badOverrides = plan?.InvalidNodeOverrides
  let tags: string[] = []
  let original: NodeOverridesDoc = {}
  // --- 旧缓存可能没有标记，单个套餐的异常不能使整页渲染失败 ---
  if (plan && !badTags) {
    try {
      const parsed = JSON.parse(plan.NodeTagsJSON)
      if (Array.isArray(parsed) && parsed.every((tag) => typeof tag === 'string')) tags = parsed
      else badTags = true
    } catch {
      badTags = true
    }
  }
  if (plan && !badOverrides) {
    try {
      const parsed = JSON.parse(plan.NodeOverridesJSON)
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed) &&
          (parsed.selected_keys === undefined || Array.isArray(parsed.selected_keys))) original = parsed
      else badOverrides = true
    } catch {
      badOverrides = true
    }
  }
  const issue = badTags && badOverrides ? '节点标签和选择规则' : badTags ? '节点标签' : badOverrides ? '节点选择规则' : ''
  const replaceSelection = Boolean(issue && !explicitSelection(original))
  const overrides = replaceSelection
    ? { explicit_selection: true, selected_keys: [], items: original.items }
    : original
  return { tags, overrides, issue, replaceSelection }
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
  const nodeItems: Record<string, NodeOverrideDraft> = { ...doc.items }
  return { explicitNodeSelection, selectedKeys, nodeItems }
}

/** 保存时不按目录裁剪。暂时停用的节点仍属于原套餐，只有管理员可移除。 */
export function planNodeFields(draft: ReturnType<typeof planNodeDraft>): NodeOverridesDoc {
  const items = Object.fromEntries(Object.entries(draft.nodeItems)
    .map(([key, source]) => [key, nodeItemFields(key, source ?? {})] as const)
    .filter(([, item]) => Object.keys(item).length > 0))
  return {
    explicit_selection: draft.explicitNodeSelection,
    selected_keys: draft.explicitNodeSelection ? draft.selectedKeys : [],
    items,
  }
}

/** 普通编辑不触碰故障字段。确认修复时只补齐必须替换的字段。 */
export function nodeRepairFields(plan: PlanModel, draft: ReturnType<typeof planNodeDraft>, repairing: boolean) {
  if (!repairing) return {}
  if (!plan.NodeRepairVersion) throw new Error('缺少修复版本，请重新加载套餐')
  const { replaceSelection } = planPolicyView(plan)
  return {
    ...(plan.InvalidNodeTags ? { NodeTagsJSON: '[]' } : {}),
    ...(replaceSelection ? { NodeOverridesJSON: JSON.stringify(planNodeFields({ ...draft, explicitNodeSelection: true })) } : {}),
  }
}
