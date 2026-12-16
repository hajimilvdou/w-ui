import type { PresetID } from './droolPresets'

export type AccountMode = 'solo' | 'batch'
export type LaunchPreset = Exclude<PresetID, 'tcpfit' | 'brutal'>

const personal: Record<LaunchPreset, [string, string]> = {
  quick_vless: ['me', '自用套餐'],
  multi_share: ['me', '自用套餐'],
  hy2_boost: ['hy2user', 'Hysteria2 自用套餐'],
  anytls_modern: ['anyuser', 'AnyTLS 自用套餐'],
  chain_relay: ['relay', '中转套餐'],
  cf_cdn_rescue: ['cfuser', 'Cloudflare CDN 套餐'],
  custom: ['me', '自定义组合套餐'],
}

// --- 自用和多人各有一份草稿。切换时保留已填的额度，不把自用的不限量带给新账号 ---
export function accountDrafts(id: LaunchPreset) {
  const [name, planName] = personal[id]
  return {
    solo: { name, planName, trafficGB: '0', speedMbps: '0', maxOnlineIPs: 0, maxConnections: 0, expireDays: 0 },
    batch: { name: 'friend', planName: '亲友套餐', trafficGB: '100', speedMbps: '100', maxOnlineIPs: 2, maxConnections: 200, expireDays: 30 },
  }
}
