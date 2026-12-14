import assert from 'node:assert/strict'
import { test } from 'node:test'
import { wizardRun } from '../src/admin/pages/drool/wizardRun.ts'
import { verifyWizardClash, wizardPortResult } from '../src/admin/pages/drool/wizardVerify.ts'

const tag = 'drool-abcdefghijklmnop'
const entries = [{ Protocol: 'vless', ListenPort: 443 }, { Protocol: 'trojan', ListenPort: 8443 }]
const yaml = 'proxies:\n  - {name: 入口, type: vless, server: entry.invalid, port: 443}\n  - {name: next, type: trojan, server: next.invalid, port: 8443}\n'
const size = new TextEncoder().encode(yaml).length
const receipt = 'trojan:8443,vless:443'

function response(delivered = receipt, body = yaml, bytes = size) {
  return new Response(body, {
    headers: { 'Content-Type': 'text/yaml; charset=utf-8', 'X-WUI-Clash-Entries': delivered, 'X-WUI-Clash-Bytes': String(bytes) },
  })
}

test('首个账号必须收到同一任务全部入口，按字节核对中文订阅', async t => {
  const request = t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, '/s/offline?t=clash')
    assert.equal(init.credentials, 'omit')
    assert.equal(init.redirect, 'error')
    assert.equal(init.cache, 'no-store')
    assert.equal(init.headers['X-WUI-Wizard'], tag)
    return response()
  })
  await verifyWizardClash('offline', tag, entries)
  await assert.rejects(verifyWizardClash('offline', tag, []), /缺少/)
  assert.equal(request.mock.callCount(), 1)
})

test('不能把空代理列表、错误页、重复入口、缺少入口或截断文档当作成功', async t => {
  let reply
  t.mock.method(globalThis, 'fetch', async () => reply)
  for (reply of [
    new Response('proxies: []', { headers: { 'Content-Type': 'text/yaml' } }),
    new Response('proxies:\n', { headers: { 'Content-Type': 'text/html' } }),
    new Response('private-content', { status: 403 }),
    response('vless:443,vless:443'), response('vless:443,trojan:443'),
    response(receipt + ',trojan:8443'), response(receipt, yaml.slice(0, -1)), response(receipt, yaml, 0),
  ]) {
    await assert.rejects(verifyWizardClash('offline', tag, entries), err => {
      assert.doesNotMatch(err.message, /offline|private-content|entry\.invalid/)
      return true
    })
  }
})

test('只重试校验，不重复开户，网络错误不回显订阅地址', async t => {
  let calls = 0
  let users = 0
  t.mock.method(globalThis, 'fetch', async url => {
    calls++
    if (calls === 1) throw new Error(url)
    return calls === 2 ? response('vless:443') : response()
  })
  const run = wizardRun([{ id: 'users' }, { id: 'verify_live' }], async step => {
    if (step.id === 'users') users++
    else await verifyWizardClash('offline', tag, entries)
    return 'ok'
  }, () => {})
  assert.doesNotMatch((await run()).error, /offline/)
  assert.match((await run()).error, /TROJAN .*8443/)
  assert.equal(await run(), null)
  assert.equal(users, 1)
})

test('端口提醒与订阅结果分开，缺少监听证据或回执错配时保留提醒', () => {
  const tcp = { status: 'pass', passed: true, detail: { protocol: 'tcp', port: 443, listening: true, reachable: true } }
  const udp = { status: 'pass', passed: true, detail: { protocol: 'udp', port: 443, listening: true, owned: true } }
  const warn = { status: 'warn', passed: false, message: '尚未监听', detail: { protocol: 'tcp', port: 443 } }
  assert.equal(wizardPortResult(tcp, entries[0], 'tcp').passed, true)
  assert.equal(wizardPortResult(udp, entries[0], 'udp').passed, true)
  assert.equal(wizardPortResult(warn, entries[0], 'tcp').message, warn.message)
  for (const row of [null, {}, udp, { ...tcp, status: 'warn' }, ...[
    { port: 444 }, { listening: false }, { reachable: false }, { port_free: true },
  ].map(detail => ({ ...tcp, detail: { ...tcp.detail, ...detail } }))]) {
    assert.equal(wizardPortResult(row, entries[0], 'tcp').passed, false)
  }
})
