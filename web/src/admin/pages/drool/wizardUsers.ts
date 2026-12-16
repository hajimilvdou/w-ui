import { tr } from '../../../shared/language.ts'
import { apiFetch, ApiHTTPError } from '../../../shared/format.ts'
import { subscriptionURLs } from '../../../shared/subscriptionLinks.ts'
import { clearSwrCache } from '../../../shared/swrCache.ts'
import type { BatchUserResult } from './droolPresets'

interface BatchRequest {
  plan_id: number
  prefix: string
  count: number
  expire_days: number
  remark: string
  exact_single: boolean
}

interface BatchReply {
  plan_id: number
  count: number
  users: BatchUserResult[]
}

const CHECK_USERS = tr('请到用户管理核对该套餐的账号，未收到初始密码时可重置密码', 'Check this plan’s accounts under Users. Reset passwords if you did not receive the initial credentials.')

function matchesUsername(name: string, request: BatchRequest) {
  if (typeof name !== 'string' || !name.startsWith(request.prefix)) return false
  if (request.exact_single && request.count === 1 && name === request.prefix) return true
  // --- 与后端 %02d 一致，允许同名顺延、跳号及超过 99 的编号 ---
  return /^(?:0[1-9]|[1-9]\d+)$/.test(name.slice(request.prefix.length))
}

function portalOrigin(portal: string) {
  // --- 保留服务端原始主机名和显式默认端口，避免 URL 规范化后误报 ---
  if (typeof portal !== 'string') return null
  const match = /^(https?:\/\/[^/?#\\\s]+)\/[^?#\\\s]+$/.exec(portal)
  if (!match) return null
  try {
    const url = new URL(portal)
    return url.username || url.password || url.pathname === '/' ? null : match[1]
  } catch {
    return null
  }
}

function matchesUser(user: BatchUserResult, request: BatchRequest, portal: string, origin: string) {
  if (!Number.isSafeInteger(user?.id) || user.id <= 0 || !matchesUsername(user.username, request) ||
      typeof user.password !== 'string' || !user.password.trim() || user.user_portal_url !== portal ||
      typeof user.sub_token !== 'string' || !/^[a-f0-9]{32}$/.test(user.sub_token)) return false
  const expiryMatches = request.expire_days === 0
    ? user.expire_at === null
    : typeof user.expire_at === 'string' && Number.isFinite(Date.parse(user.expire_at))
  if (!expiryMatches) return false

  const expected = subscriptionURLs(origin + '/s/' + user.sub_token)
  return (Object.keys(expected) as Array<keyof typeof expected>).every(key => user[key] === expected[key])
}

/** 所有账号和订阅地址核对通过后，才允许整批展示和导出。 */
export function confirmedUsers(reply: BatchReply, request: BatchRequest) {
  const users = reply?.users
  const { count, plan_id } = request
  const portal = users?.[0]?.user_portal_url
  const origin = portal && portalOrigin(portal)
  if (reply?.plan_id !== plan_id || reply.count !== count || !Array.isArray(users) || users.length !== count ||
      !origin || !users.every(user => matchesUser(user, request, portal, origin)) ||
      new Set(users.map(user => user.id)).size !== count ||
      new Set(users.map(user => user.username)).size !== count ||
      new Set(users.map(user => user.sub_token)).size !== count) {
    throw new Error(tr('开户回执不完整或与本次提交不一致，', 'Account confirmation was incomplete or didn\'t match the request.') + CHECK_USERS)
  }
  return users
}

/** 请求中断时开户可能已经提交，重试仍要求空套餐，并让用户管理重新读取。 */
export async function createWizardUsers(request: BatchRequest) {
  let reply: BatchReply
  try {
    reply = await apiFetch<BatchReply>('./api/users/batch', {
      method: 'POST',
      body: JSON.stringify({ ...request, require_empty_plan: true, never_expire: request.expire_days === 0 }),
    })
  } catch (err) {
    if (err instanceof ApiHTTPError) throw err
    throw new Error(tr('未收到完整的开户回执，', 'Account confirmation was incomplete.') + CHECK_USERS)
  } finally {
    clearSwrCache(['./api/users'])
  }
  return confirmedUsers(reply, request)
}
