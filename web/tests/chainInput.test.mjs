import assert from 'node:assert/strict'
import { test } from 'node:test'
import { chainHost, chainPort, parseExternalProxyURI as parse } from '../src/admin/pages/chainInput.ts'

const host = 'example.invalid'
const link = (scheme, address) => scheme + '://' + address
const http = 'node_to_http'
const socks = 'node_to_socks5'

test('协议与默认值只补缺失字段，显式的 HTTP 80 保持不变', () => {
  assert.deepEqual(parse(link('HTTP', host + ':80/'), socks), {
    type: http, host, port: 80, username: '', password: '',
  })
  assert.equal(parse(link('http', host)).port, 8080)
  for (const scheme of ['socks', 'socks5']) {
    const parsed = parse(link(scheme, host), http)
    assert.equal(parsed.type, socks)
    assert.equal(parsed.port, 1080)
  }
  assert.equal(parse(host).port, 1080)
  assert.equal(parse(host, http), null)
  assert.equal(parse(host + ':80 ', http).type, http)
  assert.equal(parse(host + ':80').type, socks)
})

test('IPv6 地址与端口分开存储，带端口时必须有方括号', () => {
  const v6 = '2001:db8::1'
  const compact = '[' + v6 + ']:1080'
  assert.equal(chainHost(v6), v6)
  assert.equal(chainHost('[' + v6 + ']'), v6)
  assert.equal(parse(compact).host, v6)
  assert.deepEqual(parse(link('socks5', compact)), parse(compact))
  assert.equal(parse('2001:1234:5678::1'), null)
  for (const raw of [compact, '[invalid]', 'a..b', 'a/b', 'a b', host + ':80', 'user@' + host]) {
    assert.equal(chainHost(raw), null)
  }
})

test('链接只解码一次，紧凑格式保留密码中的冒号、百分号和空格', () => {
  const username = ' sample '
  const password = [' a', 'b+%25 '].join(':')
  const auth = encodeURIComponent(username) + ':' + encodeURIComponent(password) + '@'
  const expected = { type: socks, host, port: 1080, username, password }
  assert.deepEqual(parse(link('socks5', auth + host)), expected)
  assert.deepEqual(parse(auth + host + ':1080'), expected)
  assert.deepEqual(parse([host, 1080, username, password].join(':')), expected)
})

test('不降级协议，不忽略额外参数、无效认证或非法端口', () => {
  for (const scheme of ['https', 'socks4', 'other']) assert.equal(parse(link(scheme, host)), null)
  for (const address of [host + '?tls=1', host + '/path', 'bad%xx@' + host, 'u:%00@' + host, '[::1', '']) {
    assert.equal(parse(link('http', address)), null)
  }
  for (const raw of ['', '0', '65536', '1e3', '-1', '1.5']) {
    assert.equal(chainPort(raw), null)
    assert.equal(parse(host + ':' + raw), null)
    assert.equal(parse(link('http', host + ':' + raw)), null)
  }
  assert.equal(chainPort('65535'), 65535)
})
