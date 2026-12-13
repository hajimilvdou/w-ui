import test from 'node:test'
import assert from 'node:assert/strict'
import { SkinWriter, skinsURL } from '../src/admin/pages/settings/skinChanges.ts'

const original = {
  active_skin_id: 'one',
  skins: [{ ID: 'one', Active: true }, { ID: 'two', Active: false }],
}
const builtin = { kind: 'builtin', theme: 'polar-glass', expected: 'one' }
const confirmed = { ok: true, active_skin_id: '', probe_builtin_theme: 'polar-glass' }

test('切换内置主题只发一次请求，并携带确认时的自定义皮肤编号', async () => {
  const calls = []
  const saved = await new SkinWriter().save(async (url, init) => {
    calls.push([url, init.method, JSON.parse(init.body)])
    return confirmed
  }, () => original, builtin)
  assert.deepEqual(calls, [[skinsURL + '/builtin', 'POST', { theme: 'polar-glass', expected_active_skin_id: 'one' }]])
  assert.deepEqual(saved.fields, { active_probe_skin: '', probe_builtin_theme: 'polar-glass' })
  assert.equal(saved.list.active_skin_id, '')
  assert.ok(saved.list.skins.every(sk => !sk.Active))
  assert.equal(original.skins[0].Active, true)
})

test('请求失败和错误回执不会发布成功状态，可以重试', async () => {
  const writer = new SkinWriter()
  const read = () => original
  await assert.rejects(writer.save(async () => { throw new Error('冲突') }, read, builtin), /冲突/)
  for (const reply of [{}, { ...confirmed, active_skin_id: 'one' }, { ...confirmed, probe_builtin_theme: 'classic' }]) {
    await assert.rejects(writer.save(async () => reply, read, builtin), /保存确认/)
  }
  assert.equal(original.active_skin_id, 'one')
  assert.equal((await writer.save(async () => confirmed, read, builtin)).list.active_skin_id, '')
})

test('正在保存面板日夜模式时禁止重复写入，确认前不应用本地设置', async () => {
  const writer = new SkinWriter()
  const read = () => original
  const fields = { panel_builtin_night: 'true' }
  const change = { kind: 'settings', fields }
  const { promise, resolve } = Promise.withResolvers()
  const applied = []
  const pending = writer.save(async (url, init) => {
    assert.equal(url, './api/settings')
    assert.equal(init.method, 'PUT')
    assert.deepEqual(JSON.parse(init.body), fields)
    return promise
  }, read, change).then(result => applied.push(result.fields))
  assert.equal(await writer.save(assert.fail, read, builtin), null)
  assert.deepEqual(applied, [])
  resolve({ ok: true })
  await pending
  assert.deepEqual(applied, [fields])
  await assert.rejects(writer.save(async () => ({ ok: false }), read, change), /保存确认/)
})

test('启用、上传、删除后保持唯一的启用标记，并保留请求期间刷新的列表', async () => {
  const writer = new SkinWriter()
  let list = original
  const read = () => list
  const change = { kind: 'activate', id: 'two' }
  await assert.rejects(writer.save(async () => ({ ok: true, active_skin_id: 'one' }), read, change), /保存确认/)
  const activated = await writer.save(async () => ({ ok: true, active_skin_id: 'two' }), read, change)
  assert.deepEqual(activated.list.skins.map(sk => sk.Active), [false, true])
  const body = new FormData()
  list = (await writer.save(async (url, init) => {
    assert.equal(init.body, body)
    list = activated.list
    return { ID: 'three', Active: false }
  }, read, { kind: 'upload', body })).list
  assert.equal(list.active_skin_id, 'two')
  for (const id of ['one', 'two']) {
    const result = await writer.save(async (url, init) => {
      assert.equal(url, skinsURL + '/' + id)
      assert.equal(init.method, 'DELETE')
      return { ok: true }
    }, read, { kind: 'delete', id })
    list = result.list
    assert.equal(result.fields.active_probe_skin, id === 'one' ? 'two' : '')
  }
  assert.deepEqual(list, { active_skin_id: '', skins: [{ ID: 'three', Active: false }] })
})

test('删除时其他管理员已切换皮肤，采用服务端确认的启用状态', async () => {
  const reply = { ok: true, active_skin_id: 'two' }
  const saved = await new SkinWriter().save(async () => reply, () => original, { kind: 'delete', id: 'one' })
  assert.equal(saved.fields.active_probe_skin, 'two')
  assert.deepEqual(saved.list.skins, [{ ID: 'two', Active: true }])
})
