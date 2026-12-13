import assert from 'node:assert/strict'
import test from 'node:test'
import { shapeFields, swapFields, tuneFields } from '../src/admin/components/tcpFitInputs.ts'

test('空值和错误速率不能替用户应用限速，移除只发送明确指令', () => {
  for (const value of ['', ' ', '0', '-1', '1.5', '40001', 'abc', 'Infinity']) {
    assert.throws(() => shapeFields(false, value))
    assert.deepEqual(shapeFields(true, value), { off: true })
  }
  for (const rate of [1, 500, 40000]) {
    assert.deepEqual(shapeFields(false, String(rate)), { rate_mbit: rate })
  }
})

test('基础调优和 Swap 必须按输入的整数执行', () => {
  assert.deepEqual(tuneFields('10', '1'), { bw_mbps: 10, rtt_ms: 1 })
  assert.deepEqual(tuneFields('40000', '2000'), { bw_mbps: 40000, rtt_ms: 2000 })
  for (const value of ['', '-1', '0', '10.5', '40001', 'NaN']) {
    assert.throws(() => tuneFields(value, '150'))
    assert.throws(() => tuneFields('500', value))
    assert.throws(() => swapFields(value))
  }
  assert.throws(() => tuneFields('9', '1'))
  assert.throws(() => tuneFields('1000', '2001'))
  assert.throws(() => swapFields('5'))
  assert.deepEqual(swapFields('4'), { size_gb: 4 })
})
