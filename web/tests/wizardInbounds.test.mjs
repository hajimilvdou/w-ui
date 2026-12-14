import assert from 'node:assert/strict'
import { afterEach, test } from 'node:test'
import { clearSwrCache, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import { wizardInboundStep } from '../src/admin/pages/drool/wizardInbounds.ts'
import { wizardRun } from '../src/admin/pages/drool/wizardRun.ts'

const url = './api/inbounds?summary=1'
const active = () => true
afterEach(() => clearSwrCache())

function fixture(t, onWrite, mounted = active) {
  const rows = []
  const calls = []
  const built = []
  const plan = ['trojan', 'http', 'ss'].map((protocol, index) => ({
    protocol, port: 1001 + index,
    build: async () => {
      built.push(protocol)
      return { Name: protocol.toUpperCase() }
    },
  }))
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (!init.method) {
      assert.equal(path, url + '&node_id=1')
      calls.push('read')
      return Response.json([...rows].reverse())
    }
    assert.equal(path, url)
    assert.equal(init.method, 'POST')
    const input = JSON.parse(init.body)
    const row = { ...input, ID: rows.length + 1 }
    calls.push(row.Protocol)
    assert.equal(row.NodeID, 1)
    assert.equal(row.Tag, 'run-' + row.Protocol)
    assert.equal(row.Enabled, true)
    assert.ok(JSON.parse(row.TagsJSON).includes('run'))
    return onWrite(row, rows)
  })
  return { rows, calls, built, resume: wizardInboundStep(1, 'run', plan, mounted) }
}

test('中间入口丢失回执，重试只补缺失项，按选择顺序交给下一步', async t => {
  const f = fixture(t, (row, rows) => {
    rows.push(row)
    if (row.ID === 2) throw new Error('回执丢失')
    return Response.json(row)
  })
  const catalog = './api/plans/catalog'
  writeSwrCache(catalog, {})
  writeSwrCache('./api/inbounds', [])
  let result, chains = 0
  const run = wizardRun([{ id: 'entries' }, { id: 'chain' }], async st => {
    if (st.id === 'entries') result = await f.resume()
    else chains++
    return 'ok'
  }, () => {})
  assert.equal((await run()).id, 'entries')
  assert.equal(chains, 0)
  assert.equal(readSwrCache(catalog), undefined)
  assert.equal(readSwrCache('./api/inbounds'), undefined)
  assert.equal(await run(), null)
  assert.equal(chains, 1)
  assert.deepEqual(f.calls, ['trojan', 'http', 'read', 'ss'])
  assert.deepEqual(f.built, ['trojan', 'http', 'ss'])
  assert.deepEqual(result.map(row => row.ID), [1, 2, 3])
})

test('未写入时只重试失败入口，不按同名或同端口误认其他任务', async t => {
  let fail = true
  const f = fixture(t, (row, rows) => {
    if (row.ID === 2 && fail) throw new Error('未保存')
    rows.push(row)
    return Response.json(row)
  })
  await assert.rejects(f.resume(), /未保存/)
  fail = false
  f.rows.push({ ...f.rows[0], ID: 2, Name: 'HTTP', Protocol: 'http', Tag: 'other-http', TagsJSON: '[]', ListenPort: 1002 })
  const result = await f.resume()
  assert.deepEqual(f.calls, ['trojan', 'http', 'read', 'http', 'ss'])
  assert.deepEqual(result.map(row => row.ID), [1, 3, 4])
})

test('已确认入口被删除、替换、停用或返回不完整摘要时不继续创建', async t => {
  const f = fixture(t, (row, rows) => {
    if (row.ID === 2) throw new Error('暂停')
    rows.push(row)
    return Response.json(row)
  })
  await assert.rejects(f.resume(), /暂停/)
  const [original] = f.rows
  for (const patch of [{ ID: 9 }, { Enabled: false }, { NodeID: 2 }, { ListenPort: 8080 }, { Protocol: 'ss' },
    { Tag: 'changed' }, { TagsJSON: '[]' }, { Name: null }]) {
    f.rows[0] = { ...original, ...patch }
    await assert.rejects(f.resume(), /发生变化|不一致|列表无效/)
  }
  f.rows.length = 0
  await assert.rejects(f.resume(), /发生变化/)
  assert.deepEqual(f.built, ['trojan', 'http'])
})

test('错误回执不能继续，重试核对真实保存结果', async t => {
  const f = fixture(t, (row, rows) => {
    rows.push(row)
    return Response.json(row.ID === 1 ? { ...row, Tag: 'other' } : row)
  })
  await assert.rejects(f.resume(), /标识/)
  assert.equal((await f.resume()).length, 3)
  assert.deepEqual(f.calls, ['trojan', 'read', 'http', 'ss'])
})

test('准备入站期间离开向导，不发送写入请求', async t => {
  let mounted = true
  const f = fixture(t, () => assert.fail('不应创建入口'), () => mounted)
  const pending = f.resume()
  mounted = false
  await assert.rejects(pending, /已离开/)
  assert.deepEqual(f.calls, [])
})
