import assert from 'node:assert/strict'
import test from 'node:test'
import {
  forwardSelection, parsePlanClientTemplates, planExtraFields, readForwardQuota, readPlanExtras, serializePlanClientTemplates,
} from '../src/admin/pages/planExtras.ts'

const rule = { threshold_mbps: 100.5, duration_sec: 5, limit_mbps: 10, penalty_min: 2, note: 'keep' }
const quota = {
  enabled: false, max_rules: 0, max_entry_ports: 2, speed_limit_mbps: 1.5, max_conns: 50,
  allowed_chain_ids: [4, 8], extra: { source: 'legacy' },
}
const plan = { AutoThrottleRulesJSON: JSON.stringify([rule]), ForwardQuotaJSON: JSON.stringify(quota) }
const initial = readPlanExtras(plan)

test('已选链按当前目录计算，重号不重复统计，未找到的链不会自动移除', () => {
  const ids = [4, 8, 4]
  const result = forwardSelection(ids, [{ ID: 4 }])
  assert.equal(result.count, 1)
  assert.deepEqual(result.missing, [8])
  assert.deepEqual(ids, [4, 8, 4])
})

test('原设置不回写，切换转发开关保留零额度、所选链和扩展字段', () => {
  assert.deepEqual(planExtraFields(initial, initial), {})
  const changed = { ...initial, forwardQuota: { ...initial.forwardQuota, enabled: true } }
  const fields = planExtraFields(changed, initial)
  assert.equal(fields.AutoThrottleRulesJSON, undefined)
  assert.deepEqual(JSON.parse(fields.ForwardQuotaJSON), { ...quota, enabled: true })
  assert.equal(readForwardQuota('{}').max_rules, '0')
})

test('一组配置损坏不影响另一组，明确重置前不覆盖原值', () => {
  for (const raw of ['[', 'null', '{}', '[null]', '[{}]', JSON.stringify([{ ...rule, duration_sec: 0 }])]) {
    const draft = readPlanExtras({ ...plan, AutoThrottleRulesJSON: raw })
    assert.equal(draft.autoThrottleRules, null)
    assert.deepEqual(draft.forwardQuota, initial.forwardQuota)
    assert.deepEqual(planExtraFields(draft, draft), {})
    assert.deepEqual(planExtraFields({ ...draft, autoThrottleRules: [] }, draft), { AutoThrottleRulesJSON: '[]' })
  }
  for (const raw of ['null', '[]', '{"enabled":"false"}', '{"allowed_chain_ids":[0]}', '{"max_conns":-1}']) {
    const draft = readPlanExtras({ ...plan, ForwardQuotaJSON: raw })
    assert.equal(draft.forwardQuota, null)
    assert.deepEqual(planExtraFields(draft, draft), {})
    const fields = planExtraFields({ ...draft, autoThrottleRules: [{ ...draft.autoThrottleRules[0], limit_mbps: '3.5' }] }, draft)
    assert.equal(fields.ForwardQuotaJSON, undefined)
    assert.deepEqual(JSON.parse(fields.AutoThrottleRulesJSON), [{ ...rule, limit_mbps: 3.5 }])
  }
})

test('清空输入不能替换成默认值，额度允许明确填零，时长必须是整数', () => {
  for (const max_rules of ['', '-1', '0.5', '1e-400', '9007199254740993']) {
    const draft = { ...initial, forwardQuota: { ...initial.forwardQuota, max_rules } }
    assert.throws(() => planExtraFields(draft, initial), { section: 'forward' })
  }
  for (const field of [{ duration_sec: '4' }, { threshold_mbps: '' }, { limit_mbps: '0' }, { penalty_min: '1.5' }]) {
    const draft = { ...initial, autoThrottleRules: [{ ...initial.autoThrottleRules[0], ...field }] }
    assert.throws(() => planExtraFields(draft, initial), { section: 'limits' })
  }
  const defaults = readPlanExtras(null)
  assert.deepEqual(readPlanExtras(planExtraFields(defaults)), defaults)
})

test('客户端模板旧别名载入时归一到规范键，修改与清零不再残留别名，冲突别名显式标记', () => {
  const alias = parsePlanClientTemplates('{"mihomo":11,"sfa":12,"surge5":0}')
  assert.deepEqual(alias.templates, { clash: 11, singbox: 12 })
  assert.deepEqual(alias.conflicts, {})
  assert.deepEqual(serializePlanClientTemplates({ ...alias.templates, clash: 15 }), { clash: 15, singbox: 12 })
  assert.deepEqual(serializePlanClientTemplates({ ...alias.templates, clash: 0 }), { singbox: 12 })

  const conflict = parsePlanClientTemplates('{"clash":11,"singbox":12,"sfa":13}')
  assert.deepEqual(conflict.templates, { clash: 11 })
  assert.deepEqual(conflict.conflicts.singbox, [{ key: 'singbox', id: 12 }, { key: 'sfa', id: 13 }])
  assert.equal(conflict.conflicts.clash, undefined)

  const same = parsePlanClientTemplates('{"clash":11,"mihomo":11}')
  assert.deepEqual(same.templates, { clash: 11 })
  assert.deepEqual(same.conflicts, {})
  assert.equal(same.corrupt, false)
  assert.deepEqual(same.unknownKeys, [])

  const badJSON = parsePlanClientTemplates('{')
  assert.equal(badJSON.corrupt, true)
  const stringVal = parsePlanClientTemplates('{"clash":"11"}')
  assert.equal(stringVal.corrupt, true)

  const unknown = parsePlanClientTemplates('{"clash":5,"other":11,"OTHER":12}')
  assert.equal(unknown.corrupt, false)
  assert.deepEqual(unknown.templates, { clash: 5 })
  assert.deepEqual(unknown.conflicts, {})
  assert.deepEqual(unknown.unknownKeys, [{ key: 'other', id: 11 }, { key: 'OTHER', id: 12 }])
  assert.deepEqual(serializePlanClientTemplates({ ...unknown.templates, clash: 9 }, unknown.unknownKeys), { clash: 9, other: 11, OTHER: 12 })
  assert.deepEqual(serializePlanClientTemplates({ ...unknown.templates, clash: 9 }, []), { clash: 9 })
})
