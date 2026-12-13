import assert from 'node:assert/strict'
import test from 'node:test'
import {
  checkWizardPorts, wizardEndpoints, wizardPorts, WizardRequest,
} from '../src/admin/pages/drool/wizardPorts.ts'

const snapshot = {
  env_checked: true,
  env: { listening_tcp: [8000], listening_udp: [8001] },
  db_used_ports: [8100, 8101],
  db_listeners: { tcp: [8100], udp: [8101] },
  suggested_port_map: { vless: 9000, hysteria2: 9001, ss2022: 9002 },
}
const selected = ['vless', 'hysteria2', 'ss2022']
const ports = wizardPorts(selected, snapshot, {}, [])

test('保留手动值，重复或无效端口不能悄悄改成另一个端口', () => {
  for (const value of ['', '0', '65536', '-1', '1.5', 'NaN']) {
    const invalid = wizardPorts(selected, snapshot, { vless: value }, [])
    assert.throws(() => wizardEndpoints(selected, invalid, '', snapshot), /整数/)
  }
  const override = wizardPorts(selected, snapshot, { vless: '65535', ss2022: '65535' }, [])
  assert.throws(() => wizardEndpoints(selected, override, '', snapshot), /重复/)
  assert.equal(override.ss2022, 65535)
  assert.equal(snapshot.suggested_port_map.ss2022, 9002)
})

test('推荐端口避开正在使用、已分配和同一方案内的端口，保留手工输入', () => {
  const keys = ['vless', 'vmess']
  const options = [8000, 8100, 9000, 9100]
  assert.equal(wizardPorts(keys, snapshot, {}, options).vmess, 9100)
  assert.equal(wizardPorts(keys, snapshot, { vmess: '9200' }, options).vmess, 9200)
})

test('复核时原推荐端口已被占用，按原端口提示冲突，不改用新推荐值', () => {
  const keys = ['vmess']
  const options = [9100, 9200]
  const current = wizardPorts(keys, snapshot, {}, options)
  const fresh = { ...snapshot, env: { listening_tcp: [9100] } }
  assert.equal(wizardPorts(keys, fresh, {}, options).vmess, 9200)
  assert.throws(() => checkWizardPorts(fresh, keys, current, ''), /9100.*占用/)
  assert.equal(current.vmess, 9100)
})

test('同号 TCP 和 UDP 可共用，双协议需同时核对两种传输', () => {
  const keys = ['vless', 'hysteria2']
  const shared = wizardPorts(keys, snapshot, { hysteria2: '9000' }, [])
  assert.deepEqual(wizardEndpoints(keys, shared, '', snapshot), [
    { port: 9000, protocol: 'tcp' }, { port: 9000, protocol: 'udp' },
  ])
  for (const key of ['ss2022', 'socks5']) {
    for (const port of [8000, 8001, 8100, 8101]) {
      assert.throws(() => wizardEndpoints([key], { [key]: port }, '', snapshot), /占用|分配/)
    }
  }
  assert.equal(wizardEndpoints(['vless'], { vless: 8101 }, '', snapshot).length, 1)
  assert.throws(() => wizardEndpoints(['vless'], { vless: 8101 }, '', { ...snapshot, db_listeners: undefined }), /分配/)
})

test('端口跳跃范围按闭区间检查，忽略未启用的协议', () => {
  for (const hop of ['0-100', '30-30', '50-40', '1-65536', '20:30']) {
    assert.throws(() => wizardEndpoints(selected, ports, hop, snapshot), /递增/)
  }
  for (const hop of ['9002-9200', '9000 - 9002']) {
    assert.throws(() => wizardEndpoints(selected, ports, hop, snapshot), /冲突/)
  }
  assert.equal(wizardEndpoints(selected, ports, '9000-9001', snapshot).length, 4)
  assert.equal(wizardEndpoints(['vless'], ports, 'invalid', snapshot).length, 1)
})

test('多协议检查不能用第一个成功代替后续成功，离线或规则未知也不能报通过', () => {
  const tcp = [{ start: 9000, end: 9002 }]
  const limited = { ...snapshot, env: { ufw_active: true, ufw_allowed_tcp: tcp, ufw_allowed_udp: [{ start: 9001, end: 9001 }] } }
  const result = checkWizardPorts(limited, selected, ports, '')
  assert.equal(result.passed, false)
  assert.match(result.message, /9002\/UDP/)
  assert.equal(checkWizardPorts({ ...snapshot, env_checked: false }, selected, ports, '').passed, false)
  assert.equal(checkWizardPorts({ ...snapshot, env: { firewall_active: true } }, selected, ports, '').passed, false)
  const allowed = { ...snapshot, env: { firewalld_active: true, firewalld_allowed_tcp: tcp, firewalld_allowed_udp: tcp } }
  assert.equal(checkWizardPorts(allowed, selected, ports, '').passed, true)
})

test('A 切 B 再回 A，过期请求不可覆盖新结果或结束忙碌状态', async () => {
  const requests = new WizardRequest()
  const events = []
  async function check(label, promise) {
    const current = requests.begin()
    try {
      await promise
      if (current()) events.push(label)
    } finally {
      if (current()) events.push('finished')
    }
  }
  const slow = Promise.withResolvers()
  const old = check('first', slow.promise)
  requests.invalidate()
  const second = check('second', Promise.resolve())
  requests.invalidate()
  const latest = check('latest', Promise.resolve())
  await Promise.all([second, latest])
  slow.resolve()
  await old
  assert.deepEqual(events, ['latest', 'finished'])
  const previous = requests.begin()
  requests.begin()
  assert.equal(previous(), false)
})
