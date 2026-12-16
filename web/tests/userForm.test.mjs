import assert from 'node:assert/strict'
import test from 'node:test'
import { createUser, enrollmentExpiry, saveUserEdit, userPassword } from '../src/admin/pages/userForm.ts'

const plan = { ID: 3, DefaultExpireDays: 7 }

test('开户留空或填零时预览和提交使用同一套餐，永久套餐不会变成 30 天', () => {
  for (const days of [0, 7, 90]) {
    for (const text of ['', '0', ' 0 ']) {
      assert.deepEqual(enrollmentExpiry({ ...plan, DefaultExpireDays: days }, text, false), {
        plan_id: 3, expire_days: 0, never_expire: false, expected_default_expire_days: days,
      })
    }
  }
})

test('指定天数和强制永久不依赖默认值，无效天数不能偷偷变成继承', () => {
  assert.deepEqual(enrollmentExpiry(plan, '90', false), { plan_id: 3, expire_days: 90, never_expire: false })
  assert.deepEqual(enrollmentExpiry(plan, '90', true), { plan_id: 3, expire_days: 0, never_expire: true })
  assert.throws(() => enrollmentExpiry(undefined, '7', false), /套餐/)
  for (const bad of ['-1', '0.5', '1e-400', 'NaN', '9007199254740993']) {
    assert.throws(() => enrollmentExpiry(plan, bad, false), /非负整数/)
  }
})

test('开户和编辑统一检查 UTF-8 长度，空值可用于自动生成或保留原值', () => {
  assert.equal(userPassword('  '), '')
  assert.throws(() => userPassword('a'.repeat(3)), /至少/)
  assert.equal(userPassword('测'.repeat(24)).length, 24)
  assert.throws(() => userPassword('测'.repeat(25)), /72 字节/)
})

test('开户核对提交的账号与套餐，只交付所需字段，回执异常时保留草稿', async t => {
  const draft = { username: ' member ', password: crypto.randomUUID(), nickname: '', remark: ' note ', portal_access: 5 }
  const expiry = enrollmentExpiry(plan, '', false)
  const user = { ID: 4, Username: 'member', PlanID: 3, ExpireAt: '2030-01-01T00:00:00Z' }
  const complete = { user, initial_password: draft.password, sub_url: 'example.invalid', sub_transport_allowed: false }
  let reply = complete
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/users')
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), { ...draft, username: 'member', remark: 'note', ...expiry })
    return Response.json(reply)
  })
  assert.deepEqual(await createUser(draft, expiry), {
    id: user.ID, username: 'member', password: draft.password, subUrl: complete.sub_url, subTransportAllowed: false, expireAt: user.ExpireAt,
  })
  for (reply of [null, {}, { ...complete, initial_password: '' }, { ...complete, sub_url: null },
    ...[{ ID: 0 }, { Username: 'other' }, { PlanID: 7 }, { ExpireAt: 'bad' }].map(fields => ({ ...complete, user: { ...user, ...fields } }))]) {
    await assert.rejects(createUser(draft, expiry), /核对用户列表/)
  }
  assert.equal(draft.username, ' member ')
})

test('无改动不发请求，清空个人额度和不限速照常提交，未确认不能显示成功', async t => {
  let ok = false
  const patch = { traffic_limit_override: null, speed_limit_override: 0, portal_access: 0 }
  const fetch = t.mock.method(globalThis, 'fetch', async (_, init) => {
    assert.equal(init.method, 'PUT')
    assert.deepEqual(JSON.parse(init.body), patch)
    return Response.json({ ok })
  })
  assert.equal(await saveUserEdit(2, { traffic_limit_override: undefined }), false)
  assert.equal(fetch.mock.callCount(), 0)
  await assert.rejects(saveUserEdit(2, patch), /确认/)
  ok = true
  assert.equal(await saveUserEdit(2, patch), true)
})
