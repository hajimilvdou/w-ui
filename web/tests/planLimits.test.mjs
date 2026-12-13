import assert from 'node:assert/strict'
import test from 'node:test'
import { changedPlanFields, planLimitDraft, planLimitFields } from '../src/admin/pages/planLimits.ts'

test('小数限额按原始字节和 Kbps 往返', () => {
  assert.deepEqual(planLimitDraft(268435456, 256), { quotaGB: '0.25', speedMbps: '0.256' })
  for (const [bytes, kbps] of [[1, 1], [268435456, 256], [1234567890, 1536], [0, 0]]) {
    assert.deepEqual(planLimitFields(planLimitDraft(bytes, kbps)), { TrafficLimitBytes: bytes, SpeedLimitKbps: kbps })
  }
})

test('改名不重写限额或节点，明确解除限制会发送零值', () => {
  const initial = planLimitDraft(268435456, 256)
  const original = { Name: 'old', NodeTagsJSON: '["group"]', MaxConnections: 3 }
  const patch = {
    ...changedPlanFields({ ...original, Name: 'new' }, original),
    ...planLimitFields(initial, initial),
  }
  assert.equal(JSON.stringify(patch), '{"Name":"new"}')
  assert.equal(JSON.stringify(planLimitFields({ ...initial, speedMbps: '0' }, initial)), '{"SpeedLimitKbps":0}')
  assert.equal(JSON.stringify(planLimitFields({ ...initial, quotaGB: '0' }, initial)), '{"TrafficLimitBytes":0}')
})

test('输入为空、越界或精度不足时拒绝保存', () => {
  for (const text of ['', '-1', '1e-20', '1e100', 'NaN']) {
    assert.throws(() => planLimitFields({ quotaGB: text, speedMbps: '0' }))
    assert.throws(() => planLimitFields({ quotaGB: '0', speedMbps: text }))
  }
})
