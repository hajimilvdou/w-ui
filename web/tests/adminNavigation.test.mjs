import assert from 'node:assert/strict'
import test from 'node:test'
import { NAV_ITEMS, buildAdminHash, parseAdminHash } from '../src/admin/navigation.ts'

test('探针有独立入口，兼容旧书签，系统设置不再回到探针', () => {
  assert.equal(NAV_ITEMS.filter(item => item.id === 'probe').length, 1)
  assert.equal(parseAdminHash('#settings/probe').nav, 'probe')
  assert.equal(parseAdminHash('#/probe').nav, 'probe')
  assert.equal(buildAdminHash('probe', 'update', false), '#probe')
  assert.deepEqual(parseAdminHash('#settings'), { nav: 'settings', settingsTab: 'skins', drool: false })
})

test('所有管理页面和设置子页都可通过地址恢复', () => {
  for (const { id } of NAV_ITEMS) {
    assert.equal(parseAdminHash(buildAdminHash(id, 'skins', false)).nav, id)
  }
  for (const tab of ['skins', 'security', 'sub', 'backup', 'update', 'alerts']) {
    const hash = buildAdminHash('settings', tab, false)
    assert.deepEqual(parseAdminHash(hash), { nav: 'settings', settingsTab: tab, drool: false })
  }
  assert.equal(parseAdminHash('#drool').drool, true)
  assert.equal(parseAdminHash('#not-a-page').nav, 'traffic')
})
