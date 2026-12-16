import type { BrutalHostStatus } from '../types'

// --- 端点只取已生效的状态。旧节点和读取失败都不能解释成零开销。 ---
export function observation(host: BrutalHostStatus) {
  const { runtime: rt, config } = host
  if (!rt.sample) return '请先更新这台服务器的 Agent。'
  if (host.external_skyline_detected) return '检测到外部 Skyline，无法单独评估内置双发。'
  if (!host.brutal_loaded) return '当前未加载 S13 引擎。'
  if (rt.first_packet_degraded) return '双发规则同步异常，暂时无法对比。'
  const dual = Boolean(rt.first_packet_active)
  if (dual && (!rt.first_packet_stats_ready || !rt.first_packet_attached_at)) return '暂时读不到双发统计，请重试。'
  return {
    ...rt.sample,
    // 切换双发本身也会更新策略版本。跨时段只比较与双发无关的设置。
    settings: JSON.stringify([
      rt.sample.session, host.brutal_profile, rt.configured_total_mbps, rt.strategy, rt.auto_protect,
      config?.per_client_max_mbps, config?.cwnd_gain,
      rt.ports.map(p => [p.key, p.listen_port, p.strategy, p.configured_rate_mbps, p.configured_gain]),
    ]),
    dual,
    mount: rt.first_packet_attached_at,
    ports: rt.first_packet_active_ports,
    bytes: rt.first_packet_cloned_bytes ?? 0,
    packets: rt.first_packet_cloned_pkts ?? 0,
    skipped: rt.first_packet_budget_skipped ?? 0,
    failed: rt.first_packet_clone_errors ?? 0,
    protected: rt.anti_collapse_hit_count ?? 0,
  }
}

export type Observation = Exclude<ReturnType<typeof observation>, string>

export function summarizeWindow(a: Observation, b: Observation) {
  if (a.settings !== b.settings || a.policy !== b.policy || a.dual !== b.dual || a.mount !== b.mount || a.ports !== b.ports) {
    return '记录期间服务器重启、配置或双发状态发生变化，请重新开始。'
  }
  const seconds = (b.elapsed_ms - a.elapsed_ms) / 1000
  const acked = b.acked_bytes - a.acked_bytes
  const sent = b.sent_bytes - a.sent_bytes
  const retrans = b.retrans_bytes - a.retrans_bytes
  const bytes = b.bytes - a.bytes
  const packets = b.packets - a.packets
  const skipped = b.skipped - a.skipped
  const failed = b.failed - a.failed
  const hits = b.protected - a.protected
  if (seconds <= 0 || Math.min(acked, sent, retrans, bytes, packets, skipped, failed, hits) < 0) {
    return '计数已重置，无法计算这段时间的变化，请重新开始。'
  }
  return {
    settings: a.settings, dual: a.dual, seconds, acked, bytes, packets, skipped, failed, hits,
    mbps: acked * 8 / seconds / 1e6,
    retransPct: sent ? Math.min(100, retrans * 100 / sent) : null,
    copyMbps: bytes * 8 / seconds / 1e6,
  }
}

export type WindowResult = Exclude<ReturnType<typeof summarizeWindow>, string>

// --- 只比较同一台主机的两个时段，按实际开关排序，不依赖操作先后。 ---
export function compareWindows(windows: WindowResult[]) {
  if (windows.length < 2) return '再记录一段相似的使用过程，就能对比双发开关前后的变化。'
  const [single, dual] = windows[0].dual ? [windows[1], windows[0]] : windows
  if (single.dual === dual.dual) return '两段的双发状态相同。切换下方的首包双发，等状态更新后再记录。'
  if (single.settings !== dual.settings) return '两段的服务器、端口或加速设置有变化。请保持其他设置相同，只切换双发。'
  if (!single.acked || !dual.acked) return '缺少已确认的数据，无法比较。请在有持续下载时记录。'
  if (!dual.packets) return '开启期间没有实际发出副本。请在建立新连接时重试。'
  if (single.seconds < 10 || dual.seconds < 10) return '时段太短，请每段至少记录 10 秒再比较。'
  const change = (dual.mbps / single.mbps - 1) * 100
  return `双发开启时，已确认速率比关闭时${Math.abs(change) < 0.05 ? '基本持平' : (change > 0 ? '高 ' : '低 ') + Math.abs(change).toFixed(1) + '%'}，副本平均占用 ${dual.copyMbps.toFixed(3)} Mbps。`
}
