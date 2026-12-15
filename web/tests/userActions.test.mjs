import assert from 'node:assert/strict'
import test from 'node:test'
import { prepareUserAction, userSelection } from '../src/admin/pages/userActions.ts'

const active = { id: 1, username: 'A', enabled: true, expire_at: '2030-01-01T00:00:00.123456789Z' }
const permanent = { id: 2, username: 'B', enabled: false, expire_at: null }
const members = [active, permanent]

test('单人清零固定确认时的周期，冲突时不重试，缺少成功标志时提示核对', async t => {
  const input = { action: 'reset_traffic' }
  assert.throws(() => prepareUserAction(input, members), /选择无效/)
  assert.throws(() => prepareUserAction(input, [active]), /流量周期/)
  const version = 'a'.repeat(64)
  const member = { ...permanent, quota_reset_version: version }
  const request = prepareUserAction(input, [member])
  assert.equal(request.prompt.danger, true)
  assert.match(request.prompt.message, /「B」.*不会启用/)
  member.quota_reset_version = 'b'.repeat(64)
  let reply = Response.json({ error: '流量周期已变化' }, { status: 412 })
  const fetch = t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/users/2/reset-traffic')
    assert.equal(init.method, 'POST')
    assert.equal(init.headers['If-Match'], JSON.stringify(version))
    assert.equal(init.body, undefined)
    return reply
  })
  await assert.rejects(request.submit(), /流量周期已变化/)
  assert.equal(fetch.mock.callCount(), 1)
  reply = Response.json({})
  await assert.rejects(request.submit(), /未能确认/)
  reply = Response.json({ ok: true })
  await request.submit()
})

test('跨搜索操作标清不可见人数，筛选范围可单独保留', () => {
  const selection = userSelection(members, [active], new Set([1, 2, 3]))
  assert.equal(selection.hidden, 1)
  assert.deepEqual(selection.visible, [active])
  for (const input of [
    { action: 'set_plan', plan: { ID: 7, Name: 'Example' } },
    { action: 'renew_days', days: 30 }, { action: 'never_expire' },
    { action: 'enable' }, { action: 'disable' }, { action: 'delete' },
  ]) {
    const { prompt } = prepareUserAction(input, selection.selected, selection.hidden)
    assert.match(prompt.message, /1 人不在当前搜索结果/)
    assert.equal(prompt.danger, input.action === 'delete')
  }
  assert.equal(prepareUserAction({ action: 'renew_days', days: 30 }, selection.visible).prompt, null)
})

test('续期明确提示永久转限期与重新启用，保留时间精度且不发送用户资料', async t => {
  const input = { action: 'renew_days', days: 30 }
  const request = prepareUserAction(input, members)
  assert.match(request.prompt.message, /1 名永久用户.*30 天/)
  assert.match(request.prompt.message, /1 名已停用用户将重新启用/)
  input.days = 90
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/users/batch-action')
    assert.deepEqual(JSON.parse(init.body), {
      user_ids: [1, 2], action: 'renew_days', days: 30,
      expected_renewals: { 1: { enabled: true, expire_at: active.expire_at }, 2: { enabled: false, expire_at: null } },
    })
    return Response.json({ ok: true, affected: 2 })
  })
  await request.submit()
})

test('单人续期要求明确的到期时间，设为永久也会提示重新启用', async t => {
  const input = { action: 'renew_days', days: 90, single: true }
  assert.throws(() => prepareUserAction(input, members))
  assert.throws(() => prepareUserAction(input, [{ ...active, expire_at: undefined }]), /有效期/)
  assert.throws(() => prepareUserAction(input, [{ ...active, enabled: null }]), /启用状态/)
  const request = prepareUserAction(input, [permanent])
  assert.match(request.prompt.message, /永久用户/)
  assert.match(prepareUserAction({ action: 'never_expire' }, [permanent]).prompt.message, /重新启用/)
  let reply = { ok: true }
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/users/2/renew')
    assert.deepEqual(JSON.parse(init.body), { days: 90, expected_renewals: { 2: { enabled: false, expire_at: null } } })
    return Response.json(reply)
  })
  await assert.rejects(request.submit(), /未能确认/)
  reply = { ok: true, expire_at: active.expire_at }
  await request.submit()
})

test('空选择、重复用户和未确认的批量回包均不能视为成功', async t => {
  const input = { action: 'delete' }
  assert.throws(() => prepareUserAction(input, []))
  assert.throws(() => prepareUserAction(input, [active, active]))
  let reply
  t.mock.method(globalThis, 'fetch', async () => Response.json(reply))
  for (reply of [null, { ok: true }, { ok: false, affected: 2 }, { ok: true, affected: 1 }]) {
    await assert.rejects(prepareUserAction(input, members).submit(), /未能确认/)
  }
})

test('重置链接仅处理当前用户，确认旧二维码失效，不带流量版本或批量参数', async t => {
  const input = { action: 'reset_link' }
  assert.throws(() => prepareUserAction(input, members), /选择无效/)
  const request = prepareUserAction(input, [active])
  assert.equal(request.prompt.danger, true)
  assert.match(request.prompt.message, /「A」.*二维码.*失效/)
  let result = {}
  const fetch = t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, './api/users/1/reset-token')
    assert.equal(init.method, 'POST')
    assert.equal(init.body, undefined)
    assert.equal(init.headers['If-Match'], undefined)
    return Response.json(result)
  })
  await assert.rejects(request.submit(), /未能确认/)
  assert.equal(fetch.mock.callCount(), 1)
  result = { ok: true }
  await request.submit()
})
