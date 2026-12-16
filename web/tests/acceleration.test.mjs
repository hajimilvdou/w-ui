import assert from 'node:assert/strict'
import test from 'node:test'
import { observation as readPoint, summarizeWindow, compareWindows } from '../src/admin/components/acceleration.ts'

const observation = runtime => readPoint({ brutal_loaded: true, runtime: { ports: [], ...runtime } })

const start = {
  sample: { session: 'one', policy: 1, elapsed_ms: 2000, sent_bytes: 1100, acked_bytes: 1000, retrans_bytes: 15 },
  first_packet_active: true, first_packet_stats_ready: true, first_packet_attached_at: 'first',
  first_packet_cloned_bytes: 4000, first_packet_cloned_pkts: 10, first_packet_budget_skipped: 1,
}
const end = {
  ...start,
  sample: { ...start.sample, elapsed_ms: 22000, sent_bytes: 10001100, acked_bytes: 9001000, retrans_bytes: 100015 },
  first_packet_cloned_bytes: 504000, first_packet_cloned_pkts: 510, first_packet_budget_skipped: 5,
}
const dual = summarizeWindow(observation(start), observation(end))

test('按窗口差值统计，不把挂载前和上个时段用量算进来', () => {
  assert.deepEqual(dual, {
    settings: observation(start).settings, dual: true, seconds: 20, acked: 9000000, mbps: 3.6, retransPct: 1, bytes: 500000, packets: 500,
    skipped: 4, failed: 0, hits: 0, copyMbps: 0.2,
  })
  const off = summarizeWindow(observation({ sample: start.sample }), observation({ sample: end.sample }))
  assert.equal(off.bytes, 0)
  assert.equal(off.dual, false)
  assert.match(compareWindows([off, dual]), /基本持平/)
  assert.match(compareWindows([dual, { ...off, mbps: 4 }]), /低 10.0%/)
  assert.match(compareWindows([{ ...off, mbps: 3 }, dual]), /高 20.0%/)
})

test('缺样、降级和统计读取失败不能当作无开销', () => {
  for (const change of [{ sample: undefined }, { first_packet_degraded: true }, { first_packet_stats_ready: false }, { first_packet_attached_at: '' }]) {
    assert.equal(typeof observation({ ...start, ...change }), 'string')
  }
  const off = { ...dual, dual: false }
  for (const change of [{ packets: 0 }, { acked: 0 }, { seconds: 1 }, { dual: false }]) {
    assert.doesNotMatch(compareWindows([off, { ...dual, ...change }]), /开启时/)
  }
})

test('重启、重新挂载、重配、负差和乱序窗口不能给出结论', () => {
  const a = observation(start)
  const b = observation(end)
  for (const change of [{ settings: 'two' }, { mount: 'second' }, { policy: 2 }, { ports: 1 }, { dual: false },
    { sent_bytes: 0 }, { acked_bytes: 0 }, { bytes: 0 }, { elapsed_ms: a.elapsed_ms }, { skipped: 0 }]) {
    assert.equal(typeof summarizeWindow(a, { ...b, ...change }), 'string')
  }
  const idle = summarizeWindow(a, { ...a, elapsed_ms: b.elapsed_ms })
  assert.equal(idle.retransPct, null)
  assert.equal(idle.packets, 0)
})

test('跨时段只允许切换双发，节点重启或改带宽时不归因', () => {
  const point = observation(start)
  const restarted = observation({ ...end, sample: { ...end.sample, session: 'two' } })
  assert.equal(typeof summarizeWindow(point, restarted), 'string')
  const settings = observation({ ...start, configured_total_mbps: 80 }).settings
  assert.match(compareWindows([{ ...dual, dual: false, settings }, dual]), /设置有变化/)
  const onPort = limit => observation({ ...start, ports: [{ key: 'A', configured_rate_mbps: limit }] })
  assert.notEqual(onPort(100).settings, onPort(200).settings)
  assert.match(readPoint({ runtime: start, external_skyline_detected: true }), /Skyline/)
})
