import { tr } from '../../../shared/language.ts'
import type { PresetID } from './droolPresets'

export type AccountMode = 'solo' | 'batch'
export type LaunchPreset = Exclude<PresetID, 'tcpfit' | 'brutal'>

const personal: Record<LaunchPreset, [string, string]> = {
  quick_vless: ['me', tr('自用套餐', 'Personal plan')],
  multi_share: ['me', tr('自用套餐', 'Personal plan')],
  hy2_boost: ['hy2user', tr('Hysteria2 自用套餐', 'Hysteria2 personal plan')],
  anytls_modern: ['anyuser', tr('AnyTLS 自用套餐', 'AnyTLS personal plan')],
  chain_relay: ['relay', tr('中转套餐', 'Relay plan')],
  cf_cdn_rescue: ['cfuser', tr('Cloudflare CDN 套餐', 'Cloudflare CDN plan')],
  custom: ['me', tr('自定义组合套餐', 'Custom plan')],
}

// --- 自用和多人各有一份草稿。切换时保留已填的额度，不把自用的不限量带给新账号 ---
export function accountDrafts(id: LaunchPreset) {
  const [name, planName] = personal[id]
  return {
    solo: { name, planName, trafficGB: '0', speedMbps: '0', maxOnlineIPs: 0, maxConnections: 0, expireDays: 0 },
    batch: { name: 'friend', planName: tr('亲友套餐', 'Friends & family plan'), trafficGB: '100', speedMbps: '100', maxOnlineIPs: 2, maxConnections: 200, expireDays: 30 },
  }
}
