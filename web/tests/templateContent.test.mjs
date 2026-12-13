import assert from 'node:assert/strict'
import test from 'node:test'
import { schedulePreview, templateDraft } from '../src/admin/pages/templateContent.ts'

test('损坏列表保留原文，未损坏的另一项仍能载入', () => {
  for (const raw of ['[', '{}', 'null', '[null]', '[42]', '[[]]']) {
    const draft = templateDraft({ GroupsSpecJSON: raw, CustomRulesJSON: '[{"name":"kept"}]' })
    assert.equal(draft.repairGroups, raw)
    assert.equal(draft.repairRules, null)
    assert.deepEqual(draft.customRules, [{ name: 'kept' }])
  }
  assert.equal(templateDraft({ GroupsSpecJSON: '[]', CustomRulesJSON: '[]' }).repairGroups, null)
})

test('取消已发出的预览后，晚到的成功或失败响应均不得覆盖新结果', async () => {
  const events = []
  for (const failed of [false, true]) {
    const start = Promise.withResolvers()
    const late = Promise.withResolvers()
    const cancel = schedulePreview((signal) => {
      start.resolve(signal)
      return late.promise
    }, (value) => events.push(value), (error) => events.push(error), 0)
    const signal = await start.promise
    cancel()
    assert.ok(signal.aborted)
    if (failed) late.reject(new Error('old'))
    else late.resolve('old')
    await Promise.resolve()
  }
  const done = Promise.withResolvers()
  const stop = schedulePreview(async () => 'current', (value) => {
    events.push(value)
    done.resolve()
  }, done.reject, 0)
  await done.promise
  stop()
  assert.deepEqual(events, ['current'])
})
