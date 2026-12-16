import { tr } from '../../shared/language.ts'
import type { PlanModel, UserSummary } from '../types'

type TermUser = Pick<UserSummary, 'plan_id' | 'plan_expiries' | 'expire_at'>
type TermPlan = Pick<PlanModel, 'ID' | 'DefaultExpireDays'>

export const unchangedTerm = { start: '', days: '', permanent: false }

/** 起算日取浏览器本地零点，换算为明确时刻发往主控。每个续期日固定为 24 小时。 */
export function previewPlanTerm(user: TermUser, plan: TermPlan, draft: typeof unchangedTerm, now = Date.now()) {
  const day = 86400000
  const current = plan.ID === user.plan_id
  const saved = current ? user.expire_at : user.plan_expiries?.[plan.ID]
  const source = current ? tr('当前套餐', 'Current plan') : saved === undefined ? tr('首次绑定', 'First assignment') : tr('恢复原期限', 'Restore original expiry')
  const expiry = saved === undefined
    ? plan.DefaultExpireDays ? now + plan.DefaultExpireDays * day : null
    : saved === null ? null : Date.parse(saved)
  const start = draft.start ? Date.parse(draft.start + 'T00:00:00') : undefined
  const days = Number(draft.days)
  const changed = draft.permanent || !!draft.days || !!draft.start
  const base = start ?? Math.max(expiry ?? now, now)
  const result = draft.permanent ? null : changed ? base + days * day : expiry
  let error = ''
  if (!draft.permanent && changed) {
    if (!Number.isInteger(days) || days < 1 || days > 36500) error = tr('请选择或输入 1 至 36500 天', 'Choose or enter 1 to 36500 days')
    else if (result !== null && result <= now) error = tr('到期时间必须晚于现在，请调整起算日或天数', 'Expiry must be in the future. Adjust the start date or duration.')
  }
  if (result !== null && (!Number.isFinite(result) || result > 253402300799999)) error = tr('日期超出范围，请重新选择', 'Date out of range. Choose another date.')
  const term = !changed || error ? undefined : draft.permanent ? { permanent: true }
    : { days, start_at: start === undefined ? undefined : new Date(start).toISOString() }
  return { source, expiry, result, error, term }
}

/** 到期日保留具体时刻，即使已过期也便于核对历史期限。 */
export function termTime(at: number | null) {
  if (at === null) return tr('永久有效', 'Never expires')
  const date = new Date(at)
  if (!Number.isFinite(date.getTime())) return tr('日期无效', 'Invalid date')
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`
}
