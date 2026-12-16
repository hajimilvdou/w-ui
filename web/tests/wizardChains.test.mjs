import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { clearSwrCache, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import { createWizardChains } from '../src/admin/pages/chainRoutes.ts'
import { wizardChainEntries, wizardLanding } from '../src/admin/pages/drool/wizardChains.ts'
import { confirmedInbound, wizardRun } from '../src/admin/pages/drool/wizardRun.ts'

const node = { id: 2, name: 'landing' }
const first = { ID: 1, NodeID: 1, Protocol: 'vless', ListenPort: 1001, Enabled: true }
const second = { ...first, ID: 2, Protocol: 'trojan', ListenPort: 1002 }
const shared = { ...second, NodeID: 2, ID: 3, Name: 'shared', Tag: 'shared', TagsJSON: '[]' }
const active = () => true
const inbounds = './api/inbounds?summary=1'
const landingList = inbounds + '&node_id=2'
afterEach(() => clearSwrCache())

test('每个入口独立命名，单协议保留原名，多协议重试的名称稳定', () => {
  assert.deepEqual(wizardChainEntries([first], 'demo', []), [{ Name: 'demo', TransitInboundID: 1 }])
  const names = ['DEMO · VLESS', ...Array.from({ length: 98 }, (_, i) => 'demo · VLESS #' + (i + 2))]
  assert.deepEqual(wizardChainEntries([first, second], 'demo', names), [
    { Name: 'demo · VLESS #100', TransitInboundID: 1 }, { Name: 'demo · TROJAN', TransitInboundID: 2 },
  ])
  assert.throws(() => wizardChainEntries([], 'demo', []), /入口/)
  for (const bad of [{ ID: 0 }, { NodeID: 3 }, { Enabled: false }, { ListenPort: 3 }, { Protocol: 'http' }]) {
    assert.throws(() => confirmedInbound({ ...first, ...bad }, 1, 'vless', 1001))
  }
})

test('外部落地一次绑定所有入口，回执不全时不建套餐，重试沿用同一批次', async t => {
  const requests = []
  const exit = { ChainType: 'node_to_http', ExitHost: 'example.invalid', ExitPort: 80 }
  const entries = wizardChainEntries([first, second], 'demo', [])
  const replies = [{ ids: [1] }, { ids: [1, 1] }, { ids: [1, 0] }, { ids: [1, 2] }]
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/chains/batch')
    assert.equal(init.method, 'POST')
    requests.push(JSON.parse(init.body))
    return Response.json(replies.shift())
  })
  let plans = 0
  const run = wizardRun([{ id: 'chains' }, { id: 'plan' }], async st => {
    if (st.id === 'chains') assert.deepEqual(await createWizardChains(1, entries, exit), [1, 2])
    else plans++
    return 'ok'
  }, () => {})
  writeSwrCache('./api/plans/catalog', {})
  for (let i = 0; i < 3; i++) {
    assert.match((await run()).error, /回执/)
    assert.equal(plans, 0)
  }
  assert.equal(await run(), null)
  assert.equal(plans, 1)
  assert.equal(requests.length, 4)
  for (const request of requests) assert.deepEqual(request, { ...exit, TransitNodeID: 1, Entries: entries })
  assert.equal(readSwrCache('./api/plans/catalog'), undefined)
})

test('复用已启用的其他落地时不隐藏共享入口，列表无效或已离开时停止', async t => {
  let rows = [{ ...shared, Enabled: false, ID: 4, Tag: 'paused' }, shared]
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, landingList)
    assert.equal(init.method, undefined)
    return Response.json(rows)
  })
  assert.deepEqual(await wizardLanding(node, 'run', active), { LandingInboundID: 3, HideLandingNode: false })
  await assert.rejects(wizardLanding(node, 'run', () => false), /已离开/)
  rows = {}
  await assert.rejects(wizardLanding(node, 'run', active), /列表无效/)
})

test('落地创建回执丢失后能找回本次新建的入站，不再创建或误选共享入站', async t => {
  let created
  let calls = 0
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (url === './api/wizard/preflight') return Response.json({ node, suggested_port_map: { trojan: 1003 } })
    assert.equal(url, init.method ? inbounds : landingList)
    if (!init.method) return Response.json(created ? [shared, created] : [])
    calls++
    created = { ...JSON.parse(init.body), ID: 5 }
    throw new Error('回执丢失')
  })
  await assert.rejects(wizardLanding(node, 'run', active), /回执丢失/)
  assert.deepEqual(await wizardLanding(node, 'run', active), { LandingInboundID: 5, HideLandingNode: true })
  assert.equal(calls, 1)
  assert.equal(created.NodeID, node.id)
  assert.equal(created.ListenPort, 1003)
  created.Enabled = false
  await assert.rejects(wizardLanding(node, 'run', active), /变更/)
  assert.equal(calls, 1)
})
