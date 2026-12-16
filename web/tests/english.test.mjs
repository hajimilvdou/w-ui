import assert from 'node:assert/strict'
import { after, test } from 'node:test'

// --- 在本测试进程内模拟切到英文后重新进入页面。 ---
const storage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => 'en' } })
globalThis.document = { documentElement: { dataset: { panel: 'user' } } }
after(() => {
  delete globalThis.document
  if (storage) Object.defineProperty(globalThis, 'localStorage', storage)
  else delete globalThis.localStorage
})

const { portalAlert } = await import('../src/user/portalStatus.ts')
const { serverMessage } = await import('../src/shared/serverMessages.ts')

test('用户提醒随语言切换，保留到期日、剩余天数、流量比例及对应的处理建议', () => {
  const message = (code, fields = {}, profile = {}) => {
    const result = portalAlert({ code, title: '提醒', message: '详情', ...fields }, profile)
    assert.doesNotMatch(result.title + result.message, /[\p{Script=Han}]|undefined/gu)
    return result.message
  }
  assert.match(message('sub_disabled'), /administrator/)
  assert.match(message('sub_unavailable', { https_required: true }), /HTTPS/)
  assert.match(message('sub_unavailable', { https_required: false }), /paused/)
  assert.match(message('expired'), /contact/i)
  assert.match(message('expired', {}, { auto_renew: true }), /pending/)
  const info = { days_left: 1, expires_on: '2027-01-02' }
  assert.match(message('expiring_soon', info), /1 day left.*2027-01-02 UTC.*administrator/)
  assert.match(message('expiring_soon', { ...info, days_left: 2 }, { auto_renew: true }), /2 days left.*Automatic/)
  assert.match(message('quota_exceeded', {}, { monthly_reset_enabled: true }), /next reset/)
  assert.match(message('quota_exceeded', {}, { monthly_reset_enabled: false }), /does not reset/)
  assert.match(message('quota_warning', { pct: 94 }), /94%/)
})

test('告警、诊断和订阅兼容性只翻译系统说明，保留含空格的原始名称', () => {
  assert.equal(serverMessage('服务器配额已耗尽'), 'Server quota exhausted')
  assert.equal(serverMessage('Lab 上海 离线，请检查 Agent'), 'Lab 上海 is offline. Check the Agent')
  assert.equal(serverMessage('A · 香港 · 前置线路不可用'), 'A · 香港 · Upstream route unavailable')
  assert.equal(serverMessage('自定义诊断'), '自定义诊断')
})

test('英文向导可识别中文版生成的任务标签，不重复创建落地节点', async t => {
  const { wizardLanding } = await import('../src/admin/pages/drool/wizardChains.ts')
  const row = { ID: 3, NodeID: 2, Name: 'demo', Protocol: 'trojan', ListenPort: 1002,
    Tag: 'landing-run', TagsJSON: JSON.stringify(['链式落地', 'landing-run']), Enabled: true }
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    assert.equal(path, './api/inbounds?summary=1&node_id=2')
    assert.equal(init.method, undefined)
    return Response.json([row])
  })
  assert.deepEqual(await wizardLanding({ id: 2 }, 'run', () => true), { LandingInboundID: 3, HideLandingNode: true })
})
