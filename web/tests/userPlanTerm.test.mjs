import assert from 'node:assert/strict'
import test from 'node:test'
import { previewPlanTerm, termTime, unchangedTerm } from '../src/admin/pages/userPlanTerm.ts'
import { prepareUserAction, renewalSnapshot } from '../src/admin/pages/userActions.ts'

const now = Date.parse('2030-01-01T00:00:00Z')
const day = 86400000
const user = {
  id: 9, username: 'sample', enabled: true, plan_id: 1, expire_at: '2030-01-11T00:00:00.123456789Z',
  plan_expiries: { 2: null, 3: '2030-02-01T00:00:00Z', 4: '2029-12-31T00:00:00Z' },
}
const preview = (id, changes = {}, days = 7) => previewPlanTerm(user, { ID: id, DefaultExpireDays: days }, { ...unchangedTerm, ...changes }, now)

test('区分当前套餐、已切出的永久及限时套餐和首次绑定', () => {
  assert.equal(preview(1).result, Date.parse(user.expire_at))
  assert.equal(preview(2).result, null)
  assert.equal(preview(3).result, Date.parse(user.plan_expiries[3]))
  assert.equal(preview(4).result, now - day)
  assert.equal(preview(5).result, now + 7 * day)
  assert.equal(preview(5, {}, 0).result, null)
  assert.equal(preview(5).term, undefined)
})

test('不指定日期时按到期日顺延，过期或永久从当前时刻起算', () => {
  for (const id of [1, 2, 3, 4, 5]) {
    const p = preview(id, { days: '90' })
    assert.equal(p.result, Math.max(p.expiry ?? now, now) + 90 * day)
    assert.equal(p.term.days, 90)
  }
  assert.deepEqual(preview(1, { permanent: true }).term, { permanent: true })
})

test('指定未来起算日取本地零点，跨闰日按 24 小时计算且不叠加原期限', () => {
  const p = preview(1, { start: '2040-02-01', days: '30' })
  const start = new Date(2040, 1, 1)
  assert.deepEqual(p.term, { days: 30, start_at: start.toISOString() })
  assert.equal(p.result, start.getTime() + 30 * day)
  assert.equal(termTime(start.getTime()), '2040-02-01 00:00')
})

test('缺少天数、过去的到期时刻、非整数和超限日期不能提交', () => {
  for (const fields of [{ start: '2040-01-01' }, { start: '2029-01-01', days: '1' },
    { days: '-1' }, { days: '1.5' }, { days: '36501' }, { start: '9999-12-31', days: '365' }]) {
    const p = preview(1, fields)
    assert.ok(p.error)
    assert.equal(p.term, undefined)
  }
})

test('单人、批量续期与切换套餐都携带原套餐编号和完整时间精度', async t => {
  const expected = { 9: { enabled: true, expire_at: user.expire_at, plan_id: 1 } }
  assert.deepEqual(renewalSnapshot([user]), expected)
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    const body = JSON.parse(init.body)
    assert.deepEqual(body.expected_renewals, expected)
    assert.equal(body.expected_default_expire_days, body.action === 'set_plan' ? 0 : undefined)
    return Response.json({ ok: true, affected: 1, expire_at: user.expire_at })
  })
  for (const input of [{ action: 'renew_days', single: true, days: 30 }, { action: 'never_expire' },
    { action: 'set_plan', plan: { ID: 2, Name: 'B', DefaultExpireDays: 0 } }]) {
    await prepareUserAction(input, [user]).submit()
  }
})
