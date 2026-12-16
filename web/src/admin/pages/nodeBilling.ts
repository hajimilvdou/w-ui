import { tr } from '../../shared/language.ts'
import type { NodeSummary } from '../types'
import { BYTES_PER_GB, toBaseUnit } from './planLimits.ts'

function cycleMonthsDays(cycle: string): { months: number; days: number } {
  switch ((cycle || '').toLowerCase()) {
    case 'quarterly':
      return { months: 3, days: 91.25 }
    case 'semiannual':
      return { months: 6, days: 182.5 }
    case 'yearly':
      return { months: 12, days: 365 }
    case 'biennial':
      return { months: 24, days: 730 }
    case 'triennial':
      return { months: 36, days: 1095 }
    case 'onetime':
    case 'free':
      return { months: 0, days: 0 }
    default:
      return { months: 1, days: 30 }
  }
}

/** 按服务端计费周期预览费用。免费节点仍按月顺延展示日期。 */
export function previewNodeValuationCNY(
  currency: string,
  amount: number,
  cycle: string,
  expireDate: string,
  autoRenew: boolean,
  fxRates: Record<string, number>,
  now = new Date(),
): { monthlyCNY: number; yearlyCNY: number; remainingCNY: number; daysLeft: number | null } {
  const c = (cycle || 'monthly').toLowerCase()
  const rate = fxRates[(currency || 'USD').toUpperCase()] || 1
  const priceCNY = Math.max(0, (Number(amount) || 0) * rate)

  if (c === 'onetime') {
    return { monthlyCNY: 0, yearlyCNY: 0, remainingCNY: priceCNY, daysLeft: null }
  }

  const { months, days } = cycleMonthsDays(c)
  const monthlyCNY = c === 'free' ? 0 : months > 0 ? priceCNY / months : priceCNY
  const yearlyCNY = c === 'free' ? 0 : monthlyCNY * 12

  let remainingCNY = 0
  let daysLeft: number | null = null
  if (expireDate && expireDate.trim() !== '') {
    const parsed = new Date(expireDate.includes('T') ? expireDate : `${expireDate}T00:00:00Z`)
    if (!Number.isNaN(parsed.getTime())) {
      const eff = parsed
      const renewMonths = c === 'free' ? 1 : months
      if (autoRenew && renewMonths > 0) {
        for (let i = 0; i < 120 && eff.getTime() <= now.getTime(); i++) {
          eff.setUTCMonth(eff.getUTCMonth() + renewMonths)
        }
      }
      const diffHours = (eff.getTime() - now.getTime()) / 3600000
      daysLeft = Math.max(0, Math.ceil(diffHours / 24))
      if (c !== 'free' && diffHours > 0 && days > 0 && priceCNY > 0) {
        const ratio = Math.min(1, diffHours / 24 / days)
        remainingCNY = priceCNY * ratio
      }
    }
  }
  return { monthlyCNY, yearlyCNY, remainingCNY, daysLeft }
}

const BYTES_PER_TB = BYTES_PER_GB * 1024

/** 两个入口共享字节换算。只有探针页允许选择 TB，服务器表单固定使用 GB。 */
export function nodeBillingDraft(node: NodeSummary | null, allowTB = false) {
  const bytes = node ? node.monthly_quota_bytes || 0 : 1000 * BYTES_PER_GB
  const useTB = allowTB && bytes >= BYTES_PER_TB && bytes % BYTES_PER_TB === 0
  return {
    quotaValue: String(bytes / (useTB ? BYTES_PER_TB : BYTES_PER_GB)),
    quotaUnit: (useTB ? 'TB' : 'GB') as 'GB' | 'TB',
    calcMode: node?.traffic_calc_mode || 'both',
    resetDay: String(node?.quota_reset_day || 1),
    nic: node?.nic_interface || '',
    offsetRxGB: String((node?.traffic_offset_rx || 0) / BYTES_PER_GB),
    offsetTxGB: String((node?.traffic_offset_tx || 0) / BYTES_PER_GB),
    currency: (node?.billing_currency || 'USD').toUpperCase(),
    amount: String(node?.billing_amount ?? 0),
    cycle: (node?.billing_cycle || 'monthly').toLowerCase(),
    expireDate: node?.billing_expire_at?.slice(0, 10) || '',
    autoRenew: !!node?.billing_auto_renew,
  }
}

export type NodeDraft = ReturnType<typeof nodeBillingDraft>

/** 保留显式零价格和零倍率，拒绝空值及数值溢出或下溢。 */
export function billingNumber(text: string, label: string) {
  const raw = text.trim()
  const value = Number(raw)
  const decimal = /^(\d+(?:\.\d*)?|\.\d+)(?:e[+-]?\d+)?$/i.exec(raw)
  if (!decimal || !Number.isFinite(value) || (value === 0 && /[1-9]/.test(decimal[1]))) {
    throw new Error(tr('{0}无效，请填写 0 或正数', 'Invalid {0}. Enter zero or a positive number.', label))
  }
  return value
}

/** 整张汇率表有效才写入设置草稿，保留界面未列出的自定义币种。 */
export function editedRates(previous: Record<string, number>, inputs: Record<string, string>) {
  const rates = { ...previous }
  for (const [code, text] of Object.entries(inputs)) {
    const rate = Number(text)
    if (!Number.isFinite(rate) || rate <= 0) return null
    rates[code] = rate
  }
  rates.CNY = 1
  return rates
}

/** 创建时完整提交，编辑时只提交有改动的字段，保留原到期时间的时分秒。 */
export function nodeBillingFields(d: NodeDraft, initial?: NodeDraft): Partial<NodeSummary> {
  const fields: Partial<NodeSummary> = {}
  if (d.quotaValue !== initial?.quotaValue || d.quotaUnit !== initial?.quotaUnit) {
    fields.monthly_quota_bytes = toBaseUnit(d.quotaValue, d.quotaUnit === 'TB' ? BYTES_PER_TB : BYTES_PER_GB, tr('月流量额度', 'Monthly data allowance'))
  }
  if (d.offsetRxGB !== initial?.offsetRxGB) fields.traffic_offset_rx = toBaseUnit(d.offsetRxGB, BYTES_PER_GB, tr('下行校正', 'Download adjustment'), true)
  if (d.offsetTxGB !== initial?.offsetTxGB) fields.traffic_offset_tx = toBaseUnit(d.offsetTxGB, BYTES_PER_GB, tr('上行校正', 'Upload adjustment'), true)
  if (d.resetDay !== initial?.resetDay) {
    const day = Number(d.resetDay)
    if (!Number.isInteger(day) || day < 1 || day > 28) throw new Error(tr('流量重置日请填写 1 到 28 之间的整数', 'Enter a whole number from 1 to 28 for the reset day.'))
    fields.quota_reset_day = day
  }
  if (d.calcMode !== initial?.calcMode) fields.traffic_calc_mode = d.calcMode
  if (d.nic.trim() !== initial?.nic.trim()) fields.nic_interface = d.nic.trim()
  if (d.currency !== initial?.currency) fields.billing_currency = d.currency
  if (d.amount !== initial?.amount) fields.billing_amount = billingNumber(d.amount, tr('价格', 'Price'))
  if (d.cycle !== initial?.cycle) fields.billing_cycle = d.cycle
  if (d.cycle === 'onetime') {
    if (d.cycle !== initial?.cycle) {
      fields.billing_expire_at = null
      fields.billing_auto_renew = false
    }
  } else {
    if (d.autoRenew !== initial?.autoRenew) fields.billing_auto_renew = d.autoRenew
    if (d.expireDate !== initial?.expireDate) {
      const date = d.expireDate ? new Date(d.expireDate + 'T00:00:00Z') : null
      if (date && (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, 10) !== d.expireDate)) {
        throw new Error(tr('到期日期格式无效，请重新选择', 'Invalid expiry date. Select it again.'))
      }
      fields.billing_expire_at = date?.toISOString() ?? null
    }
  }
  return fields
}

type Edits = Partial<NodeDraft>

/** 只保留用户动过的字段，刷新时其他字段跟随服务器。数量和单位始终成对保留。 */
export function editNodeBilling(initial: NodeDraft, edits: Edits, patch: Edits, saving: boolean): Edits {
  const next = { ...edits, ...patch }
  if (patch.quotaValue !== undefined || patch.quotaUnit !== undefined) {
    next.quotaValue ??= initial.quotaValue
    next.quotaUnit ??= initial.quotaUnit
    if (!saving && next.quotaValue === initial.quotaValue && next.quotaUnit === initial.quotaUnit) {
      delete next.quotaValue
      delete next.quotaUnit
    }
  }
  if (!saving) {
    for (const key of Object.keys(patch) as (keyof NodeDraft)[]) {
      if (key !== 'quotaValue' && key !== 'quotaUnit' && next[key] === initial[key]) delete next[key]
    }
  }
  return next
}

/** 回执只能清除发出时已提交的编辑，保留等待期间新填的值。 */
export function remainingNodeEdits(current: Edits, sent: Edits): Edits {
  const next = { ...current }
  for (const key of Object.keys(sent) as (keyof NodeDraft)[]) {
    if (key === 'quotaValue' || key === 'quotaUnit') continue
    if (current[key] === sent[key]) delete next[key]
  }
  if (current.quotaValue === sent.quotaValue && current.quotaUnit === sent.quotaUnit) {
    delete next.quotaValue
    delete next.quotaUnit
  }
  return next
}
