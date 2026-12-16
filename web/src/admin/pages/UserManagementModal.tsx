import { canDiagnose } from '../permissions'
import { useAccess } from '../adminRole'
import { tr } from '../../shared/language.ts'
import { lineSummary, SubscriptionAvailability, usePlanImpact } from '@shared/SubscriptionAvailability'
import { useState } from 'react'
import { portal, PortalUsage } from '@shared/PortalUsage'
import { UserDiagnosis } from './ServiceHealth'
import { ChartColumn, CalendarPlus, Copy, FileDown, QrCode, RefreshCw, RotateCcw } from 'lucide-react'
import { ApiHTTPError, apiFetch, formatBytes, formatLimitSpeed, formatShortDate } from '@shared/format'
import { Modal } from '@shared/Modal'
import { SkinSelect } from '@shared/SkinSelect'
import { useCopyWithToast } from '@shared/useScopedCopy'
import { SubscriptionDelivery } from '../components/SubscriptionDelivery'
import type { PlanModel, ToastFn, UserSummary } from '../types'
import { BYTES_PER_GB, KBPS_PER_MBPS, planLimitDraft, userLimitFields } from './planLimits'
import { renewalSnapshot, type UserAction } from './userActions'
import { previewPlanTerm, termTime, unchangedTerm } from './userPlanTerm'
import { useConfirm } from '@shared/ConfirmDialog'
import { saveUserEdit } from './userForm'
import { useUserSubmit } from './useUserSubmit'

// --- 列表入口与面板切换共用名称和顺序 ---
export const userSections = [
  { id: 'subscription', short: tr('二维码', 'QR code'), label: tr('订阅二维码', 'Subscription QR code'), Icon: QrCode, hint: tr('查看各客户端二维码、复制链接或导出节点', 'View client QR codes, copy links or export nodes') },
  { id: 'plan', short: tr('套餐', 'Plan'), label: tr('套餐与续期', 'Plan & renewal'), Icon: CalendarPlus, hint: tr('换套餐、延长有效期或调整个人额度', 'Change plans, extend access or set individual limits') },
  { id: 'usage', short: tr('用量', 'Usage'), label: tr('记录与诊断', 'History & diagnostics'), Icon: ChartColumn, hint: tr('排查线路异常，查看每天用过的线路', 'Troubleshoot routes and view daily route usage') },
] as const

export type UserTab = typeof userSections[number]['id']

interface Props {
  user: UserSummary
  initialTab: UserTab
  plans: PlanModel[]
  notify: ToastFn
  busy: boolean
  loadError: boolean
  reload: () => Promise<void>
  onAction: (action: UserAction) => Promise<void>
  onClose: () => void
}

/** 快速续期列表与个人面板共用同一组期限。 */
export function RenewalButtons({ disabled, onRenew }: { disabled: boolean; onRenew: (days: number) => void }) {
  return (
    <>
      {[30, 60, 90, 365].map(days => (
        <button
          type="button"
          key={days}
          disabled={disabled}
          onClick={() => onRenew(days)}
          className="px-3 py-2 rounded-xl m-rose-pill text-[13px] font-medium hover:opacity-85 cursor-pointer disabled:opacity-50"
        >
          +{days} {tr('天', 'days')}
        </button>
      ))}
    </>
  )
}

/** 面板按用户 ID 保持打开。续期或重置链接后，展示刷新返回的当前用户。 */
export function UserManagementModal({ user, initialTab, plans, notify, busy, loadError, reload, onAction, onClose }: Props) {
  const access = useAccess()
  const [tab, setTab] = useState(initialTab)
  const [selectedPlan, setSelectedPlan] = useState<number>()
  const planId = selectedPlan ?? user.plan_id
  const [initialLimits] = useState(() => planLimitDraft(user.traffic_limit_override, user.speed_limit_override))
  const [limits, setLimits] = useState(initialLimits)
  const [term, setTerm] = useState(unchangedTerm)
  const confirm = useConfirm()
  const plan = plans.find(p => p.ID === planId)
  const changedPlan = planId !== user.plan_id
  const impact = usePlanImpact(tab === 'plan' && changedPlan ? user.id : undefined, planId)
  const nextQuota = limits.quotaGB === '' ? plan?.TrafficLimitBytes : Math.round(Number(limits.quotaGB) * BYTES_PER_GB)
  const nextSpeed = limits.speedMbps === '' ? plan?.SpeedLimitKbps : Math.round(Number(limits.speedMbps) * KBPS_PER_MBPS)
  const overQuota = !!nextQuota && user.traffic_used_bytes >= nextQuota
  const preview = plan && previewPlanTerm(user, plan, term)
  const { saving, submit, close } = useUserSubmit(onClose, notify, async () => {
    if (!plan || !preview) throw new Error(tr('请选择当前可用的套餐', 'Select an available plan'))
    if (preview.error) throw new Error(preview.error)
    const { expiry, result } = preview
    const warnings: string[] = []
    if (changedPlan) {
      if (!impact?.data) throw new Error(impact?.error || tr('正在核对套餐线路', 'Checking plan routes'))
      if (impact.data.total === 0) warnings.push(tr('新套餐没有可用线路。', 'The new plan has no available routes.'))
      if (impact.data.removed?.length) warnings.push(tr('将移除 {0} 条线路。', '{0} routes will be removed.', impact.data.removed.length))
    }
    if (overQuota && (changedPlan || limits.quotaGB !== initialLimits.quotaGB)) warnings.push(tr('当前用量已达到新额度，保存后会暂停服务。', 'Usage has reached the new quota. Saving will pause service.'))
    if (preview.term && !user.enabled) warnings.push(tr('续期会重新启用这个账号。', 'Renewal will enable this account again.'))
    if (preview.term && result !== null && (expiry === null || result < expiry)) {
      warnings.push(tr('这会将{0}改为 {1}。', 'This will change {0} to {1}.', expiry === null ? tr('永久有效', 'Never expires') : tr('原到期时间', 'Original expiry'), termTime(result)))
    }
    if (changedPlan && result !== null && result <= Date.now()) warnings.push(tr('目标套餐已过期，切换后将无法使用。', 'The target plan has expired. Service will be unavailable after switching.'))
    if (warnings.length && !(await confirm({ title: tr('确认保存「{0}」', 'Save “{0}”?', plan.Name), message: warnings.join(''), confirmLabel: tr('确认保存', 'Confirm save') }))) return
    const patch = {
      plan_id: changedPlan ? planId : undefined,
      expected_default_expire_days: changedPlan && user.plan_expiries?.[planId] === undefined ? plan.DefaultExpireDays : undefined,
      plan_term: preview.term,
      expected_renewals: changedPlan || preview.term ? renewalSnapshot([user]) : undefined,
      ...userLimitFields(limits, initialLimits),
    }
    try {
      if (!(await saveUserEdit(user.id, patch))) {
        notify(tr('套餐、有效期和个人额度没有变化', 'No changes to plan, expiry or individual limits'))
        return
      }
      notify(tr('套餐设置已保存', 'Plan settings saved'))
    } catch (err) {
      if (err instanceof ApiHTTPError && err.status !== 409) throw err
      // --- 状态冲突或回包丢失，重新加载后再核对，防止旧草稿重复加天数 ---
      onClose()
      await reload()
      throw err
    }
    onClose()
    await reload()
  })
  const locked = busy || saving

  const warning = !user.enabled ? tr('账号已停用，请先在用户列表启用账号。', 'Account disabled. Enable it in the user list first.')
    : !user.sub_enabled ? tr('个人订阅已关闭，请在编辑用户时开启订阅。', 'Subscription disabled. Edit the user to enable it.')
    : user.expire_at && Date.parse(user.expire_at) <= Date.now() ? tr('账号已到期，请先到「套餐与续期」延长有效期。', 'Account expired. Extend access under Plan & renewal first.')
    : ''

  return (
    <Modal
      open
      title={<span className="text-base break-all">{user.username}</span>}
      subtitle={<span className="text-[13px] break-words">{user.plan_name || tr('未绑定套餐', 'No plan assigned')} · {formatShortDate(user.expire_at)}</span>}
      maxWidthClass="max-w-2xl h-[min(90dvh,43rem)]"
      onClose={() => { if (!busy) close() }}
      hideCloseButton={locked}
    >
      <div inert={locked} className="flex h-full min-h-0 flex-col gap-4">
        <div className="flex shrink-0 rounded-2xl m-subtle p-1 gap-1" role="group" aria-label={tr('管理内容', 'Manage')}>
          {userSections.map(({ id, label, short, Icon }) => (
            <button
              type="button"
              key={id}
              aria-pressed={tab === id}
              onClick={() => setTab(id)}
              className={`inline-flex min-w-0 flex-1 flex-col sm:flex-row items-center justify-center gap-1 sm:gap-1.5 px-1 py-2.5 text-xs sm:text-sm font-semibold rounded-xl cursor-pointer ${tab === id ? 'm-cocoa' : 'm-muted'}`}
            >
              <Icon size={16} />
              <span className="sm:hidden">{short}</span>
              <span className="hidden sm:inline">{id === 'usage' && !canDiagnose(access) ? tr('用量记录', 'Usage history') : label}</span>
            </button>
          ))}
        </div>
        <div key={tab} className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain -mx-2 px-2 pb-1 [scrollbar-gutter:stable]">
          {loadError ? (
            <div role="alert" className="text-sm flex gap-2 items-center justify-between">
              {tr('用户信息刷新失败，请重新读取最新状态。', 'Couldn\'t refresh user details. Reload the current status.')}
              <button type="button" className="m-subtle px-3 py-2 rounded-lg" onClick={() => void reload()}>{tr('重新加载', 'Reload')}</button>
            </div>
          ) : tab === 'subscription' ? (
            <>
              {warning && <p className="m-amber-pill text-[13px] rounded-xl p-3">{warning}</p>}
              <div hidden={busy}>
                <SubscriptionDelivery userID={user.id} username={user.username} url={user.sub_url} transportAllowed={user.sub_transport_allowed} notify={notify} />
              </div>
              {busy && <p role="status" className="text-sm m-muted">{tr('正在核对订阅链接…', 'Checking subscription link…')}</p>}
              <SubscriptionExtras user={user} notify={notify} onReset={() => onAction({ action: 'reset_link' })} />
            </>
          ) : tab === 'usage' ? (
            <div className="space-y-6">
              {canDiagnose(access) && <UserDiagnosis id={user.id} />}
              <PortalUsage key={user.id} userID={user.id} access={access.nodes ? portal.trend | portal.lines : portal.trend} />
            </div>
          ) : (
            <form id="user-plan-form" onSubmit={submit} className="space-y-4 text-sm">
              <section className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="font-semibold">{tr('绑定套餐', 'Assign plan')}</h3>
                  {plan && <span className="m-muted text-xs">{tr('默认有效期 ·', 'Default duration ·')} {plan.DefaultExpireDays ? tr('{0} 天', '{0} days', plan.DefaultExpireDays) : tr('永久', 'Permanent')}</span>}
                </div>
                <SkinSelect
                  value={planId}
                  onChange={v => {
                    if (Number(v) !== planId) {
                      setSelectedPlan(Number(v))
                      setTerm(unchangedTerm)
                    }
                  }}
                  options={plans.map(p => ({ value: p.ID, label: p.Name }))}
                  testId="user-edit-plan"
                  ariaLabel={tr('选择套餐', 'Choose plan')}
                  className="w-full"
                />
                {plan && (
                  <p className="text-xs m-muted break-words">
                    {plan.TrafficLimitBytes ? formatBytes(plan.TrafficLimitBytes) + tr(' 流量', ' Traffic') : tr('不限流量', 'Unlimited traffic')} · {formatLimitSpeed(plan.SpeedLimitKbps, tr('每节点 ', 'Per node '))}
                    {plan.Description && <span className="ml-2">{plan.Description}</span>}
                  </p>
                )}
              </section>

              {preview && (
                <section className="border-t m-border pt-3 space-y-2.5">
                  <div className="flex items-center justify-between flex-wrap gap-1">
                    <h3 className="font-semibold">{tr('套餐有效期', 'Plan duration')}</h3>
                    <span className="m-muted text-xs tabular-nums">{preview.source} · {termTime(preview.expiry)}</span>
                  </div>
                  <div className="grid min-[435px]:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] gap-3">
                    <label className="min-w-0">
                      <span className="block mb-1 text-xs m-muted">{tr('起算日期（可选）', 'Start date (optional)')}</span>
                      <input type="date" className="m-input w-full min-w-0" value={term.start} min="0001-01-01" max="9999-12-31"
                        onChange={e => setTerm({ ...term, start: e.target.value, permanent: false })} />
                    </label>
                    <label className="min-w-0">
                      <span className="block mb-1 text-xs m-muted">{tr('增加天数', 'Days to add')}</span>
                      <input type="number" className="m-input w-full min-w-0" min={1} max={36500} step={1} value={term.days}
                        placeholder={term.permanent ? tr('永久', 'Permanent') : tr('输入天数', 'Enter days')}
                        onChange={e => setTerm({ ...term, days: e.target.value, permanent: false })} />
                    </label>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <RenewalButtons disabled={locked} onRenew={days => setTerm(prev => ({
                      ...prev, days: String(Number(prev.days) + days), permanent: false,
                    }))} />
                    <button type="button" aria-pressed={term.permanent} onClick={() => setTerm({ ...unchangedTerm, permanent: true })}
                      className={`px-3 py-2 text-[13px] rounded-xl cursor-pointer ${term.permanent ? 'm-cocoa' : 'm-subtle'}`}>{tr('永久', 'Permanent')}</button>
                    <button type="button" className="px-2 py-2 ml-auto m-muted text-xs cursor-pointer hover:underline"
                      onClick={() => setTerm(unchangedTerm)}>{tr('重置', 'Reset')}</button>
                  </div>
                  <p className="text-xs m-muted leading-relaxed">
                    {term.start ? tr('从所选日期的本地零点起算。保存后立即可用，不会等到起算日。', 'Count from local midnight on the selected date. Access starts immediately on save, even before that date.')
                      : tr('起算日留空时从到期日顺延，已过期或永久套餐从现在算。天数可叠加。', 'Leave blank to extend from the expiry date. Expired or permanent plans start from now. Days add up.')}
                  </p>
                </section>
              )}
              <div className="border-t m-border pt-3 space-y-2">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <label>
                    <span className="block mb-1 text-xs m-muted">{tr('个人流量额度 (GB)', 'Individual quota (GB)')}</span>
                    <input className="m-input w-full" type="number" min={0} step="any" value={limits.quotaGB}
                      onChange={e => setLimits({ ...limits, quotaGB: e.target.value })} placeholder={tr('跟随套餐', 'Use plan settings')} />
                  </label>
                  <label>
                    <span className="block mb-1 text-xs m-muted">{tr('个人限速 (Mbps)', 'Individual speed limit (Mbps)')}</span>
                    <input className="m-input w-full" type="number" min={0} step="0.001" value={limits.speedMbps}
                      onChange={e => setLimits({ ...limits, speedMbps: e.target.value })} placeholder={tr('跟随套餐', 'Use plan settings')} />
                  </label>
                </div>
                <p className="text-xs m-muted">{tr('留空跟随套餐，填 0 表示不限。换套餐和手动续期保留用量。', 'Leave blank to use plan settings or enter 0 for unlimited. Plan changes and manual renewals keep usage.')}{plan?.ExpireAction === 'auto_renew' && tr('到期自动续期会清零用量。', ' Automatic renewal at expiry resets usage.')}</p>
              </div>
              {changedPlan && plan && (
                <section className="m-subtle rounded-xl p-4 space-y-2 text-[13px] leading-relaxed">
                  <h3 className="font-semibold text-sm">{tr('切换后 ·', 'After change ·')} {plan.Name}</h3>
                  <p>{tr('流量', 'Traffic')}　{user.traffic_limit_bytes ? formatBytes(user.traffic_limit_bytes) : tr('不限', 'Unlimited')} → {nextQuota ? formatBytes(nextQuota) : tr('不限', 'Unlimited')}
                    {limits.quotaGB !== '' && tr('（个人设置）', '(Individual setting)')}　{overQuota && <strong className="m-amber-pill">{tr('已达新上限', 'New limit reached')}</strong>}</p>
                  <p>{tr('速度', 'Speed')}　{formatLimitSpeed(user.speed_limit_kbps, '')} → {formatLimitSpeed(nextSpeed ?? 0, '')}
                    {limits.speedMbps !== '' && tr('（个人设置）', '(Individual setting)')}</p>
                  <p>{tr('连接', 'Connections')}　{plan.MaxConnections || tr('不限', 'Unlimited')}　{tr('在线 IP', 'Active IPs')}　{plan.MaxOnlineIPs || tr('不限', 'Unlimited')}</p>
                  <SubscriptionAvailability data={impact?.data?.availability} error={impact?.error} />
                  {impact?.data && <div className="space-y-1 break-words">
                    <p>{impact.data.reset_day ? tr('每月 {0} 日重置，短月取月末', 'Resets on day {0} each month, or on the last day of shorter months', impact.data.reset_day) : tr('不按月重置', 'No monthly reset')}</p>
                    <p>{tr('新增', 'Added')}　{impact.data.added?.join('、') || tr('无', 'None')}</p>
                    <p>{tr('移除', 'Removed')}　{impact.data.removed?.join('、') || tr('无', 'None')}</p>
                    {impact.data.limited && <p>{tr('另有单线限制', 'Route limits also apply')}　{lineSummary(impact.data)}</p>}
                  </div>}
                </section>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2 text-[13px]">
                <span>{tr('本周期已用', 'Used this cycle')} {formatBytes(user.traffic_used_bytes)}</span>
                <button type="button" className="inline-flex items-center gap-1.5 m-subtle px-3 py-2 rounded-xl cursor-pointer" onClick={() => onAction({ action: 'reset_traffic' })}>
                  <RotateCcw size={15} />{tr('清空已用流量', 'Clear usage')}
                </button>
              </div>
            </form>
          )}
        </div>
        {tab === 'plan' && !loadError && (
          <div className="flex shrink-0 items-center justify-between gap-2 pt-3 border-t m-border">
            <div className="min-w-0" aria-live="polite">
              <p className="text-xs m-muted">{tr('保存后到期时间', 'Expiry after saving')}</p>
              {preview?.error ? <p role="alert" className="text-xs text-red-500">{preview.error}</p> :
                <p className="tabular-nums text-sm font-semibold">{preview ? termTime(preview.result) : tr('请选择套餐', 'Select a plan')}</p>}
            </div>
            <button type="submit" form="user-plan-form" disabled={locked || !preview || !!preview.error || (changedPlan && !impact?.data)}
              className="m-cocoa rounded-xl px-4 py-2.5 shrink-0 font-semibold text-sm cursor-pointer disabled:opacity-50">
              {saving ? tr('正在保存…', 'Saving…') : tr('保存设置', 'Save settings')}
            </button>
          </div>
        )}
      </div>
    </Modal>
  )
}

type NodeExport = { base64: string; count: number }

// --- 手动导出只在点击时获取，不随每次打开二维码请求节点信息 ---
function SubscriptionExtras({ user, notify, onReset }: Pick<Props, 'user' | 'notify'> & { onReset: () => void }) {
  const [exported, setExported] = useState<NodeExport | null>(null)
  const [loading, setLoading] = useState(false)
  const copyText = useCopyWithToast(user.sub_url, notify)

  const showNodes = async () => {
    if (exported) {
      setExported(null)
      return
    }
    setLoading(true)
    try {
      setExported(await apiFetch<NodeExport>(`./api/users/${user.id}/uris`))
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('获取节点失败', 'Couldn\'t load nodes'), 'err')
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="space-y-3 pt-4 border-t m-border text-[13px]">
      <div className="flex flex-wrap gap-2 items-center">
        <button type="button" className="inline-flex items-center gap-1.5 m-subtle rounded-xl px-3 py-2 cursor-pointer" onClick={() => copyText(user.user_portal_url, tr('已复制用户中心地址', 'User portal address copied'))}>
          <Copy size={15} />{tr('复制用户中心地址', 'Copy user portal address')}
        </button>
        <button type="button" className="inline-flex items-center gap-1.5 m-subtle rounded-xl px-3 py-2 cursor-pointer" disabled={loading} onClick={showNodes}>
          <FileDown size={15} />{loading ? tr('读取中…', 'Reading…') : exported ? tr('收起节点', 'Hide nodes') : tr('导出节点', 'Export nodes')}
        </button>
        <button type="button" className="inline-flex items-center gap-1.5 sm:ml-auto px-2 py-2 cursor-pointer" style={{ color: 'var(--m-danger)' }} onClick={onReset}>
          <RefreshCw size={15} />{tr('重置订阅链接', 'Reset subscription link')}
        </button>
      </div>
      {exported && (
        <div className="space-y-2">
          <div className="flex items-center justify-between">
            <span>{tr('当前共', 'Total:')} {exported.count} {tr('个节点，导出后不会自动更新。', 'nodes. Exported nodes do not update automatically.')}</span>
            {exported.base64 && <button type="button" className="underline" onClick={() => copyText(exported.base64, tr('已复制节点内容', 'Node details copied'))}>{tr('复制 Base64', 'Copy Base64')}</button>}
          </div>
          {exported.base64 && <textarea readOnly rows={4} aria-label={tr('节点内容', 'Node details')} className="m-input w-full font-mono text-xs" value={exported.base64} />}
        </div>
      )}
    </div>
  )
}
