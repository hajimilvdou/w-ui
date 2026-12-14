import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { clearSwrCache, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import { confirmedUsers, createWizardUsers } from '../src/admin/pages/drool/wizardUsers.ts'
import { wizardRun } from '../src/admin/pages/drool/wizardRun.ts'

const origin = ['https:', '', 'example.invalid:443'].join('/')
const request = { plan_id: 3, count: 2, prefix: '朋友.2', expire_days: 0, exact_single: false, remark: '' }
const list = './api/users'
afterEach(() => clearSwrCache())

function entry(id) {
  const sub_token = id.toString(16).padStart(32, '0')
  const sub_url = origin + '/s/' + sub_token
  return {
    id, username: request.prefix + String(id).padStart(2, '0'), password: String(id),
    sub_token, sub_url, clash_url: sub_url + '?t=clash', surge_url: sub_url + '?t=surge',
    singbox_url: sub_url + '?t=singbox', base64_url: sub_url + '?t=base64',
    user_portal_url: origin + '/portal', expire_at: null,
  }
}

const first = entry(1)
const second = entry(2)
const batch = (...users) => ({ plan_id: request.plan_id, count: users.length, users })
const reply = batch(first, second)

test('保留同名顺延、三位编号、乱序和单人精确账号', () => {
  const reversed = batch(entry(101), entry(4))
  assert.equal(confirmedUsers(reversed, request), reversed.users)
  const solo = { ...request, count: 1, exact_single: true }
  const exact = batch({ ...first, username: request.prefix })
  assert.deepEqual(confirmedUsers(exact, solo), exact.users)
  assert.deepEqual(confirmedUsers(batch(first), solo), [first])
  assert.throws(() => confirmedUsers(exact, { ...solo, exact_single: false }), /回执/)
})

test('拒绝套餐、人数、重复身份、账号前缀和有效期不一致的回执', () => {
  for (const bad of [null, {}, { ...reply, plan_id: 1 }, { ...reply, count: 3 }, { ...reply, users: [] },
    batch(first, null), batch(first, { id: 2 }), batch(first, first)]) {
    assert.throws(() => confirmedUsers(bad, request), /回执/)
  }
  const expiry = new Date(2030, 0, 1).toISOString()
  for (const patch of [{ id: first.id }, { id: 0 }, { username: first.username }, { username: 'other01' },
    ...['00', '1', '001', '01x'].map(suffix => ({ username: request.prefix + suffix })),
    { password: '' }, { expire_at: expiry }, { expire_at: undefined },
    { ...first, id: second.id, username: second.username }]) {
    assert.throws(() => confirmedUsers(batch(first, { ...second, ...patch }), request), /回执/)
  }
  const limited = { ...request, expire_days: 30 }
  const dated = batch(...reply.users.map(user => ({ ...user, expire_at: expiry })))
  assert.deepEqual(confirmedUsers(dated, limited), dated.users)
  assert.throws(() => confirmedUsers(reply, limited), /回执/)
})

test('任何一行错用其他账号的订阅或门户都停止交付，报错不包含原始链接', () => {
  const patches = ['sub_token', 'sub_url', 'clash_url', 'surge_url', 'singbox_url', 'base64_url']
    .map(key => ({ [key]: first[key] }))
  patches.push({ surge_url: second.base64_url }, { user_portal_url: origin + '/other' }, { sub_token: null })
  for (const patch of patches) {
    assert.throws(() => confirmedUsers(batch(first, { ...second, ...patch }), request), err =>
      /回执/.test(err.message) && !err.message.includes(first.sub_token) && !err.message.includes(second.sub_token))
  }
  for (const portal of ['', 'invalid', origin, origin + '/', origin.replace('example', 'other') + '/portal']) {
    const bad = batch(...reply.users.map(user => ({ ...user, user_portal_url: portal })))
    assert.throws(() => confirmedUsers(bad, request), /回执/)
  }
})

test('开户回执错配和中断时不进入校验，重试仍要求空套餐并清除旧用户列表', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    assert.equal(path, list + '/batch')
    assert.equal(init.method, 'POST')
    requests.push(JSON.parse(init.body))
    if (requests.length === 1) return Response.json(batch(first, { ...second, clash_url: first.clash_url }))
    if (requests.length === 2) throw new Error(first.sub_url)
    return Response.json(reply)
  })
  let delivered
  let verified = 0
  const run = wizardRun([{ id: 'users' }, { id: 'verify' }], async step => {
    if (step.id === 'users') delivered = await createWizardUsers(request)
    else verified++
    return 'ok'
  }, () => {})
  for (let attempt = 0; attempt < 2; attempt++) {
    writeSwrCache(list, [])
    const failure = await run()
    assert.equal(failure.id, 'users')
    assert.match(failure.error, /用户管理/)
    assert.ok(!failure.error.includes(first.sub_url))
    assert.equal(readSwrCache(list), undefined)
    assert.equal(delivered, undefined)
    assert.equal(verified, 0)
  }
  writeSwrCache(list, [])
  assert.equal(await run(), null)
  assert.equal(readSwrCache(list), undefined)
  assert.deepEqual(delivered, reply.users)
  assert.equal(verified, 1)
  assert.equal(requests.length, 3)
  for (const data of requests) assert.deepEqual(data, { ...request, require_empty_plan: true, never_expire: true })
})

test('限时套餐重试遇到已开户冲突时保留服务端提示，不自动追加用户', async t => {
  const conflict = '此套餐已有用户，已停止重复开户'
  const send = t.mock.method(globalThis, 'fetch', async () => Response.json({ error: conflict }, { status: 409 }))
  const limited = { ...request, expire_days: 30 }
  writeSwrCache(list, [])
  await assert.rejects(createWizardUsers(limited), { status: 409, message: conflict })
  assert.equal(send.mock.callCount(), 1)
  assert.deepEqual(JSON.parse(send.mock.calls[0].arguments[1].body), {
    ...limited, require_empty_plan: true, never_expire: false,
  })
  assert.equal(readSwrCache(list), undefined)
})
