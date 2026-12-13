import { apiFetch } from '../../shared/format.ts'
import type { BatchUserActionResponse } from '../../shared/apiTypes'
import type { UserSummary } from '../types'

type Member = Pick<UserSummary, 'id' | 'username' | 'enabled' | 'expire_at'>
const validDate = (value: unknown) => typeof value === 'string' && Number.isFinite(Date.parse(value))
export type UserAction =
  | { action: 'renew_days'; days: number; single?: boolean }
  | { action: 'set_plan'; plan: { ID: number; Name: string } }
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
  const single = action === 'renew_days' && input.single
  const count = users.length
  const ids = users.map(u => u.id)
  if (!count || (single && count !== 1) || new Set(ids).size !== count || ids.some(id => !Number.isSafeInteger(id) || id <= 0)) {
    throw new Error('用户选择无效，请刷新后重新选择')
  }
  const who = single ? `「${users[0].username}」` : `${count} 名用户`
  const notes: string[] = []
  if (hidden) notes.push(`其中 ${hidden} 人不在当前搜索结果中，也会一起操作。`)
  let label: string
  switch (action) {
    case 'renew_days':
      label = `为${who}续期 ${input.days} 天`
      break
    case 'never_expire':
      label = `将${who}设为永久有效`
      break
    case 'set_plan':
      label = `将${who}切换到套餐「${input.plan.Name}」`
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
  const expected = renewal
    ? Object.fromEntries(users.map(({ id, enabled, expire_at }) => [id, { enabled, expire_at }]))
    : undefined
  const body = JSON.stringify({
    ...(!single && { user_ids: ids, action }),
    days: action === 'renew_days' ? input.days : undefined,
    plan_id: action === 'set_plan' ? input.plan.ID : undefined,
    expected_renewals: expected,
  })
  // --- 请求只含 ASCII 字段和数值、日期，大小上限与管理接口 readJSON 一致 ---
  if (body.length > 2 * 1024 * 1024) throw new Error('选中人数过多，请分批操作')
  const url = single ? `./api/users/${ids[0]}/renew` : './api/users/batch-action'
  const prompt = notes.length ? { title: label, message: `确认${label}？${notes.join('')}`, danger: action === 'delete' } : null

  const submit = async () => {
    const reply = await apiFetch<Partial<BatchUserActionResponse> & { expire_at?: string }>(url, { method: 'POST', body })
    if (reply?.ok !== true || (single ? !validDate(reply.expire_at) : reply.affected !== count)) {
      throw new Error('操作结果未能确认，请先刷新核对，避免重复操作')
    }
  }
  return { label, prompt, submit }
}
