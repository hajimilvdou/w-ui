import { apiFetch } from '../../shared/format.ts'
import type { BatchUserActionResponse } from '../../shared/apiTypes'
import type { PlanModel, UserSummary } from '../types'

type Member = Pick<UserSummary, 'id' | 'username' | 'enabled' | 'expire_at' | 'quota_reset_version' | 'plan_id'>

/** 续期和切换套餐共用绑定快照，保留服务端时间精度。 */
export function renewalSnapshot(users: Member[]) {
  return Object.fromEntries(users.map(({ id, enabled, expire_at, plan_id }) => [id, { enabled, expire_at, plan_id }]))
}
const validDate = (value: unknown) => typeof value === 'string' && Number.isFinite(Date.parse(value))
export type UserAction =
  | { action: 'reset_traffic' | 'reset_link' }
  | { action: 'renew_days'; days: number; single?: boolean }
  | { action: 'set_plan'; plan: Pick<PlanModel, 'ID' | 'Name' | 'DefaultExpireDays'> }
  | { action: 'never_expire' | 'enable' | 'disable' | 'delete' }

/** 保留跨筛选的勾选，单独统计当前看不到的用户。 */
export function userSelection<T extends Member>(users: T[], filtered: T[], ids: Set<number>) {
  const selected = users.filter(user => ids.has(user.id))
  const visible = filtered.filter(user => ids.has(user.id))
  return { selected, visible, hidden: selected.length - visible.length }
}

/** 确认框与请求共用一次选择快照，避免确认后重新计算对象和续期基准。 */
export function prepareUserAction(input: UserAction, users: Member[], hidden = 0) {
  const { action } = input
  const reset = action === 'reset_traffic' || action === 'reset_link'
  const single = reset || (action === 'renew_days' && input.single)
  const count = users.length
  const ids = users.map(u => u.id)
  if (!count || (single && count !== 1) || new Set(ids).size !== count || ids.some(id => !Number.isSafeInteger(id) || id <= 0)) {
    throw new Error('用户选择无效，请刷新后重新选择')
  }
  const who = single ? `「${users[0].username}」` : `${count} 名用户`
  const notes: string[] = []
  if (hidden) notes.push(`其中 ${hidden} 人不在当前搜索结果中，也会一起操作。`)
  let label: string
  const version = users[0].quota_reset_version
  switch (action) {
    case 'reset_link':
      label = `重置${who}的订阅链接`
      notes.push('旧链接和二维码会立即失效，请把新链接发给本人重新导入。')
      break
    case 'reset_traffic':
      if (typeof version !== 'string' || !/^[a-f0-9]{64}$/.test(version)) {
        throw new Error('无法确认流量周期，请刷新页面后重试')
      }
      label = `清空${who}本周期已用流量`
      notes.push('此操作无法撤销，不会启用已停用的账号或延长有效期。')
      break
    case 'renew_days':
      label = `为${who}续期 ${input.days} 天`
      break
    case 'never_expire':
      label = `将${who}设为永久有效`
      break
    case 'set_plan':
      label = `将${who}切换到套餐「${input.plan.Name}」`
      notes.push(`首次绑定${input.plan.DefaultExpireDays ? '有效期为 ' + input.plan.DefaultExpireDays + ' 天' : '永久有效'}。切回时恢复原到期日，已用流量不变。`)
      break
    case 'enable':
      label = `启用${who}`
      break
    case 'disable':
      label = `停用${who}`
      notes.push('停用后将断开在线连接。')
      break
    case 'delete':
      label = `删除${who}`
      notes.push('删除后无法撤销。')
      break
  }

  const renewal = action === 'renew_days' || action === 'never_expire'
  if (renewal) {
    if (users.some(u => typeof u.enabled !== 'boolean' || (u.expire_at !== null && !validDate(u.expire_at)))) {
      throw new Error('用户启用状态或有效期不完整，请刷新核对')
    }
    const permanent = users.filter(u => u.expire_at === null).length
    const disabled = users.filter(u => !u.enabled).length
    if (action === 'renew_days' && permanent) notes.push(`${permanent} 名永久用户将改为从现在起 ${input.days} 天有效。`)
    if (disabled) notes.push(`${disabled} 名已停用用户将重新启用。`)
  }
  const expected = renewal || action === 'set_plan' ? renewalSnapshot(users) : undefined
  const body = reset ? undefined : JSON.stringify({
    ...(!single && { user_ids: ids, action }),
    days: action === 'renew_days' ? input.days : undefined,
    plan_id: action === 'set_plan' ? input.plan.ID : undefined,
    expected_default_expire_days: action === 'set_plan' ? input.plan.DefaultExpireDays : undefined,
    expected_renewals: expected,
  })
  // --- 请求只含 ASCII 字段和数值、日期，大小上限与管理接口 readJSON 一致 ---
  if (body && body.length > 2 * 1024 * 1024) throw new Error('选中人数过多，请分批操作')
  const endpoint = action === 'reset_link' ? 'reset-token' : action === 'reset_traffic' ? 'reset-traffic' : 'renew'
  const url = single ? `./api/users/${ids[0]}/${endpoint}` : './api/users/batch-action'
  const prompt = notes.length ? { title: label, message: `确认${label}？${notes.join('')}`, danger: reset || action === 'delete' } : null

  const submit = async () => {
    const headers = action === 'reset_traffic' ? { 'If-Match': JSON.stringify(version) } : undefined
    const reply = await apiFetch<Partial<BatchUserActionResponse> & { expire_at?: string }>(url, { method: 'POST', body, headers })
    if (reply?.ok !== true || (!reset && (single ? !validDate(reply.expire_at) : reply.affected !== count))) {
      throw new Error('操作结果未能确认，请先刷新核对，避免重复操作')
    }
  }
  return { label, prompt, submit }
}
