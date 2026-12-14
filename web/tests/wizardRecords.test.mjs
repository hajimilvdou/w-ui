import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { clearSwrCache, readSwrCache, writeSwrCache } from '../src/shared/swrCache.ts'
import { wizardRun } from '../src/admin/pages/drool/wizardRun.ts'
import { saveWizardRecord, wizardTemplateID } from '../src/admin/pages/drool/wizardRecords.ts'
import { createExternalSource, externalSummaryURL } from '../src/admin/pages/nodes/externalSources.ts'

const tag = 'drool-abcdefghijklmnop'
const template = { Name: 'demo (' + tag + ')', ClientFamily: 'clash', RuleSource: 'loyalsoldier' }
const plan = { Name: 'demo', NodeTagsJSON: JSON.stringify([tag]), DefaultTemplateID: 4, TrafficLimitBytes: 128, DefaultExpireDays: 0 }
afterEach(() => clearSwrCache())

test('同规则源的其他客户端模板不能代替 Clash，编号无效时停止', () => {
  const other = { ...template, ID: 3, ClientFamily: 'singbox' }
  assert.equal(wizardTemplateID([other], template.RuleSource), 0)
  assert.equal(wizardTemplateID([other, { ...template, ID: 4 }], template.RuleSource), 4)
  assert.throws(() => wizardTemplateID([{ ...template, ID: 0 }], template.RuleSource), /编号/)
})

test('模板和套餐回执丢失后按原请求重试，核对成功才允许开户', async t => {
  const responses = new Map()
  const requests = []
  let opened = 0
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    const body = JSON.parse(init.body)
    requests.push(url)
    assert.equal(init.method, 'POST')
    if (!responses.has(url)) {
      responses.set(url, body)
      throw new Error('回执丢失')
    }
    assert.deepEqual(body, responses.get(url))
    return Response.json({ ...body, ID: url.includes('templates') ? 4 : 9 })
  })
  writeSwrCache('./api/templates', [])
  writeSwrCache('./api/plans', [])
  const run = wizardRun([{ id: 'templates' }, { id: 'plans' }, { id: 'users' }], async step => {
    if (step.id === 'templates') assert.equal(await saveWizardRecord('templates', template), 4)
    else if (step.id === 'plans') assert.equal(await saveWizardRecord('plans', plan), 9)
    else opened++
    return 'ok'
  }, () => {})
  for (const resource of ['templates', 'plans']) {
    assert.equal((await run()).id, resource)
    assert.equal(opened, 0)
    assert.equal(readSwrCache('./api/' + resource), undefined)
  }
  assert.equal(await run(), null)
  assert.equal(opened, 1)
  assert.deepEqual(requests, ['templates', 'templates', 'plans', 'plans'].map(r => './api/' + r + '?wizard=1'))
})

test('任务、模板、额度、有效期或编号不匹配的回执不能交给下一步', async t => {
  let response
  t.mock.method(globalThis, 'fetch', async () => Response.json(response))
  for (const patch of [{ ID: 0 }, { Name: 'other' }, { NodeTagsJSON: '[]' }, { DefaultTemplateID: 6 },
    { DefaultExpireDays: 30 }, { TrafficLimitBytes: 0 }]) {
    response = { ...plan, ID: 9, ...patch }
    await assert.rejects(saveWizardRecord('plans', plan), /编号|不一致/)
  }
  response = { ...template, ID: 4, RuleSource: 'other' }
  await assert.rejects(saveWizardRecord('templates', template), /不一致/)
})

test('外部来源重试仅使用摘要回执，旧的来源和套餐目录同时失效', async t => {
  const input = { name: 'demo', tags: [tag, '外部'], source_type: 'sub_url', url_or_uri: 'feed.invalid' }
  let attempts = 0
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, externalSummaryURL + '&wizard=1')
    assert.deepEqual(JSON.parse(init.body), input)
    if (++attempts === 1) throw new Error('回执丢失')
    return Response.json({ external_sub: { ID: 5 }, parsed_count: 3 })
  })
  writeSwrCache(externalSummaryURL, [])
  writeSwrCache('./api/plans/catalog', {})
  await assert.rejects(createExternalSource(input, { wizard: true }), /回执丢失/)
  assert.equal(readSwrCache(externalSummaryURL), undefined)
  assert.equal(readSwrCache('./api/plans/catalog'), undefined)
  assert.equal(await createExternalSource(input, { wizard: true }), 3)
})
