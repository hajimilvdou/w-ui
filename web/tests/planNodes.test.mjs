import assert from 'node:assert/strict'
import test from 'node:test'
import { changedFields } from '../src/admin/pages/planLimits.ts'
import { planNodeDraft, planNodeFields, planNodeSummary, validPlanCatalog } from '../src/admin/pages/planNodes.ts'

const catalog = [
  { key: 'inb:1', server_name: 'First', tags: [' Blue '] },
  { key: 'ext:3:nA', server_name: 'Second', tags: null },
  { key: 'inb:4', server_name: 'Third', tags: ['other'] },
]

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
