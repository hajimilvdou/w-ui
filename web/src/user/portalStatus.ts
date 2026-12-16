import { english, tr } from '../shared/language.ts'

export interface UserAlertBanner {
  level: 'warning' | 'critical' | 'info'
  code: string
  title: string
  message: string
  days_left?: number
  expires_on?: string
  pct?: number
  https_required?: boolean
}

// --- 后端按业务条件生成提醒。按状态码显示英文，不解析中文句子或重新判定到期。 ---
export function portalAlert(alert: UserAlertBanner, profile: { auto_renew: boolean; monthly_reset_enabled?: boolean }) {
  if (!english) return alert
  switch (alert.code) {
    case 'sub_disabled':
      return { title: 'Subscription updates paused', message: 'Contact your administrator to resume updates for your existing nodes.' }
    case 'sub_unavailable':
      return { title: 'Subscription unavailable', message: alert.https_required
        ? 'Open the user portal over HTTPS to get your subscription, or contact your administrator.'
        : 'Your administrator has paused subscription delivery. Try again later.' }
    case 'expired':
      return { title: 'Subscription expired', message: profile.auto_renew
        ? 'Automatic renewal is pending. Refresh later or contact your administrator.'
        : 'Contact your administrator to renew your subscription.' }
    case 'expiring_soon': {
      const days = alert.days_left
      const advice = profile.auto_renew ? 'Automatic renewal will reset your usage.' : 'Contact your administrator to renew.'
      return { title: 'Subscription expiring soon', message: `${days} ${days === 1 ? 'day' : 'days'} left (expires ${alert.expires_on} UTC). ${advice}` }
    }
    case 'quota_exceeded':
      return { title: 'Data allowance used up', message: profile.monthly_reset_enabled
        ? 'Wait for the next reset or contact your administrator for more data.'
        : 'This plan does not reset monthly. Contact your administrator for more data.' }
    case 'quota_warning':
      return { title: 'Data usage alert', message: `You have used ${alert.pct}% of your allowance this cycle.` }
    default:
      return alert
  }
}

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
