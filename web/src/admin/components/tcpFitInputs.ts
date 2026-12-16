import { tr } from '../../shared/language.ts'
// --- 数值不合法时中止提交，避免把空输入转换为真正的运维操作 ---
function integerInRange(text: string, min: number, max: number, label: string) {
  const value = Number(text)
  if (!Number.isInteger(value) || value < min || value > max) {
    throw new Error(tr('{0}应为 {1} 至 {2} 之间的整数', '{0} must be an integer from {1} to {2}', label, min, max))
  }
  return value
}

/** 只有明确移除整形时才忽略速率输入。 */
export function shapeFields(off: boolean, rate: string) {
  return off ? { off: true } : { rate_mbit: integerInRange(rate, 1, 40000, tr('整形速率 (Mbit)', 'Shaping rate (Mbit)')) }
}

/** 基础调优和保存存档共用同一组带宽与时延。 */
export function tuneFields(bandwidth: string, latency: string) {
  return {
    bw_mbps: integerInRange(bandwidth, 10, 40000, tr('带宽 (Mbps)', 'Bandwidth (Mbps)')),
    rtt_ms: integerInRange(latency, 1, 2000, tr('往返时延 (ms)', 'Round-trip time (ms)')),
  }
}

/** Swap 大小与节点支持的范围保持一致。 */
export function swapFields(size: string) {
  return { size_gb: integerInRange(size, 1, 4, tr('Swap 大小 (GB)', 'Swap size (GB)')) }
}
