import { BYTES_PER_GB, planLimitFields, toBaseUnit } from '../planLimits.ts'
import type { BatchUserResult, ExecStep } from './droolPresets'
import type { InboundModel } from '../../types'

/** 相同的名称列表在重试时生成相同的名称，避免依赖时间戳。 */
export function makeUniqueName(base: string, existingNames: string[]): string {
  const clean = base.trim() || 'W-UI'
  const set = new Set(existingNames.map(n => n.trim().toLowerCase()))
  let candidate = clean
  for (let i = 2; set.has(candidate.toLowerCase()); i++) candidate = `${clean} #${i}`
  return candidate
}

/** 关闭保护时不改节点。启用时必须提供有效的正额度和重置日。 */
export function wizardQuota(enabled: boolean, gb: string, day: string) {
  if (!enabled) return null
  const bytes = toBaseUnit(gb, BYTES_PER_GB, '节点月流量额度')
  if (!bytes) throw new Error('节点月流量额度必须大于 0。不修改节点额度时请关闭配额保护')
  const reset = Number(day)
  if (!Number.isInteger(reset) || reset < 1 || reset > 28) throw new Error('节点重置日请填写 1 到 28 之间的整数')
  return { monthly_quota_bytes: bytes, quota_reset_day: reset }
}

/** 写入第一步前一次校验套餐和人数，避免建完节点才发现输入无效。 */
export function wizardDistribution(quotaGB: string, speedMbps: string, batch: boolean, count: string) {
  const users = batch ? Number(count) : 1
  if (!Number.isInteger(users) || users < 1 || users > 50) throw new Error('批量开户人数请填写 1 到 50 之间的整数')
  return { users, fields: planLimitFields({ quotaGB, speedMbps }) }
}

/** 任何创建接口都要确认已持久化的编号，避免用空编号执行后续步骤。 */
export function createdID(record: { ID: number }, label: string) {
  if (!Number.isSafeInteger(record?.ID) || record.ID <= 0) throw new Error(`未收到${label}编号，请先核对已创建的资源`)
  return record.ID
}

export interface BatchReply {
  plan_id: number
  count: number
  users: BatchUserResult[]
}

/** 入口和新建落地都须确认服务器、协议、端口和启用状态。 */
export function confirmedInbound(row: Pick<InboundModel, 'ID' | 'NodeID' | 'Protocol' | 'ListenPort' | 'Enabled'>, nodeID: number, protocol: string, port: number) {
  const id = createdID(row, '入站')
  if (row.NodeID !== nodeID || typeof row.Protocol !== 'string' || row.Protocol.toLowerCase() !== protocol || row.ListenPort !== port || row.Enabled !== true) {
    throw new Error('入站回执与提交信息不一致，请核对已创建的节点')
  }
  return id
}

/** 只有套餐、人数和账号明细全部匹配，才可进入交付。 */
export function confirmedUsers(reply: BatchReply, plan: number, count: number) {
  const users = reply?.users
  if (reply?.plan_id !== plan || reply.count !== count || !Array.isArray(users) || users.length !== count ||
    users.some(u => !u || !Number.isSafeInteger(u.id) || u.id <= 0 ||
      [u.username, u.password, u.sub_token, u.sub_url, u.clash_url, u.surge_url, u.singbox_url, u.base64_url, u.user_portal_url]
        .some(value => typeof value !== 'string' || !value.trim())) ||
    new Set(users.map(u => u.id)).size !== count) {
    throw new Error('开户回执不完整，请先到用户管理核对该套餐的账号')
  }
  return users
}

/** 每次搭建固定执行同一组操作，失败时从当前步骤继续。 */
export function wizardRun(
  plan: ExecStep[],
  execute: (step: ExecStep) => Promise<string>,
  publish: (steps: ExecStep[]) => void,
) {
  const steps = [...plan]
  let index = 0
  let running = false
  const update = (patch: Partial<ExecStep>) => {
    steps[index] = { ...steps[index], ...patch }
    publish([...steps])
  }
  return async () => {
    if (running || index >= steps.length) return
    running = true
    try {
      for (; index < steps.length; index++) {
        update({ status: 'running', error: undefined })
        try {
          const detail = await execute(steps[index])
          update({ status: 'done', detail })
        } catch (err) {
          const error = err instanceof Error ? err.message : '步骤执行失败，请核对已完成的操作'
          update({ status: 'error', error })
          return steps[index]
        }
      }
      return null
    } finally {
      running = false
    }
  }
}
