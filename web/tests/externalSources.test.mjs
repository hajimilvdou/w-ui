import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { clearSwrCache, fetchSwr, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import {
  cachedExternalSources, changeExternalSource, createExternalSource, externalInput, externalPreview,
  externalSummaryURL, formatExternalSyncNotice, loadExternalSources, syncExternalSource,
} from '../src/admin/pages/nodes/externalSources.ts'

afterEach(() => clearSwrCache())

const input = externalInput('  socks5://example.invalid\n', ' A，B,, C ')
const draft = { name: 'sample', source_type: 'manual_uri', ...input }
const catalog = './api/plans/catalog'

test('编辑和切换来源后，即使旧预览仍返回结果或报错也不会覆盖新预览', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', (url, init) => {
    assert.equal(url, './api/external-subs/parse-preview?summary=1')
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), { raw: '  socks5://example.invalid\n', tags: ['A', 'B', 'C'] })
    const pending = Promise.withResolvers()
    requests.push({ ...pending, signal: init.signal })
    return pending.promise
  })
  const preview = externalPreview()
  const first = preview.run(input)
  const second = preview.run(input)
  assert.equal(requests[0].signal.aborted, true)
  requests[0].reject(new Error('过期错误'))
  assert.equal(await first, undefined)
  preview.cancel()
  assert.equal(requests[1].signal.aborted, true)
  const third = preview.run(input)
  requests[2].resolve(Response.json({ count: 0 }))
  assert.equal(await third, 0)
  requests[1].resolve(Response.json({ count: 9 }))
  assert.equal(await second, undefined)
  const invalid = preview.run(input)
  requests[3].resolve(Response.json({ count: -1 }))
  await assert.rejects(invalid, /预览结果无效/)
})

test('摘要区分零节点与旧数据异常，无效列表不会留在缓存中', async t => {
  const row = { ID: 1, Name: 'demo', SourceType: 'manual_uri', ParsedCount: 0 }
  let rows = [row, { ...row, ID: 2, ParsedCount: null }]
  t.mock.method(globalThis, 'fetch', async () => Response.json(rows))
  assert.deepEqual(await loadExternalSources(), rows)
  assert.deepEqual(cachedExternalSources(), rows)
  rows = [{ ...row, ParsedCount: -1 }]
  await assert.rejects(loadExternalSources(), /列表格式无效/)
  assert.equal(readSwrCache(externalSummaryURL), undefined)
})

test('导入使用摘要回执，旧的预加载不能重新写入缓存', async t => {
  const pending = Promise.withResolvers()
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/external-subs?summary=1')
    if (!init.method) return pending.promise
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), draft)
    return Response.json({ external_sub: { ID: 1 }, parsed_count: 3 })
  })
  const old = fetchSwr(externalSummaryURL)
  writeSwrCache(catalog, { nodes: [] })
  assert.equal(await createExternalSource(draft), 3)
  assert.equal(readSwrCache(catalog), undefined)
  pending.resolve(Response.json([]))
  await assert.rejects(old, { name: 'AbortError' })
  assert.equal(readSwrCache(externalSummaryURL), undefined)
})

test('导入、同步和删除核对回执，操作失败时保留已有列表', async t => {
  let reply
  const fetch = t.mock.method(globalThis, 'fetch', async () => reply)
  reply = Response.json({ parsed_count: 1 })
  await assert.rejects(createExternalSource(draft), /编号/)
  reply = Response.json({ external_sub: { ID: 1 }, parsed_count: 0 })
  await assert.rejects(createExternalSource(draft), /节点数量/)
  writeSwrCache(externalSummaryURL, [{ ID: 1 }])
  writeSwrCache(catalog, { nodes: [{ key: 'ext:1:0' }] })
  reply = Response.json({ error: '原数据未变更' }, { status: 502 })
  await assert.rejects(changeExternalSource(1, 'sync'), /原数据未变更/)
  assert.equal(readSwrCache(externalSummaryURL).length, 1)
  assert.equal(readSwrCache(catalog).nodes.length, 1)
  reply = Response.json({ ok: true, parsed_count: 2 })
  assert.equal(await changeExternalSource(1, 'sync'), 2)
  reply = Response.json({ ok: true, parsed_count: 1, invalidated_refs: 2 })
  const syncRes = await syncExternalSource(1)
  assert.deepEqual(syncRes, { parsedCount: 1, invalidatedRefs: 2 })
  assert.match(formatExternalSyncNotice(syncRes), /有 2 个旧节点标识失效，请核对手选套餐/)
  assert.equal(formatExternalSyncNotice({ parsedCount: 3, invalidatedRefs: 0 }), '同步成功，当前 3 个节点')
  assert.equal(readSwrCache(catalog), undefined)
  assert.equal(readSwrCache(externalSummaryURL), undefined)
  assert.equal(fetch.mock.calls.at(-1).arguments[0], './api/external-subs/1/sync')
  reply = Response.json({ ok: false })
  await assert.rejects(changeExternalSource(1, 'delete'), /操作确认/)
  reply = Response.json({ ok: true })
  writeSwrCache(catalog, { nodes: [] })
  assert.equal(await changeExternalSource(1, 'delete'), null)
  assert.equal(readSwrCache(catalog), undefined)
  assert.equal(fetch.mock.calls.at(-1).arguments[1].method, 'DELETE')
})
