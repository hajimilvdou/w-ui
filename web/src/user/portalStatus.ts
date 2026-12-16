import { tr } from '../shared/language.ts'
interface PortalStatusInput {
  enabled: boolean
  sub_enabled: boolean
  sub_url: string
  traffic_used_bytes: number
  traffic_limit_bytes: number
  monthly_reset_enabled?: boolean
  reset_day: number
  alerts?: { code: string }[]
}

/** 按服务端提供的订阅地址和额度状态统一显示导入入口与流量进度。 */
export function portalStatus(profile: PortalStatusInput | null) {
  if (!profile) return { canImport: false, usedPct: 0, resetLabel: '' }
  const canImport = profile.enabled && profile.sub_enabled && Boolean(profile.sub_url)
  const resetLabel = profile.monthly_reset_enabled === false
    ? tr('不按月重置', 'No monthly reset')
    : tr('每月 {0} 日重置（UTC{1}）', 'Resets on day {0} of each month (UTC{1})', profile.reset_day, profile.reset_day > 28 ? tr('，短月取月末', ', or on the last day of shorter months') : '')
  const limit = profile.traffic_limit_bytes
  // --- 字节数可能超过 JS 精确整数范围。服务端仍提示预警时，进度不能被舍入为已耗尽 ---
  const ceiling = profile.alerts?.some(alert => alert.code === 'quota_warning') ? 99.9 : 100
  const usedPct = limit > 0 ? Math.min(ceiling, (profile.traffic_used_bytes / limit) * 100) : 0
  return { canImport, usedPct, resetLabel }
}
