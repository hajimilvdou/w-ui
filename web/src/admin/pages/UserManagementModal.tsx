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
  { id: 'subscription', label: '订阅二维码', Icon: QrCode, hint: '查看各客户端二维码、复制链接或导出节点' },
  { id: 'plan', label: '套餐与续期', Icon: CalendarPlus, hint: '换套餐、延长有效期或调整个人额度' },
  { id: 'usage', label: '记录与诊断', Icon: ChartColumn, hint: '排查线路异常，查看每天用过的线路' },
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
          +{days} 天
        </button>
      ))}
    </>
  )
}

/** 面板按用户 ID 保持打开。续期或重置链接后，展示刷新返回的当前用户。 */
export function UserManagementModal({ user, initialTab, plans, notify, busy, loadError, reload, onAction, onClose }: Props) {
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
    if (!plan || !preview) throw new Error('请选择当前可用的套餐')
    if (preview.error) throw new Error(preview.error)
    const { expiry, result } = preview
    const warnings: string[] = []
    if (changedPlan) {
      if (!impact?.data) throw new Error(impact?.error || '正在核对套餐线路')
      if (impact.data.total === 0) warnings.push('新套餐没有可用线路。')
      if (impact.data.removed?.length) warnings.push(`将移除 ${impact.data.removed.length} 条线路。`)
    }
    if (overQuota && (changedPlan || limits.quotaGB !== initialLimits.quotaGB)) warnings.push('当前用量已达到新额度，保存后会暂停服务。')
    if (preview.term && !user.enabled) warnings.push('续期会重新启用这个账号。')
    if (preview.term && result !== null && (expiry === null || result < expiry)) {
      warnings.push(`这会将${expiry === null ? '永久有效' : '原到期时间'}改为 ${termTime(result)}。`)
    }
    if (changedPlan && result !== null && result <= Date.now()) warnings.push('目标套餐已过期，切换后将无法使用。')
    if (warnings.length && !(await confirm({ title: `确认保存「${plan.Name}」`, message: warnings.join(''), confirmLabel: '确认保存' }))) return
    const patch = {
      plan_id: changedPlan ? planId : undefined,
      expected_default_expire_days: changedPlan && user.plan_expiries?.[planId] === undefined ? plan.DefaultExpireDays : undefined,
      plan_term: preview.term,
      expected_renewals: changedPlan || preview.term ? renewalSnapshot([user]) : undefined,
      ...userLimitFields(limits, initialLimits),
    }
    try {
      if (!(await saveUserEdit(user.id, patch))) {
        notify('套餐、有效期和个人额度没有变化')
        return
      }
      notify('套餐设置已保存')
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

  const warning = !user.enabled ? '账号已停用，请先在用户列表启用账号。'
    : !user.sub_enabled ? '个人订阅已关闭，请在编辑用户时开启订阅。'
    : user.expire_at && Date.parse(user.expire_at) <= Date.now() ? '账号已到期，请先到「套餐与续期」延长有效期。'
    : ''

  return (
    <Modal
      open
      title={<span className="text-base break-all">{user.username}</span>}
      subtitle={<span className="text-[13px] break-words">{user.plan_name || '未绑定套餐'} · {formatShortDate(user.expire_at)}</span>}
      maxWidthClass="max-w-2xl h-[min(90dvh,43rem)]"
      onClose={() => { if (!busy) close() }}
      hideCloseButton={locked}
    >
      <div inert={locked} className="flex h-full min-h-0 flex-col gap-4">
        <div className="flex shrink-0 rounded-2xl m-subtle p-1 gap-1" role="group" aria-label="管理内容">
          {userSections.map(({ id, label, Icon }) => (
            <button
              type="button"
              key={id}
              aria-pressed={tab === id}
              onClick={() => setTab(id)}
              className={`inline-flex flex-1 items-center justify-center gap-1.5 px-1 py-2.5 text-[13px] sm:text-sm font-semibold rounded-xl cursor-pointer ${tab === id ? 'm-cocoa' : 'm-muted'}`}
            >
              <Icon size={16} />{label}
            </button>
          ))}
        </div>
        <div key={tab} className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain -mx-2 px-2 pb-1 [scrollbar-gutter:stable]">
          {loadError ? (
            <div role="alert" className="text-sm flex gap-2 items-center justify-between">
              用户信息刷新失败，请重新读取最新状态。
              <button type="button" className="m-subtle px-3 py-2 rounded-lg" onClick={() => void reload()}>重新加载</button>
            </div>
          ) : tab === 'subscription' ? (
            <>
              {warning && <p className="m-amber-pill text-[13px] rounded-xl p-3">{warning}</p>}
              <div hidden={busy}>
                <SubscriptionDelivery userID={user.id} username={user.username} url={user.sub_url} transportAllowed={user.sub_transport_allowed} notify={notify} />
              </div>
              {busy && <p role="status" className="text-sm m-muted">正在核对订阅链接…</p>}
              <SubscriptionExtras user={user} notify={notify} onReset={() => onAction({ action: 'reset_link' })} />
            </>
          ) : tab === 'usage' ? (
            <div className="space-y-6">
              <UserDiagnosis id={user.id} />
              <PortalUsage key={user.id} userID={user.id} access={portal.trend | portal.lines} />
            </div>
          ) : (
            <form id="user-plan-form" onSubmit={submit} className="space-y-4 text-sm">
              <section className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="font-semibold">绑定套餐</h3>
                  {plan && <span className="m-muted text-xs">默认有效期 · {plan.DefaultExpireDays ? `${plan.DefaultExpireDays} 天` : '永久'}</span>}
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
                  ariaLabel="选择套餐"
                  className="w-full"
                />
                {plan && (
                  <p className="text-xs m-muted break-words">
                    {plan.TrafficLimitBytes ? formatBytes(plan.TrafficLimitBytes) + ' 流量' : '不限流量'} · {formatLimitSpeed(plan.SpeedLimitKbps, '每节点 ')}
                    {plan.Description && <span className="ml-2">{plan.Description}</span>}
                  </p>
                )}
              </section>

              {preview && (
                <section className="border-t m-border pt-3 space-y-2.5">
                  <div className="flex items-center justify-between flex-wrap gap-1">
                    <h3 className="font-semibold">套餐有效期</h3>
                    <span className="m-muted text-xs tabular-nums">{preview.source} · {termTime(preview.expiry)}</span>
                  </div>
                  <div className="grid grid-cols-[minmax(0,3fr)_minmax(0,2fr)] gap-3">
                    <label className="min-w-0">
                      <span className="block mb-1 text-xs m-muted">起算日期（可选）</span>
                      <input type="date" className="m-input w-full min-w-0" value={term.start} min="0001-01-01" max="9999-12-31"
                        onChange={e => setTerm({ ...term, start: e.target.value, permanent: false })} />
                    </label>
                    <label className="min-w-0">
                      <span className="block mb-1 text-xs m-muted">增加天数</span>
                      <input type="number" className="m-input w-full min-w-0" min={1} max={36500} step={1} value={term.days}
                        placeholder={term.permanent ? '永久' : '输入天数'}
                        onChange={e => setTerm({ ...term, days: e.target.value, permanent: false })} />
                    </label>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <RenewalButtons disabled={locked} onRenew={days => setTerm(prev => ({
                      ...prev, days: String(Number(prev.days) + days), permanent: false,
                    }))} />
                    <button type="button" aria-pressed={term.permanent} onClick={() => setTerm({ ...unchangedTerm, permanent: true })}
                      className={`px-3 py-2 text-[13px] rounded-xl cursor-pointer ${term.permanent ? 'm-cocoa' : 'm-subtle'}`}>永久</button>
                    <button type="button" className="px-2 py-2 ml-auto m-muted text-xs cursor-pointer hover:underline"
                      onClick={() => setTerm(unchangedTerm)}>重置</button>
                  </div>
                  <p className="text-xs m-muted leading-relaxed">
                    {term.start ? '从所选日期的本地零点起算。保存后立即可用，不会等到起算日。'
                      : '起算日留空时从到期日顺延，已过期或永久套餐从现在算。天数可叠加。'}
                  </p>
                </section>
              )}
              <div className="border-t m-border pt-3 space-y-2">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <label>
                    <span className="block mb-1 text-xs m-muted">个人流量额度 (GB)</span>
                    <input className="m-input w-full" type="number" min={0} step="any" value={limits.quotaGB}
                      onChange={e => setLimits({ ...limits, quotaGB: e.target.value })} placeholder="跟随套餐" />
                  </label>
                  <label>
                    <span className="block mb-1 text-xs m-muted">个人限速 (Mbps)</span>
                    <input className="m-input w-full" type="number" min={0} step="0.001" value={limits.speedMbps}
                      onChange={e => setLimits({ ...limits, speedMbps: e.target.value })} placeholder="跟随套餐" />
                  </label>
                </div>
                <p className="text-xs m-muted">留空跟随套餐，填 0 表示不限。换套餐和手动续期保留用量。{plan?.ExpireAction === 'auto_renew' && '到期自动续期会清零用量。'}</p>
              </div>
              {changedPlan && plan && (
                <section className="m-subtle rounded-xl p-4 space-y-2 text-[13px] leading-relaxed">
                  <h3 className="font-semibold text-sm">切换后 · {plan.Name}</h3>
                  <p>流量　{user.traffic_limit_bytes ? formatBytes(user.traffic_limit_bytes) : '不限'} → {nextQuota ? formatBytes(nextQuota) : '不限'}
                    {limits.quotaGB !== '' && '（个人设置）'}　{overQuota && <strong className="m-amber-pill">已达新上限</strong>}</p>
                  <p>速度　{formatLimitSpeed(user.speed_limit_kbps, '')} → {formatLimitSpeed(nextSpeed ?? 0, '')}
                    {limits.speedMbps !== '' && '（个人设置）'}</p>
                  <p>连接　{plan.MaxConnections || '不限'}　在线 IP　{plan.MaxOnlineIPs || '不限'}</p>
                  <SubscriptionAvailability data={impact?.data?.availability} error={impact?.error} />
                  {impact?.data && <div className="space-y-1 break-words">
                    <p>{impact.data.reset_day ? `每月 ${impact.data.reset_day} 日重置，短月取月末` : '不按月重置'}</p>
                    <p>新增　{impact.data.added?.join('、') || '无'}</p>
                    <p>移除　{impact.data.removed?.join('、') || '无'}</p>
                    {impact.data.limited && <p>另有单线限制　{lineSummary(impact.data)}</p>}
                  </div>}
                </section>
              )}
              <div className="flex flex-wrap items-center justify-between gap-2 text-[13px]">
                <span>本周期已用 {formatBytes(user.traffic_used_bytes)}</span>
                <button type="button" className="inline-flex items-center gap-1.5 m-subtle px-3 py-2 rounded-xl cursor-pointer" onClick={() => onAction({ action: 'reset_traffic' })}>
                  <RotateCcw size={15} />清空已用流量
                </button>
              </div>
            </form>
          )}
        </div>
        {tab === 'plan' && !loadError && (
          <div className="flex shrink-0 items-center justify-between gap-2 pt-3 border-t m-border">
            <div className="min-w-0" aria-live="polite">
              <p className="text-xs m-muted">保存后到期时间</p>
              {preview?.error ? <p role="alert" className="text-xs text-red-500">{preview.error}</p> :
                <p className="tabular-nums text-sm font-semibold">{preview ? termTime(preview.result) : '请选择套餐'}</p>}
            </div>
            <button type="submit" form="user-plan-form" disabled={locked || !preview || !!preview.error || (changedPlan && !impact?.data)}
              className="m-cocoa rounded-xl px-4 py-2.5 shrink-0 font-semibold text-sm cursor-pointer disabled:opacity-50">
              {saving ? '正在保存…' : '保存设置'}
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
      notify(err instanceof Error ? err.message : '获取节点失败', 'err')
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="space-y-3 pt-4 border-t m-border text-[13px]">
      <div className="flex flex-wrap gap-2 items-center">
        <button type="button" className="inline-flex items-center gap-1.5 m-subtle rounded-xl px-3 py-2 cursor-pointer" onClick={() => copyText(user.user_portal_url, '已复制用户中心地址')}>
          <Copy size={15} />复制用户中心地址
        </button>
        <button type="button" className="inline-flex items-center gap-1.5 m-subtle rounded-xl px-3 py-2 cursor-pointer" disabled={loading} onClick={showNodes}>
          <FileDown size={15} />{loading ? '读取中…' : exported ? '收起节点' : '导出节点'}
        </button>
        <button type="button" className="inline-flex items-center gap-1.5 sm:ml-auto px-2 py-2 cursor-pointer" style={{ color: 'var(--m-danger)' }} onClick={onReset}>
          <RefreshCw size={15} />重置订阅链接
        </button>
      </div>
      {exported && (
        <div className="space-y-2">
          <div className="flex items-center justify-between">
            <span>当前共 {exported.count} 个节点，导出后不会自动更新。</span>
            {exported.base64 && <button type="button" className="underline" onClick={() => copyText(exported.base64, '已复制节点内容')}>复制 Base64</button>}
          </div>
          {exported.base64 && <textarea readOnly rows={4} aria-label="节点内容" className="m-input w-full font-mono text-xs" value={exported.base64} />}
        </div>
      )}
    </div>
  )
}
