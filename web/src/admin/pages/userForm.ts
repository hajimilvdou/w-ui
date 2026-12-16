import { tr } from '../../shared/language.ts'
import { apiFetch } from '../../shared/format.ts'
import type { PlanModel } from '../types'

type EnrollmentPlan = Pick<PlanModel, 'ID' | 'DefaultExpireDays'>

export interface CreatedUserInfo {
  id: number
  username: string
  password: string
  subUrl: string
  subTransportAllowed: boolean
  expireAt: string | null
}

interface CreateReply {
  user: { ID: number; Username: string; PlanID: number; ExpireAt: string | null }
  initial_password: string
  sub_url: string
  sub_transport_allowed: boolean
}

/** 空白或 0 跟随套餐，明确选择永久和指定天数时不依赖默认值。 */
export function enrollmentExpiry(plan: EnrollmentPlan | undefined, raw: string, permanent: boolean) {
  if (!plan || !Number.isSafeInteger(plan.ID) || plan.ID <= 0) throw new Error(tr('请选择当前可用的套餐', 'Select an available plan'))
  const text = raw.trim()
  const days = permanent || !text ? 0 : Number(text)
  if (!permanent && (!/^\d*$/.test(text) || !Number.isSafeInteger(days))) {
    throw new Error(tr('初始有效期请填写非负整数天数', 'Enter a whole number of days, zero or greater'))
  }
  const inherit = !permanent && days === 0
  if (inherit && (!Number.isSafeInteger(plan.DefaultExpireDays) || plan.DefaultExpireDays < 0)) {
    throw new Error(tr('套餐默认有效期无效，请刷新核对', 'Invalid default plan duration. Refresh to check.'))
  }
  return {
    plan_id: plan.ID,
    expire_days: days,
    never_expire: permanent,
    ...(inherit ? { expected_default_expire_days: plan.DefaultExpireDays } : {}),
  }
}

/** 两个表单共用长度限制，留空的具体含义由开户或编辑操作决定。 */
export function userPassword(input: string) {
  const value = input.trim()
  if (value && value.length < 4) throw new Error(tr('密码至少需要 4 位字符', 'Password must be at least 4 characters'))
  if (new TextEncoder().encode(value).length > 72) throw new Error(tr('密码长度不能超过 72 字节', 'Password cannot exceed 72 bytes'))
  return value
}

/** 只把与本次提交匹配的开户结果交给弹窗，不保存原始回包。 */
export async function createUser(
  draft: { username: string; nickname: string; remark: string; password: string; portal_access?: number },
  expiry: ReturnType<typeof enrollmentExpiry>,
): Promise<CreatedUserInfo> {
  const username = draft.username.trim()
  if (!username) throw new Error(tr('请填写用户名', 'Enter a username'))
  const reply = await apiFetch<CreateReply>('./api/users', {
    method: 'POST',
    body: JSON.stringify({
      username, nickname: draft.nickname.trim(), remark: draft.remark.trim(),
      password: userPassword(draft.password), portal_access: draft.portal_access, ...expiry,
    }),
  })
  const u = reply?.user
  if (!Number.isSafeInteger(u?.ID) || u.ID <= 0 || u.Username !== username || u.PlanID !== expiry.plan_id ||
      (u.ExpireAt !== null && (typeof u.ExpireAt !== 'string' || !Number.isFinite(Date.parse(u.ExpireAt)))) ||
      typeof reply.initial_password !== 'string' || !reply.initial_password.trim() ||
      typeof reply.sub_url !== 'string' || !reply.sub_url.trim()) {
    throw new Error(tr('开户回执不完整，请先核对用户列表，避免重复创建', 'Incomplete response. Check the user list before creating the account again.'))
  }
  return {
    id: u.ID,
    username,
    password: reply.initial_password,
    subUrl: reply.sub_url,
    subTransportAllowed: reply.sub_transport_allowed,
    expireAt: u.ExpireAt,
  }
}

/** 空补丁不发请求，非空补丁必须收到保存确认。 */
export async function saveUserEdit(id: number, patch: Record<string, unknown>) {
  const body = JSON.stringify(patch)
  if (body === '{}') return false
  const reply = await apiFetch<{ ok: boolean }>(`./api/users/${id}`, { method: 'PUT', body })
  if (reply?.ok !== true) throw new Error(tr('未收到用户保存确认，请刷新核对', 'Save not confirmed. Refresh to check.'))
  return true
}
