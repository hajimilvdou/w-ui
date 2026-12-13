import assert from 'node:assert/strict'
import test from 'node:test'
import { customTargetFields, readCustomTargets } from '../src/admin/pages/servers/customTargets.ts'

const first = { name: 'A', host_port: 'a.invalid', probe_type: 'icmp', target_id: 2147483648, interval_sec: 45 }
const initial = readCustomTargets(JSON.stringify([first]))

test('改名保留线路编号和采样间隔，兼容没有类型的旧线路', () => {
  const renamed = { ...initial[0], name: ' B ' }
  const fields = customTargetFields([renamed], initial)
  assert.deepEqual(JSON.parse(fields.custom_targets_json), [{ ...first, name: 'B' }])
  assert.deepEqual(readCustomTargets('[{"name":"A","host_port":"a.invalid"}]'), [
    { name: 'A', host_port: 'a.invalid', probe_type: 'tcping' },
  ])
})

test('任意一行不完整时阻止保存，不能过滤后覆盖其他线路', () => {
  for (const patch of [{ name: ' ' }, { host_port: '' }, { name: '', host_port: '' }]) {
    const partial = { ...first, ...patch }
    assert.throws(() => customTargetFields([first, partial], initial), /第 2 条线路/)
    assert.throws(() => customTargetFields([partial], initial), /第 1 条线路/)
  }
})

test('未编辑或撤销编辑时不写线路，主动清空时恢复全局配置', () => {
  assert.deepEqual(customTargetFields(initial, initial), {})
  assert.deepEqual(customTargetFields([{ ...initial[0], name: ' A ' }], initial), {})
  assert.deepEqual(customTargetFields([], readCustomTargets('')), {})
  assert.deepEqual(customTargetFields([], initial), { custom_targets_json: '' })
})

test('损坏的列表不能显示成空列表或只保留可读部分，允许明确重置', () => {
  for (const raw of ['[', 'null', '{}', '[null]', JSON.stringify([first, {}]),
    JSON.stringify([{ ...first, target_id: 2 ** 53 }]), JSON.stringify([{ ...first, probe_type: 'unknown' }])]) {
    const unreadable = readCustomTargets(raw)
    assert.equal(unreadable, null)
    assert.deepEqual(customTargetFields(unreadable, unreadable), {})
    assert.deepEqual(customTargetFields([], unreadable), { custom_targets_json: '' })
  }
})
