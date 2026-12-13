import assert from 'node:assert/strict'
import test from 'node:test'
import { assetSettings, confirmedSettings, SettingsDraft } from '../src/admin/pages/settings/settingsDraft.ts'

test('保存汇率不会顺带发布价格，也不会把缓存中未修改的字段写回', () => {
  const draft = new SettingsDraft({ probe_show_billing: 'false', probe_asset_currency: 'USD', fx_rates_json: '{}' })
  draft.edit('probe_show_billing', 'true')
  draft.edit('fx_rates_json', '{"CNY":1}')
  const sent = draft.begin(assetSettings)
  assert.deepEqual(sent, { fx_rates_json: '{"CNY":1}' })
  assert.equal(draft.begin(['probe_show_billing']), null)
  draft.publish(sent)
  draft.finish()
  assert.deepEqual(draft.begin(assetSettings), {})
  assert.deepEqual(draft.begin(['probe_show_billing']), { probe_show_billing: 'true' })
})

test('保存中继续编辑，服务端规范化回执只确认未继续修改的字段', () => {
  const keys = ['title', 'days']
  const draft = new SettingsDraft({ title: 'A', days: '7' })
  draft.edit('title', 'B')
  draft.edit('days', '014')
  const sent = draft.begin(keys)
  draft.edit('title', 'C')
  const confirmed = confirmedSettings(sent, { ok: true, normalized: { days: '14', other: 'ignored' } })
  assert.deepEqual(confirmed, { title: 'B', days: '14' })
  assert.deepEqual(draft.publish(confirmed, sent), { title: 'C', days: '14' })
  assert.equal(draft.hasEdits(['title']), true)
  assert.equal(draft.hasEdits(['days']), false)
  draft.finish()
  assert.deepEqual(draft.refresh({ ...confirmed, other: 'new' }), { title: 'C', days: '14', other: 'new' })
  assert.deepEqual(draft.begin(keys), { title: 'C' })
})

test('保存中改回原值也会保留，后续刷新不能覆盖该编辑', () => {
  const draft = new SettingsDraft({ title: 'A' })
  draft.edit('title', 'B')
  const sent = draft.begin(['title'])
  draft.edit('title', 'A')
  draft.refresh({ title: 'A' })
  draft.publish(sent)
  draft.finish()
  assert.equal(draft.refresh({ title: 'B' }).title, 'A')
  assert.deepEqual(draft.begin(['title']), { title: 'A' })
})

test('明确清空和未编辑不同，错误或缺失回执允许重试', () => {
  const draft = new SettingsDraft({ manifest: 'old', name: 'old' })
  draft.edit('name', 'new')
  draft.edit('name', 'old')
  draft.edit('manifest', '')
  const sent = draft.begin(['manifest', 'name'])
  assert.deepEqual(sent, { manifest: '' })
  for (const response of [undefined, {}, { ok: false }]) {
    assert.throws(() => confirmedSettings(sent, response))
  }
  draft.finish()
  assert.deepEqual(draft.begin(['manifest', 'name']), sent)
})

test('后台同步保留未保存的改动，独立开关回执只更新自己的值', () => {
  const draft = new SettingsDraft({ title: 'old', probe_enabled: 'false' })
  draft.edit('title', 'draft')
  assert.deepEqual(draft.publish({ probe_enabled: 'true' }), { title: 'draft', probe_enabled: 'true' })
  draft.refresh({ title: 'draft', probe_enabled: 'true' })
  assert.deepEqual(draft.begin(['title', 'probe_enabled']), {})
  assert.equal(draft.refresh({ title: 'external' }).title, 'external')
})
