import { useState } from 'react'
import { CalendarPlus, Copy, FileDown, QrCode, RefreshCw, RotateCcw } from 'lucide-react'
import { apiFetch, formatBytes, formatLimitSpeed, formatShortDate } from '@shared/format'
import { Modal } from '@shared/Modal'
import { SkinSelect } from '@shared/SkinSelect'
import { useCopyWithToast } from '@shared/useScopedCopy'
import { SubscriptionDelivery } from '../components/SubscriptionDelivery'
import type { PlanModel, ToastFn, UserSummary } from '../types'
import { planLimitDraft, userLimitFields } from './planLimits'
import type { UserAction } from './userActions'
import { saveUserEdit } from './userForm'
import { useUserSubmit } from './useUserSubmit'

// --- 列表入口与面板切换共用名称和顺序 ---
export const userSections = [
  { id: 'subscription', label: '订阅二维码', Icon: QrCode, hint: '查看各客户端二维码、复制链接或导出节点' },
  { id: 'plan', label: '套餐与续期', Icon: CalendarPlus, hint: '换套餐、延长有效期或调整个人额度' },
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
  const plan = plans.find(p => p.ID === planId)
  const { saving, submit, close } = useUserSubmit(onClose, notify, async () => {
    const changedPlan = planId !== user.plan_id
    if (changedPlan && !plan) throw new Error('请选择当前可用的套餐')
    const patch = { plan_id: changedPlan ? planId : undefined, ...userLimitFields(limits, initialLimits) }
    if (!(await saveUserEdit(user.id, patch))) {
      notify('套餐和个人额度没有变化')
      return
    }
    notify('套餐与个人额度已保存')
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
      maxWidthClass="max-w-2xl"
      onClose={() => { if (!busy) close() }}
      hideCloseButton={locked}
    >
      <div inert={locked} className="space-y-5">
        <div className="flex rounded-2xl m-subtle p-1 gap-1" role="group" aria-label="管理内容">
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
        {loadError ? (
          <div role="alert" className="text-sm flex gap-2 items-center justify-between">
            用户信息刷新失败，请重新读取最新状态。
            <button type="button" className="m-subtle px-3 py-2 rounded-lg" onClick={() => void reload()}>重新加载</button>
          </div>
        ) : tab === 'subscription' ? (
          <>
            {warning && <p className="m-amber-pill text-[13px] rounded-xl p-3">{warning}</p>}
            <div hidden={busy}>
              <SubscriptionDelivery username={user.username} url={user.sub_url} transportAllowed={user.sub_transport_allowed} notify={notify} />
            </div>
            {busy && <p role="status" className="text-sm m-muted">正在核对订阅链接…</p>}
            <SubscriptionExtras user={user} notify={notify} onReset={() => onAction({ action: 'reset_link' })} />
          </>
        ) : (
          <div className="space-y-5 text-sm">
            <section className="space-y-2.5">
              <div className="flex items-center gap-2 justify-between flex-wrap">
                <h3 className="font-semibold">延长有效期</h3>
                <span className="m-muted text-[13px]">{user.expire_at ? formatShortDate(user.expire_at) : '当前永久有效'}</span>
              </div>
              <div className="flex gap-2 flex-wrap">
                <RenewalButtons disabled={locked} onRenew={days => onAction({ action: 'renew_days', days, single: true })} />
                {user.expire_at && (
                  <button type="button" className="px-3 py-2 m-subtle rounded-xl text-[13px] cursor-pointer" onClick={() => onAction({ action: 'never_expire' })}>
                    设为永久
                  </button>
                )}
              </div>
              <p className="text-xs m-muted leading-relaxed">
                {user.expire_at ? '点选天数直接续期，已过期的从今天算。' : '选择天数会把永久有效改为限时有效。'}
                续期不会清空已用流量。
              </p>
            </section>
            <form onSubmit={submit} className="border-t m-border pt-4 space-y-3.5">
              <div>
                <h3 className="font-semibold mb-2">更换套餐</h3>
                <SkinSelect
                  value={planId}
                  onChange={v => setSelectedPlan(Number(v))}
                  options={plans.map(p => ({ value: p.ID, label: p.Name }))}
                  testId="user-edit-plan"
                  ariaLabel="选择套餐"
                  className="w-full"
                />
                {plan && (
                  <p className="mt-2 text-[13px] m-muted">
                    套餐默认 · {plan.TrafficLimitBytes ? formatBytes(plan.TrafficLimitBytes) + ' 流量' : '不限流量'} · {formatLimitSpeed(plan.SpeedLimitKbps, '每节点 ')}
                    {plan.Description && <span className="block mt-1 break-words">{plan.Description}</span>}
                  </p>
                )}
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <label>
                  <span className="block mb-1.5">个人流量额度 (GB)</span>
                  <input className="m-input w-full" type="number" min={0} step="any" value={limits.quotaGB}
                    onChange={e => setLimits({ ...limits, quotaGB: e.target.value })} placeholder="跟随套餐" />
                </label>
                <label>
                  <span className="block mb-1.5">个人限速 (Mbps)</span>
                  <input className="m-input w-full" type="number" min={0} step="0.001" value={limits.speedMbps}
                    onChange={e => setLimits({ ...limits, speedMbps: e.target.value })} placeholder="跟随套餐" />
                </label>
              </div>
              <p className="text-xs m-muted leading-relaxed">留空跟随套餐，填 0 表示不限。更换套餐会保留个人设置和到期时间。</p>
              <div className="flex justify-end">
                <button type="submit" disabled={locked} className="m-cocoa rounded-xl px-4 py-2.5 font-semibold cursor-pointer">
                  {saving ? '正在保存…' : '保存套餐与额度'}
                </button>
              </div>
            </form>
            <div className="flex flex-wrap items-center justify-between gap-2 pt-3 border-t m-border text-[13px]">
              <span>本周期已用 {formatBytes(user.traffic_used_bytes)}</span>
              <button type="button" className="inline-flex items-center gap-1.5 m-subtle px-3 py-2 rounded-xl cursor-pointer" onClick={() => onAction({ action: 'reset_traffic' })}>
                <RotateCcw size={15} />清空已用流量
              </button>
            </div>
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
