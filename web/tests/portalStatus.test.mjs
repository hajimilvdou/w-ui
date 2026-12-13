import assert from 'node:assert/strict'
import test from 'node:test'
import { portalStatus } from '../src/user/portalStatus.ts'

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
  assert.equal(portalStatus(profile).resetLabel, '每月 15 日重置')
  assert.equal(portalStatus({ ...profile, monthly_reset_enabled: false }).resetLabel, '周期不自动重置')
  const limit = (1n << 63n) - 1n
  const near = { ...profile, traffic_limit_bytes: Number(limit), traffic_used_bytes: Number(limit - 1n) }
  assert.equal(portalStatus({ ...near, alerts: [{ code: 'quota_warning' }] }).usedPct, 99.9)
  assert.equal(portalStatus({ ...near, alerts: [{ code: 'quota_exceeded' }] }).usedPct, 100)
})
