import { tr } from '../../shared/language.ts'
import type { CustomRuleProvider, GroupSpec, SubTemplateModel } from '../types'

function parseList<T>(raw: string, valid: (row: T) => boolean): T[] | null {
  try {
    const rows: unknown = JSON.parse(raw)
    if (!Array.isArray(rows) || rows.some((row) => !row || typeof row !== 'object' || Array.isArray(row) || !valid(row))) {
      return null
    }
    return rows
  } catch {
    return null
  }
}

/** 无法载入的列表保留原文，待管理员修复后再交给可视化编辑器。 */
export function templateDraft(template: Pick<SubTemplateModel, 'GroupsSpecJSON' | 'CustomRulesJSON'> | null) {
  const groupsRaw = template?.GroupsSpecJSON ?? '[]'
  const rulesRaw = template?.CustomRulesJSON ?? '[]'
  const groups = parseList<GroupSpec>(groupsRaw, (group) =>
    typeof group.name === 'string' &&
    (group.proxies == null || (Array.isArray(group.proxies) && group.proxies.every((item) => typeof item === 'string'))))
  const rules = parseList<CustomRuleProvider>(rulesRaw, (rule) =>
    (rule.name == null || typeof rule.name === 'string') &&
    (rule.url == null || typeof rule.url === 'string') &&
    (rule.format == null || typeof rule.format === 'string') &&
    (rule.behavior == null || typeof rule.behavior === 'string') &&
    (rule.target_group == null || typeof rule.target_group === 'string'))
  return {
    groups: groups ?? [],
    customRules: rules ?? [],
    repairGroups: groups === null ? groupsRaw : null,
    repairRules: rules === null ? rulesRaw : null,
  }
}

type GroupContent = Pick<ReturnType<typeof templateDraft>, 'groups' | 'customRules'>

// --- 与订阅渲染共用的名称语义，Surge 写出前会替换分隔符 ---
function groupLabel(value: string, family: string) {
  return (family === 'surge' ? value.replace(/[,\n]/g, ' ').replace(/=/g, '-').replace(/\r/g, '') : value).trim()
}

/** 查明声明名称对应的引用，空目标指向默认组，不能按普通组名改写。 */
export function groupReferences({ groups, customRules }: GroupContent, index: number, family: string) {
  const original = groupLabel(groups[index].name, family)
  const matches = (value?: string) => !!original && !!value && groupLabel(value, family) === original
  const parents = groups.filter((group, i) => i !== index && group.proxies?.some(matches))
  const rules = customRules.filter((rule) => matches(rule.target_group))
  return { matches, parents, rules }
}

/** 编辑结束后按原始组名一次性改写引用，避免输入过程中的临时重名串改其他组。 */
export function renameGroup(content: GroupContent, index: number, input: string, family: string) {
  const { groups, customRules } = content
  const name = input.trim()
  const label = groupLabel(name, family)
  const taken = (value: string) => groups.some((group, i) => i !== index && groupLabel(group.name, family) === value)
  if (!label || /^(DIRECT|REJECT)$/i.test(label)) return { error: tr('策略组名称不能为空或使用内置策略名', 'Enter a group name that is not a built-in policy name.') }
  if (taken(label)) return { error: tr('策略组名称重复，请换一个名称', 'This group name is already in use. Choose another.') }
  const original = groupLabel(groups[index].name, family)
  if (taken(original) || /^(DIRECT|REJECT)$/i.test(original)) {
    return { error: tr('原策略组名称有歧义，请在列表 JSON 中修复引用', 'The original group name is ambiguous. Fix the references in the list JSON.') }
  }
  const { matches } = groupReferences(content, index, family)
  return {
    groups: groups.map((group, i) => {
      const next = i === index ? { ...group, name } : group
      if (!next.proxies?.some(matches)) return next
      return { ...next, proxies: next.proxies.map((member) => matches(member) ? name : member) }
    }),
    customRules: customRules.map((rule) => matches(rule.target_group) ? { ...rule, target_group: name } : rule),
  }
}

/** 删除中间条目再添加时，跳过已有的自动编号。 */
export function nextTemplateName(rows: { name: string }[], prefix: string) {
  const names = new Set(rows.map((row) => row.name?.trim().toLowerCase()))
  let index = rows.length + 1
  while (names.has(`${prefix}${index}`)) index++
  return `${prefix}${index}`
}

/** 将旧版格式别名映射到下拉选项，实际文件类型由编译器根据地址路径判断。 */
export function ruleFormatSelection(format?: string) {
  const value = format?.trim().toLowerCase() ?? ''
  switch (value) {
    case 'yaml': return ''
    case 'srs': return 'binary'
    case 'json': return 'source'
    default: return value
  }
}

/** 与后端 path.Ext(u.Path) 保持一致，仅按 URL 路径后缀识别 MRS，不把查询参数误判为格式。 */
export function isMrsRule(rule: Pick<CustomRuleProvider, 'format' | 'url'>) {
  const fmt = (rule.format ?? '').trim().toLowerCase()
  if (fmt === 'mrs') return true
  if (fmt !== '' && fmt !== 'yaml') return false
  const raw = (rule.url ?? '').trim()
  if (!raw) return false
  try {
    return new URL(raw).pathname.toLowerCase().endsWith('.mrs')
  } catch {
    return false
  }
}

/** 仅在规则由非 MRS 切换为 MRS（改格式或改 URL）时收敛默认 classical 为 domain，不篡改既有旧 MRS 行的行为。 */
export function applyCustomRulePatch(rule: CustomRuleProvider, patch: Partial<CustomRuleProvider>): CustomRuleProvider {
  const next = { ...rule, ...patch }
  const switchedIntoMrs = ('format' in patch || 'url' in patch) && !isMrsRule(rule) && isMrsRule(next)
  if (switchedIntoMrs && !('behavior' in patch) && (!next.behavior || next.behavior === 'classical')) {
    next.behavior = 'domain'
  }
  return next
}

export type TemplatePreview = { preview: string; node_count: number; total_node_count?: number }

/** 切换模板、格式或编辑内容后，取消旧请求，忽略已在途的响应。 */
export function schedulePreview(
  load: (signal: AbortSignal) => Promise<TemplatePreview>,
  show: (result: TemplatePreview) => void,
  fail: (message: string) => void,
  delay = 220,
) {
  const controller = new AbortController()
  const { signal } = controller
  const timer = setTimeout(async () => {
    try {
      const result = await load(signal)
      if (!signal.aborted) show(result)
    } catch (err) {
      if (!signal.aborted) fail(err instanceof Error ? err.message : tr('预览失败，请重试', 'Preview failed. Try again.'))
    }
  }, delay)
  return () => {
    clearTimeout(timer)
    controller.abort()
  }
}
