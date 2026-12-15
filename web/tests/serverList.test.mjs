import assert from 'node:assert/strict'
import test, { afterEach } from 'node:test'
import { clearSwrCache, readSwrCache, writeSwrCache, fetchSwr } from '../src/shared/swrCache.ts'
import { cachedServers, createServer, enableLocalServer, loadServers, saveServerChange, serversURL } from '../src/admin/pages/servers/serverList.ts'
import { applyListMove } from '../src/admin/listOrder.ts'

const a = { id: 1, name: 'A', public_visible: true }
const b = { id: 2, name: 'B', public_visible: false }
const c = { id: 3, name: 'C', public_visible: false }
const initial = [a, b]
afterEach(() => clearSwrCache())

test('创建返回不完整时提示核对，完整回包也不写入列表缓存', async t => {
  const reply = { node: { ID: 3, Name: 'C', MonitorOnly: true }, install_command: 'example' }
  t.mock.method(globalThis, 'fetch', async () => Response.json(reply))
  await assert.rejects(createServer({ name: 'C' }), /避免重复创建/)
  writeSwrCache(serversURL, initial)
  reply.install_token = crypto.randomUUID()
  assert.deepEqual(await createServer({ name: 'C' }), reply)
  assert.equal(readSwrCache(serversURL), undefined)
})

test('公开状态写入后，迟到的读取和刷新失败都不能恢复旧值', async t => {
  writeSwrCache(serversURL, initial)
  const old = Promise.withResolvers()
  let offline = false
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (offline) throw new Error('offline')
    if (url === serversURL) return old.promise
    assert.equal(init.method, 'PUT')
    assert.deepEqual(JSON.parse(init.body), { public_visible: false })
    return Response.json({ ok: true })
  })
  const reading = loadServers()
  const update = await saveServerChange(a.id, { public_visible: false })
  old.resolve(Response.json(initial))
  assert.deepEqual(await reading, update(initial))
  offline = true
  await assert.rejects(loadServers(), /offline/)
  assert.deepEqual(cachedServers(), [{ ...a, public_visible: false }, b])
  assert.equal(a.public_visible, true)
})

test('删除确认后只移除目标节点，清理关联数据并取消旧读取', async t => {
  const inbound = './api/inbounds'
  const chains = './api/chains'
  writeSwrCache(serversURL, [a, b, c])
  writeSwrCache(inbound, [1])
  writeSwrCache(chains, [2])
  const old = Promise.withResolvers()
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (url === chains) return old.promise
    assert.equal(url, serversURL + '/1')
    assert.equal(init.method, 'DELETE')
    return Response.json({ ok: true })
  })
  const reading = fetchSwr(chains)
  const remove = await saveServerChange(a.id, null)
  assert.deepEqual(remove(initial), [b, c])
  old.resolve(Response.json([2]))
  await assert.rejects(reading, { name: 'AbortError' })
  assert.deepEqual(cachedServers(), [b, c])
  assert.equal(readSwrCache(chains), undefined)
  assert.equal(readSwrCache(inbound), undefined)
})

test('未收到明确确认时不修改缓存，合法空列表与异常响应分开处理', async t => {
  writeSwrCache(serversURL, initial)
  let reply = { ok: false }
  t.mock.method(globalThis, 'fetch', async () => Response.json(reply))
  await assert.rejects(saveServerChange(a.id, null), /确认/)
  assert.equal(cachedServers(), initial)
  for (reply of [null, {}, [null], [a, { ...b, id: 0 }]]) {
    await assert.rejects(loadServers(), /格式无效/)
    assert.equal(cachedServers(), undefined)
  }
  reply = []
  assert.deepEqual(await loadServers(), [])
})

test('缓存已清空时并发保存按页面最新数据更新，不重新填充旧缓存', async t => {
  t.mock.method(globalThis, 'fetch', async () => Response.json({ ok: true }))
  const remove = await saveServerChange(a.id, null)
  const edit = await saveServerChange(b.id, { name: 'edited' })
  assert.deepEqual(edit(remove(initial)), [{ ...b, name: 'edited' }])
  assert.equal(cachedServers(), undefined)
})

test('排序回包只调整尚未交换的两行，保留并发编辑和增删', () => {
  const move = rows => applyListMove(rows, a.id, b.id, row => row.id)
  const edited = { ...a, public_visible: false }
  assert.deepEqual(move([edited, b, c]), [b, edited, c])
  assert.deepEqual(move([b, edited]), [b, edited])
  assert.deepEqual(move([b, c]), [b, c])
  assert.deepEqual(move([edited]), [edited])
})

test('一键启用本机节点会校验回包并清理服务器列表缓存', async t => {
  writeSwrCache(serversURL, initial)
  let reply = { ok: false, node: { id: 9, name: 'no-1' } }
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, serversURL + '/local')
    assert.equal(init.method, 'POST')
    return Response.json(reply)
  })
  await assert.rejects(enableLocalServer(), /回包不完整/)
  assert.equal(readSwrCache(serversURL), undefined)

  writeSwrCache(serversURL, initial)
  reply = { ok: true, already_running: false, online: true, node: { id: 9, name: 'no-1', is_standalone: true, online: true } }
  assert.deepEqual(await enableLocalServer(), reply)
  assert.equal(readSwrCache(serversURL), undefined)
})
