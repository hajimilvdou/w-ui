import assert from 'node:assert/strict'
import test from 'node:test'
import { networkSummary, networkAdvice } from '../src/admin/pages/nodes/networkCheck.ts'

const entry = { ID: 1, Protocol: 'vless', ListenPort: 443 }
const tcp = { id: 1, port: 443, protocol: 'tcp', local: 'managed', listening: true, external: 'ipv4' }
const udp = { ...tcp, protocol: 'udp', external: 'udp', hop: '20000-20090' }

test('所有本次入口及同号不同协议都必须核对', () => {
  const empty = networkSummary({ rows: [] }, [])
  assert.ok(!empty.passed)
  assert.doesNotMatch(empty.message, /已通过/)
  assert.ok(networkSummary({ rows: [tcp] }, [entry]).passed)
  assert.ok(!networkSummary({ rows: [tcp] }, [entry, { ...entry, ID: 2 }]).passed)
  assert.ok(!networkSummary({ rows: [tcp] }, [{ ...entry, Protocol: 'ss2022' }]).passed)
  assert.ok(!networkSummary({ rows: [tcp] }, [{ ...entry, ListenPort: 444 }]).passed)
  assert.ok(!networkSummary({ rows: [tcp, udp] }, [entry]).passed)
  assert.ok(!networkSummary({ rows: [{ ...tcp, risk: 'CDN' }] }, [entry]).passed)
  assert.ok(!networkSummary({ rows: [tcp], warning: '权限不足' }, [entry]).passed)
})

test('本机、外部未知和 UDP 分开显示', () => {
  assert.match(networkAdvice(udp), /20000-20090/)
  assert.match(networkAdvice({ ...tcp, listening: false }), /监听/)
  assert.match(networkAdvice({ ...tcp, external: 'failed' }), /安全组/)
  assert.match(networkAdvice({ ...tcp, external: 'unverified' }), /未验证/)
})
