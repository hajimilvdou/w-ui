import type { CustomRuleProvider, GroupSpec, SubTemplateModel } from '../types'

function parseList<T>(raw: string): T[] | null {
  try {
    const rows: unknown = JSON.parse(raw)
    if (!Array.isArray(rows) || rows.some((row) => !row || typeof row !== 'object' || Array.isArray(row))) {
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
  const groups = parseList<GroupSpec>(groupsRaw)
  const rules = parseList<CustomRuleProvider>(rulesRaw)
  return {
    groups: groups ?? [],
    customRules: rules ?? [],
    repairGroups: groups === null ? groupsRaw : null,
    repairRules: rules === null ? rulesRaw : null,
  }
}

export type TemplatePreview = { preview: string; node_count: number }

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
      if (!signal.aborted) fail(err instanceof Error ? err.message : '预览失败，请重试')
    }
  }, delay)
  return () => {
    clearTimeout(timer)
    controller.abort()
  }
}
