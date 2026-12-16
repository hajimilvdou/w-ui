import { tr } from '../../shared/language.ts'
export const BYTES_PER_GB = 1024 ** 3
export const KBPS_PER_MBPS = 1000

export interface PlanCountDraft {
  expireDays: string
  maxConns: string
  maxIPs: string
  monthlyResetEnabled: boolean
  resetMode: string
  resetDay: string
}

/** 空白、小数或超出安全整数范围的输入不能被解释成永久或不限。 */
export function planCount(text: string) {
  const value = Number(text)
  return /^\d+$/.test(text) && Number.isSafeInteger(value) ? value : null
}

/** 让编辑器在校验失败时跳转到对应设置页。 */
export class PlanInputError extends Error {
  readonly section: 'cycle' | 'limits' | 'forward' | 'nodes'

  constructor(section: PlanInputError['section'], message: string) {
    super(message)
    this.section = section
  }
}

/** 只校验待写入的整数，隐藏的固定日保留数据库原值。 */
export function planCountFields(draft: PlanCountDraft, initial?: PlanCountDraft) {
  function limit(field: 'expireDays' | 'maxConns' | 'maxIPs', label: string) {
    if (draft[field] === initial?.[field]) return undefined
    const value = planCount(draft[field])
    if (value === null) {
      throw new PlanInputError(field === 'expireDays' ? 'cycle' : 'limits', tr('{0}请填写 0 或正整数', '{0}: enter zero or a positive integer', label))
    }
    return value === Number(initial?.[field]) ? undefined : value
  }

  let resetDay: number | undefined
  if (draft.monthlyResetEnabled && draft.resetMode === 'fixed_day' &&
      (draft.resetDay !== initial?.resetDay || !initial?.monthlyResetEnabled || initial.resetMode !== 'fixed_day')) {
    const day = planCount(draft.resetDay)
    if (day === null || day < 1 || day > 31) throw new PlanInputError('cycle', tr('每月重置日请填写 1 到 31 的整数', 'Enter a whole number from 1 to 31 for the monthly reset day'))
    if (day !== Number(initial?.resetDay)) resetDay = day
  }
  return {
    ResetDay: resetDay,
    DefaultExpireDays: limit('expireDays', tr('默认有效期', 'Default validity')),
    MaxConnections: limit('maxConns', tr('连接数限制', 'Connection limit')),
    MaxOnlineIPs: limit('maxIPs', tr('同时在线 IP 数', 'Concurrent IPs')),
  }
}

/** 保留小数及输入框的空值，只有明确填写 0 才表示不限。 */
export function planLimitDraft(bytes: number | null, kbps: number | null) {
  return {
    quotaGB: bytes == null ? '' : String(bytes / BYTES_PER_GB),
    speedMbps: kbps == null ? '' : String(kbps / KBPS_PER_MBPS),
  }
}

/** 额度不能为负，流量校正允许负值。非零输入不能悄悄舍入成零。 */
export function toBaseUnit(text: string, scale: number, label: string, signed = false) {
  const value = Number(text)
  const units = Math.sign(value) * Math.round(Math.abs(value) * scale)
  if (!text.trim() || (!signed && value < 0) || !Number.isSafeInteger(units) || (units === 0 && !/^0+(\.0*)?$/.test(text))) {
    throw new Error(tr('{0}无效，请填写 0 或可换算为{1}整数的数值', 'Invalid {0}. Enter 0 or a value that converts to a {1} integer.', label, signed ? tr('非零', 'nonzero') : tr('正', 'positive')))
  }
  return units
}

/** 未改动的限额不回传，避免覆盖其他管理员的设置或损失大整数精度。 */
export function planLimitFields(draft: ReturnType<typeof planLimitDraft>, initial?: ReturnType<typeof planLimitDraft>) {
  return {
    TrafficLimitBytes: draft.quotaGB === initial?.quotaGB
      ? undefined : toBaseUnit(draft.quotaGB, BYTES_PER_GB, tr('流量额度', 'Data allowance')),
    SpeedLimitKbps: draft.speedMbps === initial?.speedMbps
      ? undefined : toBaseUnit(draft.speedMbps, KBPS_PER_MBPS, tr('限速', 'Speed limit')),
  }
}

/** 用户限额清空时显式提交 null，未修改时省略，数字 0 独立表示不限。 */
export function userLimitFields(draft: ReturnType<typeof planLimitDraft>, initial: ReturnType<typeof planLimitDraft>) {
  function override(text: string, previous: string, scale: number, label: string) {
    if (text === previous) return undefined
    return text === '' ? null : toBaseUnit(text, scale, label)
  }
  return {
    traffic_limit_override: override(draft.quotaGB, initial.quotaGB, BYTES_PER_GB, tr('流量额度', 'Data allowance')),
    speed_limit_override: override(draft.speedMbps, initial.speedMbps, KBPS_PER_MBPS, tr('限速', 'Speed limit')),
  }
}

/** 只比较可直接提交的标量字段，嵌套配置已在编辑页序列化。 */
export function changedFields<T extends Record<string, unknown>>(fields: T, initial: T) {
  return Object.fromEntries(Object.entries(fields).filter(([key, value]) => value !== initial[key]))
}
