import { tr } from '../../shared/language.ts'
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
    throw new Error(tr('用户选择无效，请刷新后重新选择', 'Invalid user selection. Refresh and select users again.'))
  }
  const who = single ? `「${users[0].username}」` : tr('{0} 名用户', '{0} users', count)
  const notes: string[] = []
  if (hidden) notes.push(tr('其中 {0} 人不在当前搜索结果中，也会一起操作。', 'This action includes {0} selected users outside the current search results.', hidden))
  let label: string
  const version = users[0].quota_reset_version
  switch (action) {
    case 'reset_link':
      label = tr('重置{0}的订阅链接', 'Reset subscription link for {0}', who)
      notes.push(tr('旧链接和二维码会立即失效，请把新链接发给本人重新导入。', 'The old link and QR code will stop working immediately. Send the new link to the user to import again.'))
      break
    case 'reset_traffic':
      if (typeof version !== 'string' || !/^[a-f0-9]{64}$/.test(version)) {
        throw new Error(tr('无法确认流量周期，请刷新页面后重试', 'Couldn\'t verify the billing cycle. Refresh and try again.'))
      }
      label = tr('清空{0}本周期已用流量', 'Clear current-cycle usage for {0}', who)
      notes.push(tr('此操作无法撤销，不会启用已停用的账号或延长有效期。', 'This cannot be undone. It will not enable disabled accounts or extend expiry dates.'))
      break
    case 'renew_days':
      label = tr('为{0}续期 {1} 天', 'Extend {0} by {1} days', who, input.days)
      break
    case 'never_expire':
      label = tr('将{0}设为永久有效', 'Give {0} permanent access', who)
      break
    case 'set_plan':
      label = tr('将{0}切换到套餐「{1}」', 'Switch {0} to plan “{1}”', who, input.plan.Name)
      notes.push(tr('首次绑定{0}。切回时恢复原到期日，已用流量不变。', 'First assignment: {0}. Switching back restores the original expiry date and keeps usage.', input.plan.DefaultExpireDays ? tr('有效期为 ', 'Validity: ') + input.plan.DefaultExpireDays + tr(' 天', ' days') : tr('永久有效', 'Never expires')))
      break
    case 'enable':
      label = tr('启用{0}', 'Enable {0}', who)
      break
    case 'disable':
      label = tr('停用{0}', 'Disable {0}', who)
      notes.push(tr('停用后将断开在线连接。', 'Disabling disconnects active sessions.'))
      break
    case 'delete':
      label = tr('删除{0}', 'Delete {0}', who)
      notes.push(tr('删除后无法撤销。', 'Deletion cannot be undone.'))
      break
  }

  const renewal = action === 'renew_days' || action === 'never_expire'
  if (renewal) {
    if (users.some(u => typeof u.enabled !== 'boolean' || (u.expire_at !== null && !validDate(u.expire_at)))) {
      throw new Error(tr('用户启用状态或有效期不完整，请刷新核对', 'Account status or expiry is missing. Refresh to check.'))
    }
    const permanent = users.filter(u => u.expire_at === null).length
    const disabled = users.filter(u => !u.enabled).length
    if (action === 'renew_days' && permanent) notes.push(tr('{0} 名永久用户将改为从现在起 {1} 天有效。', '{0} users with permanent access will now expire in {1} days.', permanent, input.days))
    if (disabled) notes.push(tr('{0} 名已停用用户将重新启用。', '{0} disabled users will be enabled again.', disabled))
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
  if (body && body.length > 2 * 1024 * 1024) throw new Error(tr('选中人数过多，请分批操作', 'Too many users selected. Work in smaller batches.'))
  const endpoint = action === 'reset_link' ? 'reset-token' : action === 'reset_traffic' ? 'reset-traffic' : 'renew'
  const url = single ? `./api/users/${ids[0]}/${endpoint}` : './api/users/batch-action'
  const prompt = notes.length ? { title: label, message: tr('确认{0}？{1}', 'Confirm: {0}? {1}', label, notes.join('')), danger: reset || action === 'delete' } : null

  const submit = async () => {
    const headers = action === 'reset_traffic' ? { 'If-Match': JSON.stringify(version) } : undefined
    const reply = await apiFetch<Partial<BatchUserActionResponse> & { expire_at?: string }>(url, { method: 'POST', body, headers })
    if (reply?.ok !== true || (!reset && (single ? !validDate(reply.expire_at) : reply.affected !== count))) {
      throw new Error(tr('操作结果未能确认，请先刷新核对，避免重复操作', 'Result unknown. Refresh and check before trying again.'))
    }
  }
  return { label, prompt, submit }
}
