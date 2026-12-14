import assert from 'node:assert/strict'
import test from 'node:test'
import {
  applyCustomRulePatch, groupReferences, isMrsRule, nextTemplateName, renameGroup, ruleFormatSelection, schedulePreview, templateDraft,
} from '../src/admin/pages/templateContent.ts'

test('损坏列表保留原文，未损坏的另一项仍能载入', () => {
  for (const raw of ['[', '{}', 'null', '[null]', '[42]', '[[]]']) {
    const draft = templateDraft({ GroupsSpecJSON: raw, CustomRulesJSON: '[{"name":"kept"}]' })
    assert.equal(draft.repairGroups, raw)
    assert.equal(draft.repairRules, null)
    assert.deepEqual(draft.customRules, [{ name: 'kept' }])
  }
  assert.equal(templateDraft({ GroupsSpecJSON: '[]', CustomRulesJSON: '[]' }).repairGroups, null)
})

test('固定成员或规则目标类型错误时保留原文供修复', () => {
  for (const raw of ['[{"name":"x","proxies":1}]', '[{"name":"x","proxies":[null]}]', '[{"name":{} }]']) {
    assert.equal(templateDraft({ GroupsSpecJSON: raw }).repairGroups, raw)
  }
  const raw = '[{"target_group":[]}]'
  assert.equal(templateDraft({ CustomRulesJSON: raw }).repairRules, raw)
})

test('重命名一次性迁移精确引用，保留未知字段、相似节点、默认目标和原始草稿', () => {
  const content = {
    groups: [
      { name: '主组', proxies: [' 入口 ', '入口备用', 'DIRECT'], future: true },
      { name: '入口', filter: '入口', proxies: ['节点'] },
      { name: '备用', proxies: ['入口'] },
    ],
    customRules: [{ name: 'a', target_group: '入口', future: 9 }, { name: 'b', target_group: '' }, { name: 'c' }],
  }
  const before = structuredClone(content)
  const refs = groupReferences(content, 1, 'clash')
  assert.deepEqual(refs.parents.map((row) => row.name), ['主组', '备用'])
  assert.deepEqual(refs.rules.map((row) => row.name), ['a'])
  const result = renameGroup(content, 1, ' 新入口 ', 'clash')
  assert.deepEqual(result.groups, [
    { name: '主组', proxies: ['新入口', '入口备用', 'DIRECT'], future: true },
    { name: '新入口', filter: '入口', proxies: ['节点'] },
    { name: '备用', proxies: ['新入口'] },
  ])
  assert.deepEqual(result.customRules, [{ name: 'a', target_group: '新入口', future: 9 }, { name: 'b', target_group: '' }, { name: 'c' }])
  assert.deepEqual(content, before)
})

test('Surge 按最终名称检查歧义，不把临时重名或内置策略写进引用', () => {
  const content = {
    groups: [{ name: 'x=y' }, { name: 'A B', proxies: ['x-y'] }],
    customRules: [{ target_group: 'x=y' }],
  }
  for (const name of ['A,B', ' A B ', 'direct', 'ReJeCt', ' ', ',']) {
    assert.ok(renameGroup(content, 0, name, 'surge').error)
  }
  assert.equal(groupReferences(content, 0, 'clash').parents.length, 0)
  assert.deepEqual(renameGroup(content, 0, 'final', 'surge').groups[1].proxies, ['final'])
  assert.deepEqual(content.groups[1].proxies, ['x-y'])
  assert.ok(renameGroup({ ...content, groups: [{ name: 'x=y' }, { name: 'x-y' }] }, 0, 'new', 'surge').error)
  assert.equal(nextTemplateName([{ name: '策略组 1' }, { name: '策略组 3' }], '策略组 '), '策略组 4')
})

test('规则格式兼容旧标记，编号跳过已有规则，异常字段转入原文修复', () => {
  assert.equal(nextTemplateName([{ name: 'custom_1' }, { name: 'CUSTOM_3' }], 'custom_'), 'custom_4')
  assert.equal(ruleFormatSelection(' SRS '), 'binary')
  assert.equal(ruleFormatSelection('json'), 'source')
  assert.equal(ruleFormatSelection('yaml'), '')
  assert.equal(ruleFormatSelection('yml'), 'yml')
  const raw = '[{"format":false}]'
  assert.equal(templateDraft({ CustomRulesJSON: raw }).repairRules, raw)
})

test('取消已发出的预览后，晚到的成功或失败响应均不得覆盖新结果', async () => {
  const events = []
  for (const failed of [false, true]) {
    const start = Promise.withResolvers()
    const late = Promise.withResolvers()
    const cancel = schedulePreview((signal) => {
      start.resolve(signal)
      return late.promise
    }, (value) => events.push(value), (error) => events.push(error), 0)
    const signal = await start.promise
    cancel()
    assert.ok(signal.aborted)
    if (failed) late.reject(new Error('old'))
    else late.resolve('old')
    await Promise.resolve()
  }
  const done = Promise.withResolvers()
  const stop = schedulePreview(async () => 'current', (value) => {
    events.push(value)
    done.resolve()
  }, done.reject, 0)
  await done.promise
  stop()
  assert.deepEqual(events, ['current'])
})

test('isMrsRule 仅按 URL 路径后缀或显式 mrs 格式判定，不把查询参数误判为 MRS', () => {
  assert.equal(isMrsRule({ format: 'mrs', url: 'https://rules.invalid/any' }), true)
  assert.equal(isMrsRule({ format: '', url: 'https://rules.invalid/cn.mrs?rev=1' }), true)
  assert.equal(isMrsRule({ format: 'yaml', url: 'https://rules.invalid/cn.MRS#frag' }), true)
  assert.equal(isMrsRule({ format: '', url: 'https://rules.invalid/rules?file=cn.mrs' }), false)
  assert.equal(isMrsRule({ format: 'yml', url: 'https://rules.invalid/cn.mrs' }), false)
})

test('applyCustomRulePatch 编辑旧 MRS 规则的名称或目标时不隐式覆盖 behavior，仅在切换进 MRS 时收敛默认值', () => {
  const legacyMrs = { name: 'old', url: 'https://rules.invalid/ip.mrs', format: 'mrs', behavior: 'classical', target_group: 'DIRECT' }
  assert.equal(applyCustomRulePatch(legacyMrs, { name: 'renamed' }).behavior, 'classical')
  assert.equal(applyCustomRulePatch(legacyMrs, { target_group: '节点选择' }).behavior, 'classical')
  assert.equal(applyCustomRulePatch(legacyMrs, { behavior: 'ipcidr' }).behavior, 'ipcidr')
  const fresh = { name: 'new', url: 'https://rules.invalid/a.yaml', format: '', behavior: 'classical', target_group: 'DIRECT' }
  assert.equal(applyCustomRulePatch(fresh, { format: 'mrs' }).behavior, 'domain')
  assert.equal(applyCustomRulePatch(fresh, { url: 'https://rules.invalid/a.mrs' }).behavior, 'domain')
})
