import { tr } from '../../shared/language.ts'
import type { PlanModel } from '../types'
import { PlanInputError } from './planLimits.ts'

export const throttleInputs = [
  { key: 'threshold_mbps', label: tr('阈值 (Mbps)', 'Threshold (Mbps)'), min: 1, integer: false },
  { key: 'duration_sec', label: tr('持续秒数', 'Duration (seconds)'), min: 5, integer: true },
  { key: 'limit_mbps', label: tr('降速至 (Mbps)', 'Reduce speed to (Mbps)'), min: 1, integer: false },
  { key: 'penalty_min', label: tr('降速分钟数', 'Throttle duration (minutes)'), min: 1, integer: true },
] as const

export const forwardInputs = [
  { key: 'max_rules', label: tr('规则数 (0=不开放)', 'Rules (0 = disabled)'), min: 0, integer: true },
  { key: 'max_entry_ports', label: tr('入口端口数 (0=不限)', 'Entry ports (0 = unlimited)'), min: 0, integer: true },
  { key: 'speed_limit_mbps', label: tr('转发限速 Mbps (0=不限)', 'Forwarding speed in Mbps (0 = unlimited)'), min: 0, integer: false },
  { key: 'max_conns', label: tr('转发连接数 (0=不限)', 'Forwarding connections (0 = unlimited)'), min: 0, integer: true },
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
  if (!row || typeof row !== 'object' || Array.isArray(row)) throw new Error(tr('配置格式无效', 'Invalid configuration format'))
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
      const prefix = index === undefined ? '' : tr('第 {0} 条规则的', 'Rule {0} ·', index + 1)
      throw new PlanInputError(index === undefined ? 'forward' : 'limits',
        tr('{0}{1}请填写不小于 {2} 的{3}', '{0}{1}: enter a value of at least {2} ({3})', prefix, field.label, field.min, field.integer ? tr('整数', 'whole number') : tr('数值', 'number')))
    }
    result[field.key] = value
  }
  return result
}

/** 与后端 canonicalClientTemplateKey 保持一致的客户端别名规范表。 */
export function canonicalClientTemplateKey(key: string): string {
  switch (key.trim().toLowerCase()) {
    case 'clash':
    case 'mihomo':
    case 'stash':
    case 'yaml':
      return 'clash'
    case 'singbox':
    case 'sing-box':
    case 'sfa':
    case 'sfi':
    case 'sfm':
    case 'sft':
    case 'json':
      return 'singbox'
    case 'surge':
    case 'surge5':
    case 'conf':
      return 'surge'
    case 'loon':
      return 'loon'
    case 'qx':
    case 'quantumultx':
      return 'quantumultx'
    default:
      return key.trim().toLowerCase()
  }
}

export const KNOWN_CLIENT_TEMPLATE_FAMILIES = new Set(['clash', 'singbox', 'surge', 'loon', 'quantumultx'])

export interface ParsedClientTemplates {
  templates: Record<string, number>
  conflicts: Record<string, { key: string; id: number }[]>
  unknownKeys: { key: string; id: number }[]
  corrupt: boolean
}

/** 载入套餐客户端模板映射：合并旧别名到规范键；严格区分损坏 JSON/非数字值、未知键与同端别名冲突。 */
export function parsePlanClientTemplates(raw?: string): ParsedClientTemplates {
  const templates: Record<string, number> = {}
  const conflicts: Record<string, { key: string; id: number }[]> = {}
  const unknownKeys: { key: string; id: number }[] = []
  if (!raw || !raw.trim()) return { templates, conflicts, unknownKeys, corrupt: false }
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return { templates, conflicts, unknownKeys, corrupt: true }
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return { templates, conflicts, unknownKeys, corrupt: true }
  }
  const seen = new Map<string, { key: string; id: number }[]>()
  for (const [rawKey, rawVal] of Object.entries(parsed as Record<string, unknown>)) {
    // 与后端 map[string]uint 严格对齐：数字字符串、负数、浮点数或非数字均视为损坏数据。
    if (typeof rawVal !== 'number' || !Number.isSafeInteger(rawVal) || rawVal < 0) {
      return { templates: {}, conflicts: {}, unknownKeys: [], corrupt: true }
    }
    const family = canonicalClientTemplateKey(rawKey)
    if (!family || rawVal === 0) continue
    if (!KNOWN_CLIENT_TEMPLATE_FAMILIES.has(family)) {
      unknownKeys.push({ key: rawKey, id: rawVal })
      continue
    }
    const list = seen.get(family) || []
    list.push({ key: rawKey, id: rawVal })
    seen.set(family, list)
  }
  for (const [family, list] of seen.entries()) {
    const distinct = new Set(list.map(item => item.id))
    if (distinct.size > 1) {
      conflicts[family] = list
    } else {
      templates[family] = list[0].id
    }
  }
  return { templates, conflicts, unknownKeys, corrupt: false }
}

/** 序列化时输出已知规范键的正整数映射，并保留尚未主动清除的未知历史键，避免编辑已知客户端时静默删除扩展数据。 */
export function serializePlanClientTemplates(
  templates: Record<string, number>,
  preservedUnknown: { key: string; id: number }[] = [],
): Record<string, number> {
  const out: Record<string, number> = {}
  for (const item of preservedUnknown) {
    if (item.key && Number.isSafeInteger(item.id) && item.id > 0) {
      out[item.key] = item.id
    }
  }
  for (const [key, rawVal] of Object.entries(templates)) {
    const family = canonicalClientTemplateKey(key)
    const id = Number(rawVal)
    if (KNOWN_CLIENT_TEMPLATE_FAMILIES.has(family) && Number.isSafeInteger(id) && id > 0) {
      out[family] = id
    }
  }
  return out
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
