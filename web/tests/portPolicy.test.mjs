import assert from 'node:assert/strict'
import test from 'node:test'
import { portModePrompt, portPrompt } from '../src/admin/pages/nodes/portPolicy.ts'

test('全局或单机关闭前提醒先手动放行，作用范围清晰', () => {
  const node = { name: 'HK-1', auto_firewall: true, auto_firewall_default: true }
  const prompt = portModePrompt(node, 'off')
  assert.match(prompt.message, /HK-1.*手动放行/)
  assert.equal(prompt.danger, true)
  assert.match(portPrompt(false).message, /跟随系统设置.*手动放行/)
  assert.equal(portModePrompt(node, ''), null)
})

test('单机覆盖切回系统设置时按实际变化提醒', () => {
  const node = { name: 'JP-1', auto_firewall: true, auto_firewall_default: false }
  assert.deepEqual(portModePrompt(node, ''), portModePrompt(node, 'off'))
  node.auto_firewall = false
  assert.equal(portModePrompt(node, ''), null)
  node.auto_firewall_default = true
  assert.equal(portModePrompt(node, '').confirmLabel, '开启自动放行')
  assert.equal(portModePrompt(node, 'on').confirmLabel, '开启自动放行')
})
