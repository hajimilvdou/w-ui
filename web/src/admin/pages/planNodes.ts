import { tr } from '../../shared/language.ts'
import type { ChainRouteModel, PlanModel } from '../types'
import { billingNumber } from './nodeBilling.ts'
import { planCount, PlanInputError } from './planLimits.ts'

export interface CatalogNodeItem {
  key: string
  dialer_key?: string
  hidden_landing?: boolean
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
  chains: Pick<ChainRouteModel, 'ID' | 'Name' | 'ChainType' | 'DeliveryMode' | 'Enabled' | 'TransitInboundID'>[]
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
    super('nodes', tr('{0} 的{1}', '{0} · {1}', key, message))
    this.key = key
  }
}

export const nodeNumberFields = [
  ['multiplier', tr('倍率', 'Multiplier')],
  ['speed_mbps', tr('限速 Mbps', 'Speed limit (Mbps)')],
  ['max_conns', tr('连接数', 'Connections')],
  ['quota_gb', tr('节点流量 (GB)', 'Node data (GB)')],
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
        if (value === null) throw new Error(tr('连接数请填写 0 或正整数', 'Enter zero or a positive integer for connections'))
        item[field] = value
      } catch (err) {
        throw new NodeInputError(key, err instanceof Error ? err.message : tr('{0}无效', 'Invalid {0}', label))
      }
    }
  }
  return item
}

/** 区分成功返回的空目录与缺失、损坏的响应。 */
export function validPlanCatalog(data: PlanCatalog | undefined): data is PlanCatalog {
  if (!Array.isArray(data?.nodes) || !Array.isArray(data?.chains)) return false
  const byKey = new Map<string, CatalogNodeItem>()
  for (const node of data.nodes) {
    if (typeof node?.key !== 'string' || !node.key || byKey.has(node.key) || typeof node.name !== 'string' ||
        (node.hidden_landing !== undefined && typeof node.hidden_landing !== 'boolean') ||
        typeof node.server_name !== 'string' || typeof node.protocol !== 'string' ||
        (node.tags != null && (!Array.isArray(node.tags) || !node.tags.every((tag) => typeof tag === 'string')))) return false
    if (node.dialer_key !== undefined) {
      const prefix = node.key.match(/^ext:[1-9]\d*:/)?.[0]
      if (!prefix || typeof node.dialer_key !== 'string' || !node.dialer_key.startsWith(prefix)) return false
    }
    byKey.set(node.key, node)
  }
  // --- 全选时所有依赖都应可达。跨来源、断链与循环都不能交给编辑器 ---
  if (!inspectSelection(byKey, byKey)) return false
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
  const issue = badTags && badOverrides ? tr('节点标签和选择规则', 'Node tags and selection rules') : badTags ? tr('节点标签', 'Node tags') : badOverrides ? tr('节点选择规则', 'Node selection rules') : ''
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

type NodeIndex = ReadonlyMap<string, CatalogNodeItem>

// --- 从已选节点向前追溯，复用走过的路径。返回距离该节点最近的未选前置，绝不自动勾选 ---
function inspectSelection(selection: ReadonlySet<string> | NodeIndex, byKey: NodeIndex) {
  const blocked = new Map<string, CatalogNodeItem>()
  const checked = new Set<string>()
  let missingCount = 0
  for (const key of selection.keys()) {
    let node = byKey.get(key)
    if (!node) {
      missingCount++
      continue
    }
    if (!node.dialer_key || checked.has(key)) continue
    const path = new Set<string>()
    let required: CatalogNodeItem | undefined
    while (node.dialer_key) {
      if (checked.has(node.key)) {
        required = blocked.get(node.key)
        break
      }
      if (path.has(node.key)) return null
      path.add(node.key)
      const parent = byKey.get(node.dialer_key)
      if (!parent) return null
      if (!selection.has(parent.key)) {
        required = parent
        break
      }
      node = parent
    }
    for (const item of path) {
      checked.add(item)
      if (required) blocked.set(item, required)
    }
  }
  const selectedCount = selection.size - missingCount
  return { selectedCount, missingCount, blocked, readyCount: selectedCount - blocked.size }
}

/** 编辑器区分目录缺失和缺少前置，避免清理失效引用时误删仍在目录中的节点。 */
export function planNodeSelection(selection: ReadonlySet<string>, byKey: NodeIndex) {
  const result = inspectSelection(selection, byKey)
  if (!result) throw new Error(tr('套餐目录中的前置节点关系异常', 'Invalid prerequisite node links in the plan catalog'))
  return result
}

/** 自动分配按整个外部来源匹配，只有手动选择可能漏选同一来源中的前置。 */
export function planNodeSummary(doc: NodeOverridesDoc, tags: string[], catalog: CatalogNodeItem[], byKey: NodeIndex) {
  const explicitNodes = explicitSelection(doc)
  if (!explicitNodes) return { explicitNodes, selectedCount: taggedNodes(tags, catalog).length, blockedCount: 0 }
  const { selectedCount, blocked } = planNodeSelection(new Set(doc.selected_keys), byKey)
  return { explicitNodes, selectedCount, blockedCount: blocked.size }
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

type NodeChoice = Pick<ReturnType<typeof planNodeDraft>, 'explicitNodeSelection' | 'selectedKeys'>

/** 显式名单会独立下发已选的隐藏落地，只有首次单独下发或修复时需要提醒。 */
export function nodeSelectionChange(initial: NodeChoice, draft: NodeChoice, index: NodeIndex, repairing: boolean) {
  const switching = draft.explicitNodeSelection && !initial.explicitNodeSelection
  if (!draft.explicitNodeSelection) return { switching, warning: '' }
  const previous = new Set(switching || repairing ? [] : initial.selectedKeys)
  let revealed = 0
  for (const key of draft.selectedKeys) {
    if (!previous.has(key) && index.get(key)?.hidden_landing) revealed++
  }
  const warning = revealed ? tr('有 {0} 个隐藏落地节点将作为独立节点下发。', '{0} hidden exit nodes will be delivered separately.', revealed) : ''
  return { switching, warning }
}

/** 创建和普通资料更新无需节点版本。原有套餐的节点配置按打开时的快照提交。 */
export function nodeEditHeaders(plan: PlanModel | null, fields: Record<string, unknown>) {
  if (!plan || !['NodeTagsJSON', 'NodeOverridesJSON', 'UsePlanNodeNames', 'EnforceRules', 'AutoThrottleRulesJSON', 'ForwardQuotaJSON'].some(key => Object.hasOwn(fields, key))) {
    return undefined
  }
  const version = plan.NodePolicyVersion ?? plan.NodeRepairVersion
  if (!version || !/^[a-f0-9]{64}$/.test(version)) throw new Error(tr('缺少有效的节点配置版本，请重新加载套餐', 'Missing valid node configuration version. Reload plans.'))
  return { 'If-Match': JSON.stringify(version) }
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
  if (!plan.NodeRepairVersion) throw new Error(tr('缺少修复版本，请重新加载套餐', 'Missing repair version. Reload plans.'))
  const { replaceSelection } = planPolicyView(plan)
  return {
    ...(plan.InvalidNodeTags ? { NodeTagsJSON: '[]' } : {}),
    ...(replaceSelection ? { NodeOverridesJSON: JSON.stringify(planNodeFields({ ...draft, explicitNodeSelection: true })) } : {}),
  }
}
