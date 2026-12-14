import assert from 'node:assert/strict'
import test from 'node:test'
import { portalStatus } from '../src/user/portalStatus.ts'
import { calcModeShort, formatLimitSpeed, formatNodeLimits } from '../src/shared/format.ts'

const profile = {
  enabled: true, sub_enabled: true, sub_url: '/s/example',
  traffic_used_bytes: 1, traffic_limit_bytes: 4, reset_day: 15,
}

test('无链接或暂停时隐藏订阅入口，临时额度封锁仍能更新配置', () => {
  assert.equal(portalStatus(null).canImport, false)
  for (const patch of [{ enabled: false }, { sub_enabled: false }, { sub_url: '' }]) {
    assert.equal(portalStatus({ ...profile, ...patch }).canImport, false)
  }
  assert.equal(portalStatus({ ...profile, alerts: [{ code: 'quota_exceeded' }] }).canImport, true)
})

test('配额进度遵循服务端的精确耗尽判断，重置文案尊重套餐开关', () => {
  assert.equal(portalStatus(profile).usedPct, 25)
  assert.equal(portalStatus(profile).resetLabel, '每月 15 日重置（UTC）')
  assert.equal(portalStatus({ ...profile, reset_day: 31 }).resetLabel, '每月 31 日重置（UTC，短月取月末）')
  assert.equal(portalStatus({ ...profile, monthly_reset_enabled: false }).resetLabel, '不按月重置')
  const limit = (1n << 63n) - 1n
  const near = { ...profile, traffic_limit_bytes: Number(limit), traffic_used_bytes: Number(limit - 1n) }
  assert.equal(portalStatus({ ...near, alerts: [{ code: 'quota_warning' }] }).usedPct, 99.9)
  assert.equal(portalStatus({ ...near, alerts: [{ code: 'quota_exceeded' }] }).usedPct, 100)
})

test('用户和管理端共用计费方向和整数 Kbps 限速，不丢失低位精度', () => {
  assert.deepEqual(['both', 'down_only', 'up_only', 'double_2x'].map(calcModeShort), ['双向', '仅下行', '仅上行', '双向×2'])
  assert.equal(formatLimitSpeed(0, '每节点限速 '), '不限速')
  assert.equal(formatLimitSpeed(256), '256 Kbps')
  assert.equal(formatLimitSpeed(1000), '1 Mbps')
  assert.equal(formatLimitSpeed(1536, '每节点限速 '), '每节点限速 1.536 Mbps')
  assert.equal(formatLimitSpeed(10001), '10.001 Mbps')
})

test('连接与 IP 限制按节点显示，允许超限的套餐不标成硬上限', () => {
  const policy = { max_connections: 30, max_online_ips: 2 }
  assert.equal(formatNodeLimits(policy), '每节点上限 30 个连接 · 2 个 IP')
  assert.equal(formatNodeLimits({ ...policy, over_limit_action: 'warn_only' }), '每节点参考值 30 个连接 · 2 个 IP（允许超限）')
  assert.equal(formatNodeLimits({ max_connections: 0, max_online_ips: 2 }), '每节点上限 2 个 IP')
  assert.equal(formatNodeLimits({ max_connections: 0, max_online_ips: 0 }), '连接数和 IP 数不限')
})
