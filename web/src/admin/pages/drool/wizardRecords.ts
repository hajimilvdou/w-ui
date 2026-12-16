import { tr } from '../../../shared/language.ts'
import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache } from '../../../shared/swrCache.ts'
import type { SubTemplateModel } from '../../types'
import { createdID } from './wizardRun.ts'

/** 向导交付 Clash 配置，不能仅凭规则源相同就换用其他客户端模板。 */
export function wizardTemplateID(templates: SubTemplateModel[], source: string) {
  const selected = templates.find(t => t.RuleSource === source && (!t.ClientFamily || t.ClientFamily === 'clash'))
  return selected ? createdID(selected, tr('模板', 'Templates')) : 0
}

/** 新建和重试共用同一份提交数据。先核对回执中的配置，再允许后续步骤引用编号。 */
export async function saveWizardRecord(resource: 'templates' | 'plans', input: { Name: string } & Record<string, unknown>) {
  const path = './api/' + resource
  const label = resource === 'plans' ? tr('套餐', 'Plans') : tr('模板', 'Templates')
  try {
    const row = await apiFetch<{ ID: number } & Record<string, unknown>>(path + '?wizard=1', {
      method: 'POST', body: JSON.stringify(input),
    })
    const id = createdID(row, label)
    if (Object.entries(input).some(([key, value]) => value !== undefined && row[key] !== value)) {
      throw new Error(tr('{0}回执与本次提交不一致，请核对已保存的配置', '{0} response does not match the request. Check the saved settings.', label))
    }
    return id
  } finally {
    clearSwrCache([path])
  }
}
