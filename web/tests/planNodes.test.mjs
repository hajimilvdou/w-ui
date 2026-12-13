import assert from 'node:assert/strict'
import test from 'node:test'
import { changedFields } from '../src/admin/pages/planLimits.ts'
import { nodeRepairFields, planNodeDraft, planNodeFields, planNodeSummary, planPolicyView, setNodeMultiplier, validPlanCatalog } from '../src/admin/pages/planNodes.ts'

const catalog = [
  { key: 'inb:1', server_name: 'First', tags: [' Blue '] },
  { key: 'ext:3:nA', server_name: 'Second', tags: null },
  { key: 'inb:4', server_name: 'Third', tags: ['other'] },
]

test('空白倍率恢复继承，显式零倍率免费，清除时保持其他配置', () => {
  const initial = { 'inb:1': { alias: 'entry' } }
  const free = setNodeMultiplier(initial, 'inb:1', '0')
  assert.equal(free['inb:1'].multiplier, 0)
  assert.deepEqual(setNodeMultiplier(free, 'inb:1', ''), initial)
  const decimal = setNodeMultiplier(initial, 'inb:2', '0.29')
  assert.equal(decimal['inb:2'].multiplier, 0.29)
  assert.deepEqual(setNodeMultiplier(decimal, 'inb:2', ''), initial)
  for (const raw of ['-2', 'NaN', '1e999']) assert.equal(setNodeMultiplier(decimal, 'inb:2', raw), decimal)
  assert.deepEqual(initial, { 'inb:1': { alias: 'entry' } })
})

test('目录缺失不等于空目录', () => {
  assert.equal(validPlanCatalog(undefined), false)
  assert.equal(validPlanCatalog({ nodes: [] }), false)
  assert.equal(validPlanCatalog({ nodes: null, chains: [] }), false)
  assert.equal(validPlanCatalog({ nodes: [], chains: [] }), true)
  const node = { ...catalog[0], name: 'demo', protocol: 'offline' }
  assert.equal(validPlanCatalog({ nodes: [node], chains: [] }), true)
  assert.equal(validPlanCatalog({ nodes: [node, node], chains: [] }), false)
  assert.equal(validPlanCatalog({ nodes: [null], chains: [] }), false)
})

test('仅改名称或节点别名时保留暂时不可用的引用与顺序', () => {
  const keys = ['inb:9', 'ext:3:nA', 'inb:1']
  const initial = planNodeDraft({ selected_keys: keys }, [], catalog)
  const fields = (draft) => ({ Name: 'old', NodeOverridesJSON: JSON.stringify(planNodeFields(draft)) })
  assert.deepEqual(changedFields({ ...fields(initial), Name: 'new' }, fields(initial)), { Name: 'new' })
  const updated = planNodeFields({ ...initial, nodeItems: { 'inb:1': { alias: 'test' } } })
  const visible = new Set(catalog.map((node) => node.key))
  assert.deepEqual(planNodeSummary(updated, [], catalog, visible), { explicitNodes: true, selectedCount: 2 })
  assert.equal(updated.explicit_selection, true)
  assert.deepEqual(updated.selected_keys, keys)
  assert.deepEqual(planNodeDraft(updated, [], []).selectedKeys, keys)
})

test('自动套餐尊重标签和来源名，目录变化不会变成手选模式', () => {
  const doc = { explicit_selection: false, selected_keys: ['inb:4'] }
  const saved = planNodeDraft(doc, ['blue', ' SECOND '], catalog)
  assert.deepEqual(saved.selectedKeys, ['inb:1', 'ext:3:nA'])
  assert.deepEqual(planNodeFields(saved), planNodeFields(planNodeDraft(doc, [], [])))
  assert.deepEqual(planNodeFields(saved).selected_keys, [])
  assert.equal(planNodeFields(saved).explicit_selection, false)
  assert.deepEqual(planNodeDraft({}, [], catalog).selectedKeys, catalog.map((n) => n.key))
})

test('显式全不选不能恢复成全选', () => {
  const draft = planNodeDraft({ explicit_selection: true, selected_keys: [] }, [], catalog)
  assert.deepEqual(draft.selectedKeys, [])
  assert.equal(planNodeFields(draft).explicit_selection, true)
})

test('损坏选择不能被当成全选，普通保存保持原权限字段不变', () => {
  const plan = {
    NodeTagsJSON: '["blue"]', NodeOverridesJSON: '{"explicit_selection":true,"explicit_selection":false}',
    InvalidNodeOverrides: true, NodeRepairVersion: 'revision',
  }
  const view = planPolicyView(plan)
  assert.equal(view.issue, '节点选择规则')
  const draft = planNodeDraft(view.overrides, view.tags, catalog)
  assert.deepEqual(draft.selectedKeys, [])
  assert.deepEqual(nodeRepairFields(plan, draft, false), {})
  const fixed = nodeRepairFields(plan, { ...draft, selectedKeys: ['inb:4'] }, true)
  assert.equal('NodeTagsJSON' in fixed, false)
  assert.deepEqual(JSON.parse(fixed.NodeOverridesJSON), { explicit_selection: true, selected_keys: ['inb:4'], items: {} })
})

test('只修复标签时保留有效手选列表，自动模式转为手选并保留倍率', () => {
  const items = { 'inb:1': { multiplier: 1.25 } }
  const plan = {
    NodeTagsJSON: 'null', InvalidNodeTags: true, NodeRepairVersion: 'revision',
    NodeOverridesJSON: JSON.stringify({ selected_keys: ['inb:1', 'inb:9'], items }),
  }
  const view = planPolicyView(plan)
  const draft = planNodeDraft(view.overrides, view.tags, catalog)
  assert.deepEqual(draft.selectedKeys, ['inb:1', 'inb:9'])
  assert.deepEqual(nodeRepairFields(plan, draft, true), { NodeTagsJSON: '[]' })
  const auto = { ...plan, NodeOverridesJSON: JSON.stringify({ items }) }
  const fresh = planPolicyView(auto)
  const fields = nodeRepairFields(auto, planNodeDraft(fresh.overrides, fresh.tags, catalog), true)
  assert.equal(fields.NodeTagsJSON, '[]')
  assert.deepEqual(JSON.parse(fields.NodeOverridesJSON), { explicit_selection: true, selected_keys: [], items })
})

test('旧缓存损坏时可显示异常，缺少修复版本禁止覆盖', () => {
  const plan = { NodeTagsJSON: 'broken', NodeOverridesJSON: '{"selected_keys":1}' }
  const view = planPolicyView(plan)
  assert.equal(view.issue, '节点标签和选择规则')
  const draft = planNodeDraft(view.overrides, view.tags, catalog)
  assert.deepEqual(draft.selectedKeys, [])
  assert.throws(() => nodeRepairFields(plan, draft, true), /版本/)
  assert.deepEqual(planNodeDraft(planPolicyView(null).overrides, [], catalog).selectedKeys, catalog.map((n) => n.key))
})
