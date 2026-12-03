import { ProbeMessages } from './i18n'

export function parseProbeNodeHash(): number | null {
  try {
    const m = window.location.hash.match(/^#\/?node-(\d+)$/i)
    if (m) {
      const n = Number(m[1])
      if (Number.isFinite(n) && n > 0) return n
    }
  } catch {
    // ignore hash read errors
  }
  return null
}

export function carrierStats(history: number[]) {
  const valid = history.filter((v) => v >= 0)
  if (valid.length === 0) {
    return { min: null, avg: null, max: null, samples: history.length }
  }
  const min = Math.min(...valid)
  const max = Math.max(...valid)
  const avg = valid.reduce((a, b) => a + b, 0) / valid.length
  return { min, avg, max, samples: history.length }
}

export function latencyColor(ms: number | null): string {
  if (ms === null) return 'var(--p-muted)'
  if (ms >= 260) return 'var(--p-hot)'
  if (ms >= 150) return 'var(--p-warn)'
  return 'var(--p-ok)'
}

export function calcModeLabel(mode: string | undefined, msg: ProbeMessages): string {
  switch (mode) {
    case 'up_only':
      return msg.calcUp
    case 'down_only':
      return msg.calcDown
    case 'max':
      return msg.calcMax
    default:
      return msg.calcBoth
  }
}

