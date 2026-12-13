import assert from 'node:assert/strict'
import test from 'node:test'
import {
  billingNumber, editedRates, editNodeBilling, nodeBillingDraft, nodeBillingFields, previewNodeValuationCNY, remainingNodeEdits,
} from '../src/admin/pages/nodeBilling.ts'

const node = {
  monthly_quota_bytes: 268435457, quota_reset_day: 15,
  traffic_offset_rx: -13, traffic_offset_tx: 27,
  billing_amount: 8, billing_auto_renew: true, billing_expire_at: '2035-01-02T13:45:00Z',
}
const initial = nodeBillingDraft(node)
const patch = changes => nodeBillingFields({ ...initial, ...changes }, initial)

test('两处表单都保留字节级额度与正负校正，只改价格不重写到期时间', () => {
  for (const allowTB of [true, false]) {
    for (const bytes of [1, 268435456, 268435457, 2 ** 40, Number.MAX_SAFE_INTEGER]) {
      const draft = nodeBillingDraft({ ...node, monthly_quota_bytes: bytes }, allowTB)
      const fields = nodeBillingFields(draft)
      assert.equal(fields.monthly_quota_bytes, bytes)
      assert.equal(fields.traffic_offset_rx, -13)
      assert.equal(fields.traffic_offset_tx, 27)
      assert.deepEqual(nodeBillingFields(draft, draft), {})
      assert.deepEqual(nodeBillingFields({ ...draft, amount: '12.5' }, draft), { billing_amount: 12.5 })
    }
  }
  const large = nodeBillingDraft({ ...node, monthly_quota_bytes: 2 ** 54 })
  assert.deepEqual(nodeBillingFields({ ...large, nic: '  test  ' }, large), { nic_interface: 'test' })
})

test('新增节点沿用默认值，切换单位和显式清零能单独保存', () => {
  const defaults = nodeBillingFields(nodeBillingDraft(null))
  assert.equal(defaults.monthly_quota_bytes, 1000 * 2 ** 30)
  assert.equal(defaults.quota_reset_day, 1)
  assert.equal(defaults.billing_auto_renew, false)
  assert.equal(defaults.billing_expire_at, null)
  assert.equal(billingNumber('0', '倍率'), 0)
  assert.deepEqual(patch({ quotaValue: '0', amount: '0', offsetRxGB: '0' }), {
    monthly_quota_bytes: 0, billing_amount: 0, traffic_offset_rx: 0,
  })
  assert.deepEqual(patch({ quotaUnit: 'TB', quotaValue: '1.5' }), { monthly_quota_bytes: 1.5 * 2 ** 40 })
  assert.deepEqual(patch({ offsetTxGB: '-0.25', resetDay: '28' }), { traffic_offset_tx: -(2 ** 28), quota_reset_day: 28 })
})

test('拒绝空值、负价格、越界、精度不足及非法日期，不回退到零或一号', () => {
  for (const value of ['', ' ', '-1', '1e-500', 'NaN', 'Infinity']) {
    assert.throws(() => patch({ quotaValue: value }))
    assert.throws(() => patch({ amount: value }))
    assert.throws(() => billingNumber(value, '倍率'))
  }
  for (const value of ['', '1e-20', '-1e-20', '1e100', '8388608']) {
    assert.throws(() => patch({ offsetRxGB: value }))
    assert.throws(() => patch({ offsetTxGB: value }))
    assert.throws(() => patch({ quotaValue: value }))
  }
  for (const resetDay of ['', '0', '-2', '3.5', '29']) assert.throws(() => patch({ resetDay }))
  for (const expireDate of ['2035-02-29', 'invalid']) assert.throws(() => patch({ expireDate }))
})

test('切换买断时一并清空到期日和自动续费，其余周期只提交修改项', () => {
  assert.deepEqual(patch({ cycle: 'onetime' }), {
    billing_cycle: 'onetime', billing_expire_at: null, billing_auto_renew: false,
  })
  assert.deepEqual(patch({ cycle: 'yearly' }), { billing_cycle: 'yearly' })
  assert.deepEqual(patch({ expireDate: '' }), { billing_expire_at: null })
  assert.deepEqual(patch({ expireDate: '2036-02-29' }), { billing_expire_at: '2036-02-29T00:00:00.000Z' })
})

test('刷新只覆盖未编辑字段，额度与单位始终成对保留', () => {
  const edits = editNodeBilling(initial, {}, { quotaValue: '1' }, false)
  const refreshed = nodeBillingDraft({ ...node, monthly_quota_bytes: 2 ** 40, billing_amount: 9 }, true)
  assert.equal(refreshed.quotaUnit, 'TB')
  assert.deepEqual(nodeBillingFields({ ...refreshed, ...edits }, refreshed), { monthly_quota_bytes: 2 ** 30 })
  assert.deepEqual(editNodeBilling(initial, edits, { quotaValue: initial.quotaValue }, false), {})
  assert.deepEqual(editNodeBilling(initial, { amount: '9' }, { amount: initial.amount }, false), {})
})

test('保存期间恢复旧值、切换单位、继续编辑不会被成功回执清除', () => {
  const sent = editNodeBilling(initial, {}, { quotaValue: '1', amount: '9', resetDay: '2' }, false)
  const current = editNodeBilling(initial, sent, { quotaUnit: 'TB', amount: initial.amount, nic: 'new' }, true)
  assert.deepEqual(remainingNodeEdits(current, sent), {
    quotaValue: '1', quotaUnit: 'TB', amount: '8', nic: 'new',
  })
  assert.deepEqual(remainingNodeEdits(sent, sent), {})
  assert.equal(sent.amount, '9')
})

test('无效汇率不能写入默认值，修改表内汇率后保留其他币种', () => {
  const previous = { CNY: 1, USD: 6, NZD: 4 }
  for (const value of ['', '-1', '0', 'NaN', '1e500']) assert.equal(editedRates(previous, { USD: value }), null)
  assert.deepEqual(editedRates(previous, { USD: '7.1' }), { CNY: 1, USD: 7.1, NZD: 4 })
  assert.equal(previous.USD, 6)
})

test('残值保留到期时分，免费节点按月顺延日期且费用始终为零', () => {
  const now = new Date('2035-01-02T01:45:00Z')
  const monthly = previewNodeValuationCNY('CNY', 30, 'monthly', node.billing_expire_at, false, {}, now)
  assert.equal(monthly.daysLeft, 1)
  assert.equal(monthly.remainingCNY, 0.5)
  const free = previewNodeValuationCNY('CNY', 30, 'free', '2034-12-03', true, {}, now)
  assert.deepEqual(free, { monthlyCNY: 0, yearlyCNY: 0, remainingCNY: 0, daysLeft: 1 })
})
