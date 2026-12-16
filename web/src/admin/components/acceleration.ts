import { tr } from '../../shared/language.ts'
import type { BrutalHostStatus } from '../types'

// --- 端点只取已生效的状态。旧节点和读取失败都不能解释成零开销。 ---
export function observation(host: BrutalHostStatus) {
  const { runtime: rt, config } = host
  if (!rt.sample) return tr('请先更新这台服务器的 Agent。', 'Update this server\'s Agent first.')
  if (host.external_skyline_detected) return tr('检测到外部 Skyline，无法单独评估内置双发。', 'External Skyline detected. The built-in duplication feature cannot be evaluated separately.')
  if (!host.brutal_loaded) return tr('当前未加载 S13 引擎。', 'The S13 engine is not loaded.')
  if (rt.first_packet_degraded) return tr('双发规则同步异常，暂时无法对比。', 'Cannot compare while duplication rules are out of sync.')
  const dual = Boolean(rt.first_packet_active)
  if (dual && (!rt.first_packet_stats_ready || !rt.first_packet_attached_at)) return tr('暂时读不到双发统计，请重试。', 'Could not read duplication statistics. Try again.')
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
    return tr('记录期间服务器重启、配置或双发状态发生变化，请重新开始。', 'The server restarted or the configuration or duplication status changed. Start a new recording.')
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
    return tr('计数已重置，无法计算这段时间的变化，请重新开始。', 'The counters reset, so the difference cannot be calculated. Start a new recording.')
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
  if (windows.length < 2) return tr('再记录一段相似的使用过程，就能对比双发开关前后的变化。', 'Record another period under a similar load to compare duplication on and off.')
  const [single, dual] = windows[0].dual ? [windows[1], windows[0]] : windows
  if (single.dual === dual.dual) return tr('两段的双发状态相同。切换下方的首包双发，等状态更新后再记录。', 'Both periods used the same duplication setting. Toggle it below and wait for the status to update before recording again.')
  if (single.settings !== dual.settings) return tr('两段的服务器、端口或加速设置有变化。请保持其他设置相同，只切换双发。', 'The server, ports or acceleration settings changed. Keep all settings except duplication the same.')
  if (!single.acked || !dual.acked) return tr('缺少已确认的数据，无法比较。请在有持续下载时记录。', 'No acknowledged data to compare. Record during a sustained download.')
  if (!dual.packets) return tr('开启期间没有实际发出副本。请在建立新连接时重试。', 'No copies were sent while duplication was on. Try again when opening new connections.')
  if (single.seconds < 10 || dual.seconds < 10) return tr('时段太短，请每段至少记录 10 秒再比较。', 'Record at least 10 seconds per period before comparing.')
  const change = (dual.mbps / single.mbps - 1) * 100
  return tr('双发开启时，已确认速率比关闭时{0}，副本平均占用 {1} Mbps。', 'With duplication on, the acknowledged rate was {0} compared with off. Copies averaged {1} Mbps.', Math.abs(change) < 0.05 ? tr('基本持平', 'about the same') : (change > 0 ? tr('高 ', 'up ') : tr('低 ', 'down ')) + Math.abs(change).toFixed(1) + '%', dual.copyMbps.toFixed(3))
}
