import { tr } from '../../../shared/language.ts'
export interface CertExpiryBadge {
  label: string
  className: string
  expired: boolean
  missing: boolean
}

/** 根据后端精确到期状态与日期生成证书有效期标签，避免不足 1 天或日期缺失误报“已过期”。 */
export function formatCertExpiryBadge(cert: {
  status?: string
  not_after?: string
  days_left?: number
}): CertExpiryBadge {
  const notAfter = String(cert.not_after || '').trim()
  if (!notAfter) {
    return {
      label: tr('未记录到期', 'No expiry recorded'),
      className: 'm-subtle m-muted',
      expired: false,
      missing: true,
    }
  }
  if (cert.status === 'expired') {
    return {
      label: tr('已过期', 'Expired'),
      className: 'bg-red-500/15 text-red-600',
      expired: true,
      missing: false,
    }
  }
  const days = Number(cert.days_left || 0)
  if (days <= 0) {
    return {
      label: tr('不足 1 天', 'Less than 1 day'),
      className: 'bg-red-500/15 text-red-600',
      expired: false,
      missing: false,
    }
  }
  return {
    label: tr('剩余 {0} 天', '{0} days left', days),
    className: days <= 7 ? 'bg-red-500/15 text-red-600' : days <= 25 ? 'm-amber-pill' : 'm-teal-pill',
    expired: false,
    missing: false,
  }
}
