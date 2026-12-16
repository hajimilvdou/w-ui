import assert from 'node:assert/strict'
import test from 'node:test'
import { changedFields } from '../src/admin/pages/planLimits.ts'
import {
  NodeInputError, nodeEditHeaders, nodeRepairFields, nodeSelectionChange,
  planNodeDraft, planNodeFields, planNodeSelection, planNodeSummary, planPolicyView, validPlanCatalog,
} from '../src/admin/pages/planNodes.ts'

const catalog = [
  { key: 'inb:1', server_name: 'First', tags: [' Blue '] },
  { key: 'ext:3:nA', server_name: 'Second', tags: null },
  { key: 'inb:4', server_name: 'Third', tags: ['other'] },
]

test('空白倍率恢复继承，显式零倍率免费，保留其他配置与草稿原文', () => {
  const original = { alias: 'entry', multiplier: 1.2, quota_gb: 3, extra: true }
  const draft = planNodeDraft({ items: { 'inb:1': original } }, [], catalog)
  const save = (multiplier) => {
    const item = { ...original, multiplier }
    const fields = planNodeFields({ ...draft, nodeItems: { 'inb:1': item, 'inb:2': { multiplier: '' } } })
    assert.equal(item.multiplier, multiplier)
    assert.equal('inb:2' in fields.items, false)
    return fields.items['inb:1']
  }
  assert.deepEqual(save(''), { alias: 'entry', quota_gb: 3, extra: true })
  for (const raw of ['0', '0.', '0.00e-400']) assert.equal(save(raw).multiplier, 0)
  for (const raw of ['.29', '0.29', '2.9E-1']) assert.equal(save(raw).multiplier, 0.29)
  assert.equal(draft.nodeItems['inb:1'].multiplier, 1.2)
})

test('无效倍率和节点限制不能静默免费或覆盖旧值，筛选外的节点也能定位', () => {
  const draft = planNodeDraft({ explicit_selection: true }, [], [])
  const key = 'inb:9'
  for (const [field, inputs] of Object.entries({
    multiplier: ['1e-400', '-1E-400', '1e999', '0x10', '1e', '-', 'NaN', '-2'],
    max_conns: ['1.5', '-1', '9007199254740992'],
    speed_mbps: ['-1', '1e-400'],
    quota_gb: ['-', 'Infinity'],
  })) {
    for (const raw of inputs) {
      const nodeItems = { [key]: { [field]: raw } }
      assert.throws(() => planNodeFields({ ...draft, nodeItems }),
        (err) => err instanceof NodeInputError && err.section === 'nodes' && err.key === key)
    }
  }
  draft.nodeItems[key] = { multiplier: '0.5', speed_mbps: '1.5', max_conns: '2', quota_gb: '0' }
  assert.deepEqual(planNodeFields(draft).items[key], { multiplier: 0.5, speed_mbps: 1.5, max_conns: 2, quota_gb: 0 })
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
  const visible = new Map(catalog.map(node => [node.key, node]))
  assert.deepEqual(planNodeSummary(updated, [], catalog, visible), { explicitNodes: true, selectedCount: 2, blockedCount: 0 })
  assert.equal(updated.explicit_selection, true)
  assert.deepEqual(updated.selected_keys, keys)
  assert.deepEqual(planNodeDraft(updated, [], []).selectedKeys, keys)
})

const external = (key, dialer_key) => ({ ...catalog[1], key, name: 'same', source: 'ext', protocol: 'HTTP', dialer_key })

test('缺少前置按完整依赖路径计算，不补选、不改变顺序，也不把缺少前置当成目录缺失', () => {
  const root = external('ext:3:nA')
  const middle = external('ext:3:nB', root.key)
  const end = external('ext:3:nC', middle.key)
  const other = external('ext:4:nA')
  const nodes = [end, other, middle, root]
  const byKey = new Map(nodes.map(n => [n.key, n]))
  assert.equal(validPlanCatalog({ nodes, chains: [] }), true)
  for (const selected_keys of [
    [end.key, middle.key, other.key, 'inb:99'],
    [middle.key, other.key, end.key, middle.key, 'inb:99'],
  ]) {
    const doc = { selected_keys }
    const draft = planNodeDraft(doc, [], nodes)
    const selected = new Set(draft.selectedKeys)
    const state = planNodeSelection(selected, byKey)
    assert.equal(state.selectedCount, 3)
    assert.equal(state.readyCount, 1)
    assert.equal(state.missingCount, 1)
    assert.equal(state.blocked.get(end.key), root)
    assert.equal(state.blocked.get(middle.key), root)
    assert.deepEqual(planNodeSummary(doc, [], nodes, byKey), { explicitNodes: true, selectedCount: 3, blockedCount: 2 })
    assert.deepEqual(planNodeFields(draft).selected_keys, [...new Set(selected_keys)])
    assert.equal(selected.has(root.key), false)
    selected.add(root.key)
    assert.equal(planNodeSelection(selected, byKey).readyCount, 4)
    selected.delete(middle.key)
    assert.equal(planNodeSelection(selected, byKey).blocked.get(end.key), middle)
  }
  assert.deepEqual(planNodeSummary({}, [], nodes, byKey), { explicitNodes: false, selectedCount: 4, blockedCount: 0 })
})

test('目录拒绝缺失、跨来源、循环和无效的前置引用', () => {
  const key = 'ext:3:nA'
  for (const parent of [key, 'ext:3:missing', 'ext:30:nA', 'ext:3:nB', '', null, 3]) {
    const nodes = [external(key, parent), external('ext:3:nB', key), external('ext:30:nA')]
    assert.equal(validPlanCatalog({ nodes, chains: [] }), false)
  }
})

test('长链路按引用迭代处理，不依赖调用栈或目录顺序', () => {
  const nodes = Array.from({ length: 12000 }, (_, i) => external(`ext:1:${i}`, i ? `ext:1:${i - 1}` : undefined)).reverse()
  assert.equal(validPlanCatalog({ nodes, chains: [] }), true)
  const index = new Map(nodes.map(node => [node.key, node]))
  const selected = new Set(index.keys())
  selected.delete('ext:1:0')
  const { blocked, readyCount } = planNodeSelection(selected, index)
  assert.equal(readyCount, 0)
  assert.equal(blocked.size, nodes.length - 1)
  assert.equal(blocked.get(nodes[0].key).key, 'ext:1:0')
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

test('自动分配修改别名、切换手选与恢复自动分配分别保留原有授权语义', () => {
  const nodes = [{ ...catalog[0], hidden_landing: true }, catalog[1]]
  const index = new Map(nodes.map(node => [node.key, node]))
  const auto = planNodeDraft({}, [], nodes)
  const aliases = { ...auto, nodeItems: { 'inb:1': { alias: 'demo' } } }
  assert.deepEqual(nodeSelectionChange(auto, aliases, index, false), { switching: false, warning: '' })
  const sorted = { ...aliases, explicitNodeSelection: true, selectedKeys: [...aliases.selectedKeys].reverse() }
  const change = nodeSelectionChange(auto, sorted, index, false)
  assert.equal(change.switching, true)
  assert.match(change.warning, /1 个隐藏落地/)
  assert.equal(nodeSelectionChange(auto, { ...sorted, selectedKeys: [catalog[1].key] }, index, false).warning, '')
  assert.deepEqual(nodeSelectionChange(sorted, sorted, index, false), { switching: false, warning: '' })
  assert.match(nodeSelectionChange(sorted, sorted, index, true).warning, /隐藏落地/)
  const restored = { ...sorted, explicitNodeSelection: false, selectedKeys: auto.selectedKeys }
  assert.deepEqual(planNodeFields(restored), planNodeFields(aliases))
  assert.deepEqual(planNodeFields(restored).selected_keys, [])
  assert.equal(planNodeFields(restored).items['inb:1'].alias, 'demo')
})

test('编辑线路或启用规则时必须核对套餐版本', () => {
  const version = 'a'.repeat(64)
  const current = { NodePolicyVersion: version }
  const headers = { 'If-Match': JSON.stringify(version) }
  for (const update of [{ NodeOverridesJSON: '{}' }, { NodeTagsJSON: '[]' }, { UsePlanNodeNames: false }, { EnforceRules: true }, { AutoThrottleRulesJSON: '[]' }, { ForwardQuotaJSON: '{}' }]) {
    assert.deepEqual(nodeEditHeaders(current, update), headers)
    assert.deepEqual(nodeEditHeaders({ NodeRepairVersion: version }, update), headers)
    assert.equal(nodeEditHeaders(null, update), undefined)
    assert.throws(() => nodeEditHeaders({}, update), /版本/)
    assert.throws(() => nodeEditHeaders({ NodePolicyVersion: '*' }, update), /版本/)
  }
  assert.equal(nodeEditHeaders({}, { Name: 'new' }), undefined)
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
