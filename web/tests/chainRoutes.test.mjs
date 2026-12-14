import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { clearSwrCache, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import { cachedChains, chainSummaryURL, changeChainRoute, createChainRoute, loadChains } from '../src/admin/pages/chainRoutes.ts'

const catalog = './api/plans/catalog'
const row = { ID: 1, Name: 'demo', Enabled: true, HasAuth: false }
afterEach(() => clearSwrCache())

test('链路列表只用摘要，错误响应不能伪装成空列表', async t => {
  let payload = [row]
  t.mock.method(globalThis, 'fetch', async url => {
    assert.equal(url, './api/chains?summary=1')
    return Response.json(payload)
  })
  assert.deepEqual(await loadChains(), [row])
  assert.deepEqual(cachedChains(), [row])
  payload = [{ ID: 1, Name: 'bad', Enabled: true }]
  await assert.rejects(loadChains(), /列表格式无效/)
  assert.equal(readSwrCache(chainSummaryURL), undefined)
  payload = []
  assert.deepEqual(await loadChains(), [])
})

test('创建回执只需要编号，创建前的旧请求不能覆盖新目录', async t => {
  const pending = Promise.withResolvers()
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, chainSummaryURL)
    if (!init.method) return pending.promise
    assert.equal(init.method, 'POST')
    return Response.json({ ID: 8 })
  })
  writeSwrCache(catalog, {})
  const old = loadChains()
  assert.equal(await createChainRoute({ Name: 'demo' }), 8)
  pending.resolve(Response.json([row]))
  await assert.rejects(old, { name: 'AbortError' })
  assert.equal(readSwrCache(chainSummaryURL), undefined)
  assert.equal(readSwrCache(catalog), undefined)
})

test('暂停、启用与删除核对回执，写入失败保留已有缓存', async t => {
  let response
  const fetch = t.mock.method(globalThis, 'fetch', async () => response)
  response = Response.json({})
  await assert.rejects(createChainRoute({}), /编号/)
  writeSwrCache(chainSummaryURL, [row])
  response = Response.json({ error: '链路冲突' }, { status: 400 })
  await assert.rejects(changeChainRoute(1, true), /链路冲突/)
  assert.deepEqual(cachedChains(), [row])
  response = Response.json({ ok: false })
  await assert.rejects(changeChainRoute(1, null), /操作确认/)
  for (const enabled of [false, true, null]) {
    writeSwrCache(catalog, {})
    writeSwrCache(chainSummaryURL, [row])
    response = Response.json({ ok: true })
    await changeChainRoute(1, enabled)
    const [url, init] = fetch.mock.calls.at(-1).arguments
    assert.equal(url, './api/chains/1')
    assert.equal(init.method, enabled === null ? 'DELETE' : 'PUT')
    if (enabled !== null) assert.deepEqual(JSON.parse(init.body), { enabled })
    assert.equal(readSwrCache(catalog), undefined)
    assert.equal(readSwrCache(chainSummaryURL), undefined)
  }
})
