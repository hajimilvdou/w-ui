import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache } from '../../../shared/swrCache.ts'
import type { SubTemplateModel } from '../../types'
import { createdID } from './wizardRun.ts'

/** 向导交付 Clash 配置，不能仅凭规则源相同就换用其他客户端模板。 */
export function wizardTemplateID(templates: SubTemplateModel[], source: string) {
  const selected = templates.find(t => t.RuleSource === source && (!t.ClientFamily || t.ClientFamily === 'clash'))
  return selected ? createdID(selected, '模板') : 0
}

/** 新建和重试共用同一份提交数据。先核对回执中的配置，再允许后续步骤引用编号。 */
export async function saveWizardRecord(resource: 'templates' | 'plans', input: { Name: string } & Record<string, unknown>) {
  const path = './api/' + resource
  const label = resource === 'plans' ? '套餐' : '模板'
  try {
    const row = await apiFetch<{ ID: number } & Record<string, unknown>>(path + '?wizard=1', {
      method: 'POST', body: JSON.stringify(input),
    })
    const id = createdID(row, label)
    if (Object.entries(input).some(([key, value]) => value !== undefined && row[key] !== value)) {
      throw new Error(`${label}回执与本次提交不一致，请核对已保存的配置`)
    }
    return id
  } finally {
    clearSwrCache([path])
  }
}
