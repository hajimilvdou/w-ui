import assert from 'node:assert/strict'
import test from 'node:test'
import { formatCertExpiryBadge } from '../src/admin/pages/certs/certExpiry.ts'

test('缺失到期时间不显示已过期', () => {
  const b = formatCertExpiryBadge({ status: 'unknown', not_after: '', days_left: 0 })
  assert.equal(b.missing, true)
  assert.equal(b.expired, false)
  assert.equal(b.label, '未记录到期')
})

test('已过期与不足 1 天（1 秒 / 12 小时）区分显示', () => {
  const expired = formatCertExpiryBadge({ status: 'expired', not_after: '2026-06-10', days_left: 0 })
  assert.equal(expired.expired, true)
  assert.equal(expired.label, '已过期')

  const underOneDay = formatCertExpiryBadge({ status: 'expiring', not_after: '2026-06-11', days_left: 0 })
  assert.equal(underOneDay.expired, false)
  assert.equal(underOneDay.label, '不足 1 天')
})

test('24 小时、15 天及 15 天以上展示一致的剩余天数与色阶', () => {
  assert.equal(formatCertExpiryBadge({ status: 'expiring', not_after: '2026-06-11', days_left: 1 }).label, '剩余 1 天')
  assert.equal(formatCertExpiryBadge({ status: 'expiring', not_after: '2026-06-25', days_left: 15 }).className, 'm-amber-pill')
  assert.equal(formatCertExpiryBadge({ status: 'active', not_after: '2026-09-01', days_left: 83 }).className, 'm-teal-pill')
})
