import assert from 'node:assert/strict'
import test from 'node:test'
import { createProbeFeedGuard } from '../src/probe/probeFeedGuard.ts'

test('慢 res.json() 在卸载或切换认证代次后不会覆盖状态', async () => {
  const guard = createProbeFeedGuard()
  const token = guard.beginHttpFetch()
  assert.ok(token)
  assert.equal(guard.canApplyHttpSnapshot(token), true)

  const pendingJson = Promise.withResolvers()
  // 在 res.json() 完成前切换认证代次或卸载组件
  guard.dispose()
  assert.equal(token.signal.aborted, true)
  pendingJson.resolve({ nodes: [{ id: 1 }] })
  await pendingJson.promise

  assert.equal(guard.canApplyHttpSnapshot(token), false)
  assert.equal(guard.canApplyAuthStatus(token.signal), false)
  assert.equal(guard.beginHttpFetch(), null)
})

test('首次加载在途时 15 秒轮询不会重叠发起并发请求，完成后可再次拉取', () => {
  const guard = createProbeFeedGuard()
  const first = guard.beginHttpFetch()
  assert.ok(first)
  assert.equal(guard.isInflight(), true)
  // 在途期间阻止重叠请求
  assert.equal(guard.beginHttpFetch(), null)

  guard.finishHttpFetch(first)
  assert.equal(guard.isInflight(), false)
  const second = guard.beginHttpFetch()
  assert.ok(second)
  assert.notEqual(second.seq, first.seq)
})

test('WebSocket 收到较新快照后，更早发起的慢 HTTP 快照不得覆盖新数据', async () => {
  const guard = createProbeFeedGuard()
  const slowHttp = guard.beginHttpFetch()
  assert.ok(slowHttp)

  // WebSocket 在 HTTP res.json() 完成前送达最新数据
  assert.equal(guard.markWebSocketSnapshot(), true)
  // 晚到的 HTTP 快照必须被拒绝，不覆盖 WS 新数据
  assert.equal(guard.canApplyHttpSnapshot(slowHttp), false)

  // 断线后新发起的 HTTP 轮询可正常恢复
  guard.finishHttpFetch(slowHttp)
  const recovery = guard.beginHttpFetch()
  assert.ok(recovery)
  assert.equal(guard.canApplyHttpSnapshot(recovery), true)
})
