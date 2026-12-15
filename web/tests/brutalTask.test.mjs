import assert from 'node:assert/strict'
import test from 'node:test'
import {
  buildBrutalOverrides,
  claimBrutalAutoApply,
  createLatestRequestGuard,
  parseRateMbpsInput,
  pollBrutalTask,
  resolveServerRateState,
} from '../src/admin/pages/drool/brutalTask.ts'

function createFakeClock() {
  let nextId = 1
  const queue = new Map()
  return {
    timers: {
      setTimeout(fn, ms) {
        const id = nextId++
        queue.set(id, { fn, ms })
        return id
      },
      clearTimeout(id) {
        queue.delete(id)
      },
    },
    pendingCount() {
      return queue.size
    },
    tickNext() {
      const first = queue.entries().next()
      if (first.done) return false
      const [id, item] = first.value
      queue.delete(id)
      item.fn()
      return true
    },
  }
}

test('慢响应期间不会并发发起第二轮请求，且切换节点或卸载后晚到 done 零提交', async () => {
  const clock = createFakeClock()
  const inflight = Promise.withResolvers()
  let calls = 0
  let updates = 0
  let saved = 0
  const intent = { nodeId: 1, taskId: 'brutal-install-1', targetIds: [11], extreme: false, inbounds: [], consumed: false }

  const stop = pollBrutalTask(
    'brutal-install-1',
    (signal) => {
      calls++
      assert.equal(signal.aborted, false)
      return inflight.promise
    },
    (u) => {
      updates++
      if (u.finished && u.task.status === 'done' && claimBrutalAutoApply(intent, 1, u.task.task_id)) {
        saved++
      }
    },
    1500,
    clock.timers,
  )

  assert.equal(clock.pendingCount(), 1)
  clock.tickNext()
  assert.equal(calls, 1)
  // 在途请求尚未完成前，不会排入下一次轮询
  assert.equal(clock.pendingCount(), 0)

  // 模拟切换节点或卸载组件
  stop()
  inflight.resolve({ task_id: 'brutal-install-1', status: 'done' })
  await Promise.resolve()
  assert.equal(updates, 0)
  assert.equal(saved, 0)
})

test('反序/替换任务/节点重启不会触发本地意图提交', async () => {
  for (const foreign of [
    { task_id: 'brutal-install-2', status: 'done' },
    { task_id: 'brutal-install-2', status: 'running' },
    { status: 'idle' },
  ]) {
    const clock = createFakeClock()
    const intent = { nodeId: 1, taskId: 'brutal-install-1', targetIds: [11], extreme: false, inbounds: [], consumed: false }
    const received = []
    let saved = 0
    const stop = pollBrutalTask(
      'brutal-install-1',
      async () => foreign,
      (u) => {
        received.push([u.finished, u.replaced])
        if (u.finished && claimBrutalAutoApply(intent, 1, u.task.task_id)) saved++
      },
      1500,
      clock.timers,
    )
    clock.tickNext()
    await Promise.resolve()
    await Promise.resolve()
    stop()
    assert.deepEqual(received, [[false, true]])
    assert.equal(saved, 0)
    assert.equal(clock.pendingCount(), 0)
  }
})

test('仅本组件发起且节点与任务匹配时最多提交一次；外部任务仅刷新不自动提交；保存失败可向上暴露', async () => {
  const clock = createFakeClock()
  const intent = { nodeId: 7, taskId: 'brutal-install-7', targetIds: [101], extreme: true, inbounds: [], consumed: false }

  // 观察到的外部任务（无本地意图或节点不匹配）：零自动提交
  assert.equal(claimBrutalAutoApply(null, 7, 'brutal-install-7'), null)
  assert.equal(claimBrutalAutoApply(intent, 8, 'brutal-install-7'), null)
  assert.equal(claimBrutalAutoApply(intent, 7, 'other-task'), null)

  let step = 0
  let applyCount = 0
  const errors = []
  const stop = pollBrutalTask(
    'brutal-install-7',
    async () => {
      step++
      if (step === 1) throw new Error('temporary network blip')
      if (step === 2) return { task_id: 'brutal-install-7', status: 'running', progress_pct: 50 }
      return { task_id: 'brutal-install-7', status: 'done', progress_pct: 100 }
    },
    (u) => {
      if (u.finished && u.task.status === 'done') {
        const claimed = claimBrutalAutoApply(intent, 7, u.task.task_id)
        if (claimed) {
          applyCount++
          // 模拟重复 done 回调也无法二次消费同一意图
          assert.equal(claimBrutalAutoApply(intent, 7, u.task.task_id), null)
          errors.push('save failed visible to user')
        }
      }
    },
    1500,
    clock.timers,
  )

  // 第 1 次瞬时失败后重试
  clock.tickNext()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(clock.pendingCount(), 1)

  // 第 2 次 running 继续轮询
  clock.tickNext()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(clock.pendingCount(), 1)

  // 第 3 次 done 触发唯一一次自动提交并停止轮询
  clock.tickNext()
  await Promise.resolve()
  await Promise.resolve()
  stop()
  assert.equal(applyCount, 1)
  assert.equal(clock.pendingCount(), 0)
  assert.deepEqual(errors, ['save failed visible to user'])
})

test('刷新守卫屏蔽慢返回旧响应，覆盖构造统一 inherit 策略且跳过 Hysteria2', () => {
  const guard = createLatestRequestGuard()
  const first = guard.begin()
  const second = guard.begin()
  assert.equal(first.signal.aborted, true)
  assert.equal(guard.isCurrent(first.id), false)
  assert.equal(guard.isCurrent(second.id), true)
  guard.cancel()
  assert.equal(guard.isCurrent(second.id), false)

  const overrides = buildBrutalOverrides(
    [
      {
        ID: 1, NodeID: 2, Tag: 'v1', Name: 'V1', Protocol: 'vless', ListenPort: 443, Enabled: true,
        tcpBrutal: { enabled: false, engine: 'brutal', strategy: 'inherit', rate_mbps: 100, cwnd_gain: 25 },
      },
      {
        ID: 2, NodeID: 2, Tag: 'h1', Name: 'H1', Protocol: 'hysteria2', ListenPort: 8443, Enabled: true,
        tcpBrutal: { enabled: false },
      },
    ],
    [1],
  )
  assert.deepEqual(overrides, {
    1: { enabled: true, engine: 'brutal', strategy: '', rate_mbps: 100, cwnd_gain: 25 },
  })
})

test('浏览器强校验 globalThis 接收者时，默认定时器不会抛 Illegal invocation 导致白屏', () => {
  const origSet = globalThis.setTimeout
  const origClear = globalThis.clearTimeout
  let scheduled = 0
  let cleared = 0
  globalThis.setTimeout = function strictSetTimeout(fn, ms) {
    if (this !== globalThis) {
      throw new TypeError('Illegal invocation')
    }
    scheduled++
    return origSet.call(globalThis, fn, ms)
  }
  globalThis.clearTimeout = function strictClearTimeout(handle) {
    if (this !== globalThis) {
      throw new TypeError('Illegal invocation')
    }
    cleared++
    return origClear.call(globalThis, handle)
  }
  try {
    const stop = pollBrutalTask(
      'skyline-install-1',
      async () => ({ task_id: 'skyline-install-1', status: 'running' }),
      () => {},
      5000,
    )
    assert.equal(scheduled, 1)
    stop()
    assert.equal(cleared, 1)
  } finally {
    globalThis.setTimeout = origSet
    globalThis.clearTimeout = origClear
  }
})

test('服务器带宽分类：未配置+未测速留空，未配置+已测速预填实测值，已配置直接复用', () => {
  const fresh = resolveServerRateState({
    config: { enabled: false, total_rate_mbps: 200, rate_configured: false, cwnd_gain: 20 },
  })
  assert.equal(fresh.configured, false)
  assert.equal(fresh.suggestedMbps, 0)
  assert.equal(fresh.initialInput, '')

  const tested = resolveServerRateState({
    config: { enabled: false, total_rate_mbps: 200, rate_configured: false, cwnd_gain: 20 },
    suggested_rate_mbps: 4061,
    suggested_rate_source: 'TCPFit 并发复验实测',
  })
  assert.equal(tested.configured, false)
  assert.equal(tested.suggestedMbps, 4061)
  assert.equal(tested.initialInput, '4061')

  const saved = resolveServerRateState({
    config: { enabled: true, total_rate_mbps: 500, rate_configured: true, cwnd_gain: 20 },
    suggested_rate_mbps: 4061,
    suggested_rate_source: 'TCPFit 并发复验实测',
  })
  assert.equal(saved.configured, true)
  assert.equal(saved.configuredMbps, 500)
  assert.equal(saved.initialInput, '500')

  assert.equal(parseRateMbpsInput(''), null)
  assert.equal(parseRateMbpsInput('5'), null)
  assert.equal(parseRateMbpsInput('20001'), null)
  assert.equal(parseRateMbpsInput('500'), 500)
})
