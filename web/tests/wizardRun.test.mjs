import test from 'node:test'
import assert from 'node:assert/strict'
import { confirmedUsers, createdID, wizardDistribution, wizardQuota, wizardRun } from '../src/admin/pages/drool/wizardRun.ts'

test('节点配额关闭时不提交，启用时拒绝零额度、空值、溢出及非法重置日', () => {
  assert.equal(wizardQuota(false, '', ''), null)
  assert.deepEqual(wizardQuota(true, '0.25', '28'), { monthly_quota_bytes: 268435456, quota_reset_day: 28 })
  for (const gb of ['', '0', '-1', '1e-20', '8388608', 'NaN']) assert.throws(() => wizardQuota(true, gb, '1'))
  for (const day of ['', '0', '29', '1.2']) assert.throws(() => wizardQuota(true, '2', day))
})

test('套餐只有明确输入零才不限，人数不截断，单人模式忽略批量输入', () => {
  assert.deepEqual(wizardDistribution('0', '0', false, ''), {
    users: 1, fields: { TrafficLimitBytes: 0, SpeedLimitKbps: 0 },
  })
  assert.deepEqual(wizardDistribution('0.125', '0.256', true, '50'), {
    users: 50, fields: { TrafficLimitBytes: 134217728, SpeedLimitKbps: 256 },
  })
  for (const invalid of ['', '-1', '1e-20', '1e100']) {
    assert.throws(() => wizardDistribution(invalid, '1', false, '1'))
    assert.throws(() => wizardDistribution('1', invalid, false, '1'))
  }
  for (const count of ['', '0', '1.5', '51']) assert.throws(() => wizardDistribution('1', '0', true, count))
})

test('拒绝错误编号和不完整、重复或错配的批量回执', () => {
  for (const ID of [0, -1, 1.1, undefined]) assert.throws(() => createdID({ ID }, '套餐'))
  assert.equal(createdID({ ID: 3 }, '套餐'), 3)
  const entry = id => ({
    id, username: String(id), password: String(id), sub_token: String(id), sub_url: String(id),
    clash_url: String(id), surge_url: String(id), singbox_url: String(id), base64_url: String(id), user_portal_url: String(id),
  })
  const reply = { plan_id: 3, count: 2, users: [entry(1), entry(2)] }
  for (const bad of [null, {}, { ...reply, plan_id: 1 }, { ...reply, count: 3 }, { ...reply, users: [] },
    { ...reply, users: [entry(1), entry(1)] }, { ...reply, users: [entry(1), { id: 2 }] }]) {
    assert.throws(() => confirmedUsers(bad, 3, 2), /回执/)
  }
  assert.equal(confirmedUsers(reply, 3, 2), reply.users)
})

const steps = ['quota', 'create', 'users', 'verify'].map(id => ({ id, label: id, status: 'pending' }))

test('失败从原步骤继续，重复点击、已成功步骤和已完成任务不会再次提交', async () => {
  const calls = []
  const updates = []
  const pending = Promise.withResolvers()
  let fail = true
  const resume = wizardRun(steps, async step => {
    calls.push(step.id)
    if (step.id === 'quota') await pending.promise
    if (step.id === 'verify' && fail) throw new Error('校验失败')
    return step.id
  }, current => updates.push(current))
  const first = resume()
  assert.equal(await resume(), undefined)
  assert.deepEqual(calls, ['quota'])
  pending.resolve()
  const failed = await first
  assert.equal(failed.id, 'verify')
  assert.equal(failed.error, '校验失败')
  assert.deepEqual(updates.at(-1).map(step => step.status), ['done', 'done', 'done', 'error'])
  fail = false
  assert.equal(await resume(), null)
  assert.equal(await resume(), undefined)
  assert.deepEqual(calls, ['quota', 'create', 'users', 'verify', 'verify'])
  assert.equal(updates[0][0].status, 'running')
  assert.ok(updates.at(-1).every(step => step.status === 'done' && !step.error))
  assert.ok(steps.every(step => step.status === 'pending'))
})

test('配额写入失败立即停止，重试通过后才允许创建其他资源', async () => {
  const calls = []
  const resume = wizardRun(steps, async step => {
    calls.push(step.id)
    if (calls.length === 1) throw new Error('未收到配额确认')
    return step.id
  }, () => {})
  assert.equal((await resume()).id, 'quota')
  assert.deepEqual(calls, ['quota'])
  assert.equal(await resume(), null)
  assert.deepEqual(calls, ['quota', 'quota', 'create', 'users', 'verify'])
})
