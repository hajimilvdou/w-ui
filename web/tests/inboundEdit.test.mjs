import assert from 'node:assert/strict'
import test from 'node:test'
import {
  buildInboundBrutalTogglePatch,
  buildInboundEditRequest,
  buildSniCheckDomains,
  createInboundEditInitial,
  describeNodeConfigSync,
  findFastestSafeSni,
  findTypedSniResult,
  parseInboundSettings,
  serverBandwidthMode,
  parseSniCheckOutput,
  validateStandardTlsCertInput,
} from '../src/admin/pages/nodes/inboundEdit.ts'

function baseInbound(overrides = {}) {
  return {
    ID: 10,
    NodeID: 2,
    Tag: 'anytls-443',
    Name: '东京节点',
    Protocol: 'anytls',
    ListenPort: 443,
    PortHopRange: '',
    TLSMode: 'tls',
    SNIOrDomain: 'node.example.com',
    EntryIPMode: 'dual_prefer_v4',
    ExitIPMode: 'dual_prefer_v4',
    TagsJSON: '["JP"]',
    SettingsJSON:
      '{"extBigInt":9007199254740993,"unknownExt":{"keep":1},"tlsCertSource":"custom","autoTlsCert":false,"certFile":"/a.pem","keyFile":"/a.key","paddingScheme":"stop=8","tcpBrutal":{"enabled":false}}',
    EditVersion: 'ver-1',
    SortOrder: 0,
    Enabled: true,
    ...overrides,
  }
}

test('仅改名称时不发送 settings_json 或 settings_patch，并携带 If-Match', () => {
  const inb = baseInbound()
  const init = createInboundEditInitial(inb)
  const req = buildInboundEditRequest(inb, init, { ...init.draft, name: '东京新名' })
  assert.equal(req.ok, true)
  assert.equal(req.hasChanges, true)
  assert.deepEqual(req.patch, { name: '东京新名' })
  assert.deepEqual(req.headers, { 'If-Match': '"ver-1"' })
})

test('无改动提交不产生任何补丁字段', () => {
  const inb = baseInbound()
  const init = createInboundEditInitial(inb)
  const req = buildInboundEditRequest(inb, init, { ...init.draft })
  assert.equal(req.ok, true)
  assert.equal(req.hasChanges, false)
  assert.deepEqual(req.patch, {})
})

test('损坏 SettingsJSON 不静默退回空对象，改基础字段不重写设置，改设置被阻止', () => {
  for (const bad of ['{broken', 'null', '[]', '123']) {
    assert.equal(parseInboundSettings(bad).ok, false)
    const inb = baseInbound({ SettingsJSON: bad })
    const init = createInboundEditInitial(inb)
    assert.equal(init.settingsValid, false)

    // 仅改名称：允许，但绝对不提交 settings_json 或 settings_patch
    const rename = buildInboundEditRequest(inb, init, { ...init.draft, name: '只改名' })
    assert.equal(rename.ok, true)
    assert.deepEqual(rename.patch, { name: '只改名' })

    // 尝试修改高级设置或快捷切换 brutal：明确报错阻止覆盖
    const editSetting = buildInboundEditRequest(inb, init, { ...init.draft, brutalEnabled: true })
    assert.equal(editSetting.ok, false)
    const toggle = buildInboundBrutalTogglePatch(inb, true)
    assert.equal(toggle.ok, false)
  }
})

test('编辑局部设置使用 settings_patch，不经过整段 JSON 重写，支持显式清空与手动证书', () => {
  const hy2 = baseInbound({
    Protocol: 'hysteria2',
    SettingsJSON:
      '{"extBigInt":9007199254740993,"obfsPassword":"secret","upMbps":100,"tlsCertSource":"self_signed","autoTlsCert":true}',
  })
  const init = createInboundEditInitial(hy2)
  const cleared = buildInboundEditRequest(hy2, init, {
    ...init.draft,
    hy2ObfsPwd: '',
    hy2UpMbps: 0,
    certSource: 'custom',
    customInputMode: 'path',
    certFile: '/etc/ssl/cert.pem',
    keyFile: '/etc/ssl/key.pem',
  })
  assert.equal(cleared.ok, true)
  assert.equal('settings_json' in cleared.patch, false)
  assert.deepEqual(cleared.patch.settings_patch, {
    tlsCertSource: 'custom',
    autoTlsCert: false,
    certFile: '/etc/ssl/cert.pem',
    keyFile: '/etc/ssl/key.pem',
    tlsCertPem: null,
    tlsKeyPem: null,
    certSha256: null,
    obfsPassword: null,
    upMbps: null,
  })
})

test('区分节点离线、旧版本 ACK、当前版本 ACK 与同步失败状态', () => {
  assert.equal(describeNodeConfigSync({ online: false, config_version: 5, applied_config_version: 5 }).state, 'offline')
  assert.equal(describeNodeConfigSync({ online: true, config_version: 5, applied_config_version: 4 }).state, 'pending')
  assert.equal(describeNodeConfigSync({ online: true, config_version: 5, applied_config_version: 5 }).state, 'applied')
  const failed = describeNodeConfigSync({
    online: true,
    config_version: 5,
    applied_config_version: 5,
    last_config_error: 'port conflict',
  })
  assert.equal(failed.state, 'error')
  assert.equal(failed.detail, 'port conflict')
})

test('新增与编辑共用的 TLS 证书校验与 SNI 检测结果辅助函数行为一致', () => {
  assert.ok(
    validateStandardTlsCertInput({
      certSource: 'acme',
      customInputMode: 'path',
      sni: '',
      tlsCertPem: '',
      tlsKeyPem: '',
      certFile: '',
      keyFile: '',
    }),
  )
  assert.equal(
    validateStandardTlsCertInput({
      certSource: 'acme',
      customInputMode: 'path',
      sni: 'node.example.com',
      tlsCertPem: 'CERT',
      tlsKeyPem: 'KEY',
      certFile: '',
      keyFile: '',
    }),
    null,
  )
  assert.ok(
    validateStandardTlsCertInput({
      certSource: 'custom',
      customInputMode: 'path',
      sni: '',
      tlsCertPem: '',
      tlsKeyPem: '',
      certFile: '/a.pem',
      keyFile: '',
    }),
  )
  assert.ok(
    validateStandardTlsCertInput({
      certSource: 'custom',
      customInputMode: 'pem',
      sni: '',
      tlsCertPem: 'CERT',
      tlsKeyPem: '',
      certFile: '',
      keyFile: '',
    }),
  )
  assert.equal(
    validateStandardTlsCertInput({
      certSource: 'self_signed',
      customInputMode: 'path',
      sni: '',
      tlsCertPem: '',
      tlsKeyPem: '',
      certFile: '',
      keyFile: '',
    }),
    null,
  )

  assert.equal(buildSniCheckDomains('  Example.COM ')[0], 'Example.COM')
  assert.equal(buildSniCheckDomains('')[0], 'aws.amazon.com')

  const parsed = parseSniCheckOutput(
    JSON.stringify([
      { domain: 'cf.example.com', recommended: true, is_cloudflare: true },
      { domain: 'safe.example.com', recommended: true, is_cloudflare: false },
    ]),
  )
  assert.equal(parsed.length, 2)
  assert.deepEqual(parseSniCheckOutput('{"not":"array"}'), [])
  assert.equal(findTypedSniResult(parsed, '  SAFE.EXAMPLE.COM:443 ')?.domain, 'safe.example.com')
  assert.equal(findFastestSafeSni(parsed)?.domain, 'safe.example.com')
})

test('端口限速只能继承或填写 5–20000 的整数，旧值不妨碍改名', () => {
  const inb = baseInbound()
  const init = createInboundEditInitial(inb)
  for (const rate of [-1, 1, 3, 4, 5.5, 20001, 0, 5, 20000]) {
    const req = buildInboundEditRequest(inb, init, { ...init.draft, brutalEnabled: true, brutalRateMbps: rate })
    assert.equal(req.ok, [0, 5, 20000].includes(rate), String(rate))
  }
  const legacy = baseInbound({ SettingsJSON: '{"tcpBrutal":{"enabled":false,"rate_mbps":3}}' })
  const start = createInboundEditInitial(legacy)
  assert.equal(buildInboundBrutalTogglePatch(legacy, true).ok, false)
  assert.equal(buildInboundEditRequest(legacy, start, { ...start.draft, name: '新名字' }).ok, true)
})

test('分配方式跟随服务器，切换成单独设置再切回时移除覆盖值', () => {
  assert.equal(serverBandwidthMode(), 'smart_auto')
  assert.equal(serverBandwidthMode('active_fair'), 'smart_auto')
  assert.equal(serverBandwidthMode('global_pool'), 'global_pool')

  const inb = baseInbound({ SettingsJSON: JSON.stringify({ tcpBrutal: { enabled: true, rate_mbps: 50 } }) })
  const start = createInboundEditInitial(inb)
  assert.equal(start.draft.brutalStrategy, '')
  for (const mode of ['smart_auto', 'global_pool']) {
    const custom = buildInboundEditRequest(inb, start, { ...start.draft, brutalStrategy: mode })
    assert.equal(custom.ok, true)
    const spec = custom.patch.settings_patch.tcpBrutal
    assert.equal(spec.strategy, mode)
    const stored = { ...inb, SettingsJSON: JSON.stringify({ tcpBrutal: spec }) }
    const current = createInboundEditInitial(stored)
    assert.equal(current.draft.brutalStrategy, mode)
    const follow = buildInboundEditRequest(stored, current, { ...current.draft, brutalStrategy: '' })
    assert.deepEqual(follow.patch.settings_patch.tcpBrutal, { enabled: true, rate_mbps: 50 })
  }
})
