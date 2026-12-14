import assert from 'node:assert/strict'
import test from 'node:test'
import { subscriptionLinks } from '../src/shared/subscriptionLinks.ts'
import { copyToClipboard, downloadBlob } from '../src/shared/format.ts'

const root = '/s/first'
const name = '演示 / 订阅 + & 🎫'
const issued = {
  sub_url: root,
  clash_url: root + '?t=clash',
  surge_url: root + '?t=surge',
  singbox_url: root + '?t=singbox',
  base64_url: root + '?t=base64',
}

test('向导和门户保留普通复制地址，小火箭扫码和唤起共用 UTF-8 载荷', () => {
  const links = subscriptionLinks(issued, name)
  assert.deepEqual(links, subscriptionLinks(root, name))
  const { plain, qr, deep } = links
  assert.equal(plain.auto, root)
  assert.equal(plain.base64, issued.base64_url)
  for (const key of ['auto', 'clash', 'surge', 'singbox']) assert.equal(qr[key], plain[key])
  assert.match(qr.base64, /^sub:\/\/[A-Za-z0-9_-]+$/)
  const decoded = Buffer.from(qr.base64.slice(6), 'base64url').toString('utf8')
  assert.equal(decoded, issued.base64_url + '#' + name)
  assert.equal(deep.shadowrocket, 'shadowrocket://add/' + qr.base64 + '?remark=' + encodeURIComponent(name))
})

test('切换账号后各客户端使用新账号实际下发的链接', () => {
  const next = Object.fromEntries(Object.keys(issued).map(key => [key, '/s/second/' + key + '?a=1&b=2']))
  const { plain, qr, deep } = subscriptionLinks(next, name)
  assert.equal(qr.auto, next.sub_url)
  assert.equal(plain.base64, next.base64_url)
  for (const [client, field] of Object.entries({
    clash: 'clash_url', stash: 'clash_url', surge: 'surge_url', singbox: 'singbox_url', v2rayng: 'base64_url',
  })) {
    assert.equal(new URL(deep[client]).searchParams.get('url'), next[field])
  }
  assert.equal(new URL(deep.clash).searchParams.get('name'), name)
  assert.equal(decodeURIComponent(new URL(deep.singbox).hash.slice(1)), name)
  assert.equal(Buffer.from(qr.base64.slice(6), 'base64url').toString(), next.base64_url + '#' + name)
})

// --- 仅模拟浏览器对象，不访问设备剪贴板或磁盘 ---
function browser(t, element) {
  const appendChild = t.mock.fn()
  const document = { createElement: () => element, body: { appendChild } }
  for (const [key, value] of Object.entries({ document, window: { isSecureContext: true }, navigator: {} })) {
    const saved = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { configurable: true, value })
    t.after(() => {
      if (saved) Object.defineProperty(globalThis, key, saved)
      else delete globalThis[key]
    })
  }
  return appendChild
}

test('旧复制请求被拒时不回退写入，新请求异常时清空临时文本', async t => {
  const remove = t.mock.fn()
  const field = { style: {}, setAttribute() {}, focus() {}, select() {}, remove }
  const append = browser(t, field)
  const pending = Promise.withResolvers()
  navigator.clipboard = { writeText: () => pending.promise }
  let current = true
  const copy = copyToClipboard(root, () => current)
  current = false
  pending.reject(new Error('denied'))
  assert.equal(await copy, false)
  assert.equal(append.mock.callCount(), 0)

  document.execCommand = () => { throw new Error('blocked') }
  assert.equal(await copyToClipboard(root), false)
  assert.equal(field.value, '')
  assert.equal(remove.mock.callCount(), 1)
  document.execCommand = () => true
  assert.equal(await copyToClipboard(root), true)
  assert.equal(remove.mock.callCount(), 2)
})

test('下载失败立即释放对象地址，成功发起后延迟释放，两条路径都移除临时节点', t => {
  const remove = t.mock.fn()
  const anchor = { style: {}, remove, click() { throw new Error('blocked') } }
  browser(t, anchor)
  t.mock.method(URL, 'createObjectURL', () => 'blob:example')
  const revoke = t.mock.method(URL, 'revokeObjectURL', () => {})
  window.setTimeout = t.mock.fn()
  assert.equal(downloadBlob(root, 'demo.svg'), false)
  assert.equal(revoke.mock.callCount(), 1)
  assert.equal(window.setTimeout.mock.callCount(), 0)
  anchor.click = () => {}
  assert.equal(downloadBlob(root, 'demo.svg'), true)
  assert.equal(anchor.download, 'demo.svg')
  assert.equal(remove.mock.callCount(), 2)
  assert.equal(revoke.mock.callCount(), 1)
  window.setTimeout.mock.calls[0].arguments[0]()
  assert.equal(revoke.mock.callCount(), 2)
})
