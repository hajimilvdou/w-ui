import type { PlanModel } from '../types'
import { PlanInputError } from './planLimits.ts'

export const throttleInputs = [
  { key: 'threshold_mbps', label: '阈值 (Mbps)', min: 1, integer: false },
  { key: 'duration_sec', label: '持续秒数', min: 5, integer: true },
  { key: 'limit_mbps', label: '降速至 (Mbps)', min: 1, integer: false },
  { key: 'penalty_min', label: '降速分钟数', min: 1, integer: true },
] as const

export const forwardInputs = [
  { key: 'max_rules', label: '规则数 (0=不开放)', min: 0, integer: true },
  { key: 'max_entry_ports', label: '入口端口数 (0=不限)', min: 0, integer: true },
  { key: 'speed_limit_mbps', label: '转发限速 Mbps (0=不限)', min: 0, integer: false },
  { key: 'max_conns', label: '转发连接数 (0=不限)', min: 0, integer: true },
] as const

type Input = (typeof throttleInputs | typeof forwardInputs)[number]
type Rule = Record<typeof throttleInputs[number]['key'], string>
type Quota = Record<typeof forwardInputs[number]['key'], string> & { enabled: boolean; allowed_chain_ids: number[] }

export interface PlanExtras {
  autoThrottleRules: Rule[] | null
  forwardQuota: Quota | null
}

/** 目录中暂时缺失的链保留在草稿内，单独统计，避免出现已选数量超出总数。 */
export function forwardSelection(ids: number[] | undefined, chains: { ID: number }[]) {
  const selected = new Set(ids)
  const available = new Set(chains.map(chain => chain.ID))
  const missing = [...selected].filter(id => !available.has(id))
  return { selected, missing, count: selected.size - missing.length }
}

function validNumber(field: Input, value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= field.min && (!field.integer || Number.isSafeInteger(value))
}

function readNumbers<K extends Input['key']>(row: unknown, fields: readonly (Input & { key: K })[], optional: boolean) {
  if (!row || typeof row !== 'object' || Array.isArray(row)) throw new Error('配置格式无效')
  const data = row as Record<string, unknown>
  const result: Record<string, unknown> = { ...data }
  for (const field of fields) {
    const value = optional && data[field.key] === undefined ? 0 : data[field.key]
    if (!validNumber(field, value)) throw new Error(field.label)
    result[field.key] = String(value)
  }
  return result as Record<K, string>
}

function readRules(raw?: string): Rule[] | null {
  if (raw === undefined) return []
  try {
    const rows = JSON.parse(raw)
    return Array.isArray(rows) ? rows.map(row => readNumbers(row, throttleInputs, false)) : null
  } catch {
    return null
  }
}

/** 未配置的额度默认为关闭，显式的零规则数在开关切换时保留。 */
export function readForwardQuota(raw?: string): Quota | null {
  try {
    const row = raw === undefined ? { max_rules: 1 } : JSON.parse(raw)
    const values = readNumbers(row, forwardInputs, true)
    const { enabled = false, allowed_chain_ids = [] } = row
    if (typeof enabled !== 'boolean' || !Array.isArray(allowed_chain_ids) ||
        !allowed_chain_ids.every(id => Number.isSafeInteger(id) && id > 0)) return null
    return { ...values, enabled, allowed_chain_ids }
  } catch {
    return null
  }
}

/** 两个字段独立读取，null 表示无法完整还原，须显式重置后才能覆盖。 */
export function readPlanExtras(plan: Pick<PlanModel, 'AutoThrottleRulesJSON' | 'ForwardQuotaJSON'> | null): PlanExtras {
  return {
    autoThrottleRules: readRules(plan?.AutoThrottleRulesJSON),
    forwardQuota: readForwardQuota(plan?.ForwardQuotaJSON),
  }
}

function writeNumbers(row: Rule | Quota, fields: readonly Input[], index?: number) {
  const result: Record<string, unknown> = { ...row }
  for (const field of fields) {
    const text = String(result[field.key])
    const value = Number(text)
    if (!text.trim() || !validNumber(field, value) || (value === 0 && !/^0+(\.0*)?$/.test(text))) {
      const prefix = index === undefined ? '' : `第 ${index + 1} 条规则的`
      throw new PlanInputError(index === undefined ? 'forward' : 'limits',
        `${prefix}${field.label}请填写不小于 ${field.min} 的${field.integer ? '整数' : '数值'}`)
    }
    result[field.key] = value
  }
  return result
}

/** 只写入真正编辑过的配置，保留旧数据的原始 JSON 和其他扩展字段。 */
export function planExtraFields(draft: PlanExtras, initial?: PlanExtras) {
  const fields: Pick<PlanModel, 'AutoThrottleRulesJSON' | 'ForwardQuotaJSON'> = {}
  const { autoThrottleRules, forwardQuota } = draft
  if (autoThrottleRules && JSON.stringify(autoThrottleRules) !== JSON.stringify(initial?.autoThrottleRules)) {
    fields.AutoThrottleRulesJSON = JSON.stringify(autoThrottleRules.map((row, i) => writeNumbers(row, throttleInputs, i)))
  }
  if (forwardQuota && JSON.stringify(forwardQuota) !== JSON.stringify(initial?.forwardQuota)) {
    fields.ForwardQuotaJSON = JSON.stringify(writeNumbers(forwardQuota, forwardInputs))
  }
  return fields
}
