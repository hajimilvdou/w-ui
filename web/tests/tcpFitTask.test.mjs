import assert from 'node:assert/strict'
import test from 'node:test'
import { pollTcpFitTask } from '../src/admin/components/tcpFitTask.ts'

test('切换节点后，旧轮询的晚到结果不会更新界面或继续轮询', async () => {
  const pending = Promise.withResolvers()
  const started = Promise.withResolvers()
  const replies = []
  let requests = 0
  const stop = pollTcpFitTask('one', (signal) => {
    requests++
    started.resolve(signal)
    return pending.promise
  }, (reply) => replies.push(reply), 0)
  const signal = await started.promise
  await new Promise((resolve) => setTimeout(resolve, 5))
  assert.equal(requests, 1)
  stop()
  assert.equal(signal.aborted, true)
  pending.resolve({ task_id: 'one', status: 'done' })
  await Promise.resolve()
  assert.deepEqual(replies, [])
})

test('轮询遇到瞬时错误继续重试，同一任务只发布一次完成结果', async () => {
  const done = Promise.withResolvers()
  const events = []
  let step = 0
  const stop = pollTcpFitTask('one', async () => {
    step++
    if (step === 1) throw new Error('offline')
    if (step === 2) return { status: 'running' }
    return { task_id: 'one', status: step === 3 ? 'running' : 'done' }
  }, (task, complete) => {
    events.push([task.status, complete])
    if (complete) done.resolve()
  }, 0)
  await done.promise
  stop()
  assert.deepEqual(events, [['running', false], ['done', true]])
})

test('发现替换任务或节点重启后同步界面，不冒充原任务完成', async () => {
  for (const next of [{ task_id: 'two', status: 'running' }, { task_id: 'two', status: 'done' }, { status: 'idle' }]) {
    const received = Promise.withResolvers()
    const stop = pollTcpFitTask('one', async () => next, (reply, complete) => received.resolve([reply, complete]), 0)
    assert.deepEqual(await received.promise, [next, false])
    stop()
  }
})
