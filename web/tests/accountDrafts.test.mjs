import { test } from 'node:test'
import assert from 'node:assert/strict'
import { accountDrafts } from '../src/admin/pages/drool/accountDrafts.ts'
import { wizardDistribution } from '../src/admin/pages/drool/wizardRun.ts'

test('自用与多人分别计算人数、额度和期限，切换时不串用', () => {
  const { solo, batch } = accountDrafts('quick_vless')
  const one = wizardDistribution(solo.trafficGB, solo.speedMbps, false, '5')
  assert.equal(one.users, 1)
  assert.equal(one.fields.TrafficLimitBytes, 0)
  assert.equal(solo.expireDays, 0)
  const shared = wizardDistribution(batch.trafficGB, batch.speedMbps, true, '5')
  assert.equal(shared.users, 5)
  assert.equal(shared.fields.TrafficLimitBytes, 100 * 2 ** 30)
  assert.equal(shared.fields.SpeedLimitKbps, 100000)
  assert.equal(batch.expireDays, 30)
  assert.equal(batch.maxOnlineIPs, 2)
  batch.trafficGB = '20'
  assert.equal(solo.trafficGB, '0')
  assert.equal(accountDrafts('multi_share').batch.trafficGB, '100')
})
