import { useOwner } from '@admin/adminRole'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  CheckSquare,
  Edit3,
  Plus,
  Search,
  Trash2,
  UserPlus,
} from 'lucide-react'
import { ApiHTTPError, apiFetch, formatBytes, formatLimitSpeed, formatNodeLimits, formatShortDate, formatSpeed } from '@shared/format'
import { SubscriptionDelivery } from '../components/SubscriptionDelivery'
import { prepareUserAction, userSelection, type UserAction } from './userActions'
import { createUser, enrollmentExpiry, saveUserEdit, userPassword, type CreatedUserInfo } from './userForm'
import { useConfirm } from '@shared/ConfirmDialog'
import { Modal } from '@shared/Modal'
import { TableSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { SkinMeterBar } from '@shared/StatusBlocks'
import { clearSwrCache, fetchSwr, readSwrCache } from '@shared/swrCache'
import { PlanModel, ToastFn, UserSummary } from '../types'
import { changedFields } from './planLimits'
import { RenewalButtons, UserManagementModal, userSections, type UserTab } from './UserManagementModal'
import { Administrators } from './Administrators'
import { portal } from '@shared/PortalUsage'
import { useCopyWithToast } from '@shared/useScopedCopy'
import { useUserSubmit } from './useUserSubmit'

function cachedList<T>(url: string): T[] | undefined {
  const rows = readSwrCache<T[]>(url)
  return Array.isArray(rows) ? rows : undefined
}

export const UsersPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const owner = useOwner()
  const [admins, setAdmins] = useState(false)
  const [portalURL, setPortalURL] = useState('')
  const copyPortal = useCopyWithToast(portalURL, notify)
  const confirm = useConfirm()
  const [users, setUsers] = useState<UserSummary[]>(() => cachedList<UserSummary>('./api/users') ?? [])
  const [plans, setPlans] = useState<PlanModel[]>(() => cachedList<PlanModel>('./api/plans') ?? [])
  const [loaded, setLoaded] = useState(() => !!cachedList('./api/users'))
  const [search, setSearch] = useState('')
  const [view, setView] = useState<'full' | 'renew'>('full')
  const [selectedIds, setSelectedIds] = useState(() => new Set<number>())
  const [batchPlanId, setBatchPlanId] = useState<number | null>(null)
  const [loadError, setLoadError] = useState(false)
  const loadSequence = useRef(0)
  const mounted = useRef(true)
  const writing = useRef(false)
  const [batchBusy, setBatchBusy] = useState(false)
  const [addOpen, setAddOpen] = useState(false)
  const [editing, setEditing] = useState<UserSummary | null>(null)
  const [panel, setPanel] = useState<{ id: number; tab: UserTab } | null>(null)
  const managedUser = panel && users.find(user => user.id === panel.id)
  const [createdInfo, setCreatedInfo] = useState<CreatedUserInfo | null>(null)

  const load = async (fresh = true) => {
    if (fresh) clearSwrCache(['./api/users', './api/plans'])
    if (!mounted.current) return
    const sequence = ++loadSequence.current
    try {
      const [list, catalog] = await Promise.all([
        fetchSwr<UserSummary[]>('./api/users'),
        fetchSwr<PlanModel[]>('./api/plans'),
      ])
      if (!mounted.current || sequence !== loadSequence.current) return
      if (!Array.isArray(list) || !Array.isArray(catalog)) {
        clearSwrCache(['./api/users', './api/plans'])
        throw new Error('用户或套餐列表格式无效')
      }
      const url = list[0]?.user_portal_url ?? (await apiFetch<{ url: string }>('./api/users/portal')).url
      if (!mounted.current || sequence !== loadSequence.current) return
      setPortalURL(url)
      setUsers(list)
      setPlans(catalog)
      const current = new Set(list.map(u => u.id))
      setSelectedIds(prev => new Set([...prev].filter(id => current.has(id))))
      setLoadError(false)
      setLoaded(true)
    } catch (err: any) {
      if (!mounted.current || sequence !== loadSequence.current) return
      setLoadError(true)
      if (err?.name !== 'AbortError') notify(err.message, 'err')
    }
  }

  useEffect(() => {
    mounted.current = true
    void load(false)
    return () => { mounted.current = false }
  }, [])

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return users
    return users.filter(u => [u.username, u.nickname, u.plan_name, u.remark].some(value => value.toLowerCase().includes(q)))
  }, [users, search])

  const { selected, visible, hidden } = useMemo(() => userSelection(users, filtered, selectedIds), [users, filtered, selectedIds])
  const allFilteredSelected = filtered.length > 0 && visible.length === filtered.length
  const batchPlan = batchPlanId === null ? plans[0] : plans.find(p => p.ID === batchPlanId)

  const toggleSelected = (rows: UserSummary[], checked: boolean) => {
    setSelectedIds(prev => {
      const next = new Set(prev)
      for (const row of rows) {
        if (checked) next.add(row.id)
        else next.delete(row.id)
      }
      return next
    })
  }

  const runAction = async (input: UserAction, single?: UserSummary) => {
    if (writing.current || loadError) return
    writing.current = true
    setBatchBusy(true)
    try {
      const request = prepareUserAction(input, single ? [single] : selected, single ? 0 : hidden)
      if (request.prompt && !(await confirm(request.prompt))) return
      if (!mounted.current) return
      try {
        await request.submit()
        notify(`已${request.label}`)
        if (input.action === 'delete') toggleSelected(selected, false)
      } finally {
        // --- 回包丢失也可能已经写入，请求结束后重新读取，禁止自动重试续期 ---
        await load()
      }
    } catch (err: any) {
      if (mounted.current) notify(err.message || '用户操作失败', 'err')
    } finally {
      writing.current = false
      if (mounted.current) setBatchBusy(false)
    }
  }

  const renew = (user: UserSummary, days: number) => runAction({ action: 'renew_days', days, single: true }, user)

  // U5: Provide an instant Undo button inside the stacked toast when toggling a user's enabled status.
  const toggleEnable = async (u: UserSummary) => {
    const prevEnabled = u.enabled
    const nextEnabled = !prevEnabled
    try {
      await apiFetch(`./api/users/${u.id}`, {
        method: 'PUT',
        body: JSON.stringify({ enabled: nextEnabled }),
      })
      notify(
        nextEnabled ? `已重新启用「${u.username}」` : `已停用「${u.username}」`,
        'ok',
        {
          label: '撤销',
          onClick: async () => {
            try {
              await apiFetch(`./api/users/${u.id}`, {
                method: 'PUT',
                body: JSON.stringify({ enabled: prevEnabled }),
              })
              notify(`已撤销对「${u.username}」的状态变更`)
              load()
            } catch (e: any) {
              notify(e.message || '撤销失败', 'err')
            }
          },
        }
      )
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteUser = async (u: UserSummary) => {
    const ok = await confirm({
      title: '删除用户',
      message: `确认删除用户「${u.username}」？将同步从所有节点剔除。`,
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    try {
      await apiFetch(`./api/users/${u.id}`, { method: 'DELETE' })
      notify('用户已删除')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="inline-flex items-center p-1 rounded-full m-card">
            <button
              aria-pressed={view === 'full'}
              onClick={() => setView('full')}
              className={`px-4 py-2 rounded-full text-sm font-medium cursor-pointer ${view === 'full' ? 'm-cocoa' : 'm-muted'}`}
            >
              全部用户
            </button>
            <button
              aria-pressed={view === 'renew'}
              onClick={() => setView('renew')}
              className={`px-4 py-2 rounded-full text-sm font-medium cursor-pointer ${view === 'renew' ? 'm-cocoa' : 'm-muted'}`}
            >
              快速续期
            </button>
          </div>
          <div className="relative">
            <Search className="w-3.5 h-3.5 m-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索用户名 / 备注 / 套餐..."
              aria-label="搜索用户、备注或套餐"
              className="m-input pl-9 w-full sm:w-64"
            />
          </div>
        </div>

        <div className="flex flex-wrap gap-2">
          {owner && <button className="m-subtle rounded-xl px-4 py-2.5 text-sm font-medium" onClick={() => setAdmins(true)}>管理员</button>}
          <button
          onClick={() => setAddOpen(true)}
          className="inline-flex items-center gap-1.5 px-4 py-2.5 rounded-xl m-cocoa text-sm font-medium shadow-sm cursor-pointer"
        >
          <Plus className="w-3.5 h-3.5" />
          新增用户
          </button>
        </div>
      </div>
      {admins && <Administrators notify={notify} close={() => setAdmins(false)} />}
      {portalURL && <div className="flex flex-wrap items-center gap-3 m-card px-4 py-3 text-sm">
        <strong>用户中心</strong>
        <a href={portalURL} target="_blank" rel="noreferrer" className="flex-1 break-all underline underline-offset-4">{portalURL}</a>
        <button className="m-subtle px-3 py-2 rounded-xl" onClick={() => void copyPortal(portalURL, '用户中心地址已复制')}>复制登录地址</button>
      </div>}

      {loadError && (
        <div role="alert" className="m-card p-4 flex items-center justify-between gap-3 text-xs">
          {loaded ? '用户列表刷新失败，续期、清空流量和批量操作前请重新加载。' : '用户或套餐列表加载失败。'}
          <button type="button" onClick={() => void load()} className="m-subtle px-3 py-1 rounded cursor-pointer">
            重新加载
          </button>
        </div>
      )}

      {selected.length > 0 && (
        <div
          data-users-batch-bar="true"
          className="m-card p-3.5 flex flex-wrap items-center justify-between gap-3 border"
          style={{ borderColor: 'var(--m-rose)' }}
        >
          <div className="flex flex-wrap items-center gap-2 text-xs font-semibold">
            <CheckSquare className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <span>已选中 {selected.length} 名用户</span>
            {hidden > 0 && (
              <>
                <span style={{ color: 'var(--m-danger)' }}>其中 {hidden} 人不在当前搜索结果中</span>
                <button
                  type="button"
                  disabled={batchBusy}
                  onClick={() => setSelectedIds(new Set(visible.map(u => u.id)))}
                  className="px-2 py-0.5 rounded-full m-subtle cursor-pointer"
                >
                  只保留当前结果中的勾选
                </button>
              </>
            )}
            <button
              type="button"
              disabled={batchBusy}
              onClick={() => setSelectedIds(new Set())}
              className="px-2 py-0.5 rounded-full m-subtle m-muted text-[11px] hover:opacity-80 cursor-pointer"
            >
              取消选择
            </button>
          </div>
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <button
              type="button"
              data-batch-action="renew_30"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'renew_days', days: 30 })}
              className="px-3 py-1.5 rounded-xl m-rose-pill font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              批量续期 +30天
            </button>
            <button
              type="button"
              data-batch-action="renew_90"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'renew_days', days: 90 })}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              +90天
            </button>
            <button
              type="button"
              data-batch-action="never_expire"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'never_expire' })}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              设为永久
            </button>
            {plans.length > 0 && (
              <div className="inline-flex items-center gap-1.5">
                <SkinSelect
                  value={batchPlan?.ID ?? 0}
                  disabled={batchBusy || loadError}
                  placeholder="请重新选择套餐"
                  onChange={(v) => setBatchPlanId(Number(v))}
                  options={plans.map((p) => ({ value: p.ID, label: p.Name }))}
                  className="w-36"
                  testId="users-batch-plan"
                />
                <button
                  type="button"
                  data-batch-action="set_plan"
                  disabled={batchBusy || loadError || !batchPlan}
                  onClick={() => batchPlan && runAction({ action: 'set_plan', plan: batchPlan })}
                  className="px-3 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-45"
                >
                  切套餐
                </button>
              </div>
            )}
            <button
              type="button"
              data-batch-action="enable"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'enable' })}
              className="px-3 py-1.5 rounded-xl m-teal-pill font-medium cursor-pointer disabled:opacity-45"
            >
              批量启用
            </button>
            <button
              type="button"
              data-batch-action="disable"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'disable' })}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium cursor-pointer disabled:opacity-45"
            >
              批量停用
            </button>
            <button
              type="button"
              data-batch-action="delete"
              disabled={batchBusy || loadError}
              onClick={() => runAction({ action: 'delete' })}
              className="px-3 py-1.5 rounded-xl bg-red-600 text-white font-medium hover:bg-red-700 cursor-pointer disabled:opacity-45"
            >
              批量删除
            </button>
          </div>
        </div>
      )}

      <div className="m-card px-4 py-2 sm:px-5">
        {!loaded ? (
          !loadError && <TableSkeleton rows={5} cols={6} bare />
        ) : filtered.length === 0 ? (
          <div className="py-12 text-center space-y-2">
            <div className="text-sm font-medium">{users.length ? '没有符合搜索条件的用户' : '暂无代理用户'}</div>
            {!users.length && <div className="text-xs m-muted">请先在「套餐管理」创建套餐，然后点击「新增用户」发放订阅</div>}
          </div>
        ) : (
          <table inert={batchBusy} className="block xl:table w-full text-[13px] text-left">
            <thead className="block xl:table-header-group">
              <tr className="flex xl:table-row m-muted border-b m-border">
                <th className="py-3 pr-2 xl:w-8">
                  <label className="inline-flex items-center gap-2 cursor-pointer">
                    <input
                      type="checkbox"
                      aria-label="全选用户"
                      data-users-select-all="true"
                      checked={allFilteredSelected}
                      onChange={() => toggleSelected(filtered, !allFilteredSelected)}
                    />
                    <span className="xl:hidden">全选当前结果</span>
                  </label>
                </th>
                <th className="hidden xl:table-cell py-3 pr-3">用户与备注</th>
                <th className="hidden xl:table-cell py-3 pr-3">套餐与限速</th>
                <th className="hidden xl:table-cell py-3 pr-3">已用流量 / 总额度</th>
                <th className="hidden xl:table-cell py-3 pr-3">到期时间</th>
                {view === 'full' && <th className="hidden xl:table-cell py-3 pr-3">账号状态</th>}
                <th className="hidden xl:table-cell py-3 text-right">{view === 'full' ? '管理用户' : '快速续期'}</th>
              </tr>
            </thead>
            <tbody className="block xl:table-row-group divide-y m-border">
              {filtered.map((u) => {
                const pct = u.traffic_limit_bytes > 0 ? Math.min(100, u.traffic_used_bytes / u.traffic_limit_bytes * 100) : 0
                const checked = selectedIds.has(u.id)
                return (
                  <tr
                    key={u.id}
                    data-user-row={u.username}
                    className="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-2 gap-y-3 py-4 xl:table-row xl:[&>td]:py-4"
                  >
                    <td className="xl:pr-2">
                      <input
                        type="checkbox"
                        aria-label={`选择用户 ${u.username}`}
                        data-user-select={u.id}
                        checked={checked}
                        onChange={() => toggleSelected([u], !checked)}
                      />
                    </td>
                    <td className="min-w-0 xl:max-w-52 xl:pr-4 break-words">
                      <div className="font-semibold text-[15px]">
                        <button className="underline underline-offset-4 text-left break-all" title="查看使用记录和故障诊断"
                          onClick={() => setPanel({ id: u.id, tab: 'usage' })}>{u.username}<span className="ml-2 text-xs m-muted">记录与诊断</span></button>
                        {u.nickname && u.nickname !== u.username && <span className="ml-1.5 text-[13px] font-normal m-muted">({u.nickname})</span>}
                      </div>
                      {u.remark && <p className="text-xs m-muted mt-1">{u.remark}</p>}
                    </td>
                    <td className="col-span-3 xl:max-w-56 xl:pr-3">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="px-2 py-1 rounded-lg m-rose-pill text-xs font-medium break-all">{u.plan_name || '未绑定套餐'}</span>
                        <span className="text-xs">{formatLimitSpeed(u.speed_limit_kbps, '每节点 ')}</span>
                      </div>
                      <p className="text-xs m-muted mt-1">{formatNodeLimits(u)}</p>
                    </td>
                    <td className="col-span-3 xl:pr-5">
                      <div className="tabular-nums">
                        <span className="xl:hidden m-muted">已用流量　</span>
                        {formatBytes(u.traffic_used_bytes)} / {u.traffic_limit_bytes > 0 ? formatBytes(u.traffic_limit_bytes) : '不限'}
                      </div>
                      {u.traffic_limit_bytes > 0 && (
                        <div className="mt-1.5">
                          <SkinMeterBar
                            pct={pct}
                            color={pct >= 100 ? 'var(--m-danger)' : pct >= 80 ? 'var(--m-amber)' : 'var(--m-teal)'}
                            label={`${u.username} · 已用流量`}
                            valueText={`${formatBytes(u.traffic_used_bytes)} / ${formatBytes(u.traffic_limit_bytes)}`}
                            detailText={`已用 ${pct.toFixed(1)}%`}
                          />
                        </div>
                      )}
                    </td>
                    <td className="col-span-3 xl:pr-3 tabular-nums">
                      <span className="xl:hidden m-muted">到期时间　</span>
                      {formatShortDate(u.expire_at)}
                    </td>
                    {view === 'full' && (
                      <td className="row-start-1 col-start-3 text-right xl:text-left xl:pr-3">
                        <button
                          type="button"
                          data-user-toggle-enable={u.username}
                          aria-pressed={u.enabled}
                          title={u.enabled ? '点击停用账号' : '点击启用账号'}
                          onClick={() => toggleEnable(u)}
                          className={`px-2.5 py-1 rounded-full text-xs font-medium whitespace-nowrap cursor-pointer ${
                            u.enabled ? 'm-teal-pill' : 'bg-red-500/15 text-red-500'
                          }`}
                        >
                          {u.enabled ? '已启用' : '已停用'}
                        </button>
                        <div className="mt-1 text-xs m-muted">
                          {u.active_conns > 0 ? `↓ ${formatSpeed(u.live_down_bps)} · ${u.online_ips} IP` : '离线'}
                        </div>
                      </td>
                    )}
                    <td className="col-span-3">
                      <div className="flex flex-wrap items-center gap-1.5 xl:justify-end">
                        {view === 'renew' ? (
                          <RenewalButtons disabled={loadError} onRenew={days => renew(u, days)} />
                        ) : (
                          <>
                            {userSections.filter(item => item.id !== 'usage').map(({ id, Icon, label, hint }) => (
                              <button
                                key={id}
                                type="button"
                                onClick={() => setPanel({ id: u.id, tab: id })}
                                title={hint}
                                className={`inline-flex items-center justify-center gap-1.5 rounded-xl px-3 py-2.5 text-sm font-semibold cursor-pointer ${
                                  id === 'subscription' ? 'm-cocoa' : 'm-subtle'
                                }`}
                              >
                                <Icon size={17} />{label}
                              </button>
                            ))}
                            <div className="flex gap-0.5">
                              <button type="button" onClick={() => setEditing(u)} title="编辑昵称、密码、备注和订阅开关" aria-label="编辑用户和密码" className="p-2 rounded-lg m-muted hover:m-subtle cursor-pointer">
                                <Edit3 size={16} />
                              </button>
                              <button type="button" onClick={() => deleteUser(u)} title="删除用户" aria-label="删除用户" className="p-2 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer">
                                <Trash2 size={16} />
                              </button>
                            </div>
                          </>
                        )}
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </div>

      {/* Add User Modal */}
      {addOpen && (
        <AddUserModal
          plans={plans}
          notify={notify}
          onClose={() => setAddOpen(false)}
          onPlanConflict={() => {
            clearSwrCache(['./api/plans'])
            return load()
          }}
          onCreated={(info) => {
            setAddOpen(false)
            load()
            setCreatedInfo(info)
          }}
        />
      )}

      {editing && (
        <EditUserModal
          user={editing}
          notify={notify}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null)
            void load()
          }}
        />
      )}

      {panel && managedUser && (
        <UserManagementModal
          key={`${panel.id}:${managedUser.plan_id}:${managedUser.expire_at}:${managedUser.enabled}`}
          user={managedUser}
          initialTab={panel.tab}
          plans={plans}
          notify={notify}
          busy={batchBusy}
          loadError={loadError}
          reload={load}
          onAction={action => runAction(action, managedUser)}
          onClose={() => setPanel(null)}
        />
      )}

      {/* Newly Created Credentials Modal */}
      <Modal
        open={!!createdInfo}
        onClose={() => setCreatedInfo(null)}
        title="已创建用户"
        maxWidthClass="max-w-2xl"
      >
        {createdInfo && (
          <div className="space-y-5">
            <div className="m-subtle rounded-xl p-4 grid sm:grid-cols-3 gap-3 text-sm">
              <div><p className="text-xs m-muted mb-1">登录账号</p><strong className="break-all">{createdInfo.username}</strong></div>
              <div><p className="text-xs m-muted mb-1">初始密码（只显示这一次）</p><strong className="select-all font-mono break-all">{createdInfo.password}</strong></div>
              <div><p className="text-xs m-muted mb-1">到期时间</p>{formatShortDate(createdInfo.expireAt)}</div>
            </div>
            <SubscriptionDelivery userID={createdInfo.id} username={createdInfo.username} url={createdInfo.subUrl} transportAllowed={createdInfo.subTransportAllowed} notify={notify} />
            <div className="flex justify-end border-t m-border pt-3">
              <button type="button" onClick={() => setCreatedInfo(null)} className="px-4 py-2 rounded-xl m-subtle text-sm cursor-pointer">
                完成
              </button>
            </div>
          </div>
        )}
      </Modal>
    </div>
  )
}

const EditUserModal: React.FC<{
  user: UserSummary
  notify: ToastFn
  onClose: () => void
  onSaved: () => void
}> = ({ user, notify, onClose, onSaved }) => {
  const [nickname, setNickname] = useState(user.nickname)
  const [remark, setRemark] = useState(user.remark)
  const [newPassword, setNewPassword] = useState('')
  const [access, setAccess] = useState(user.portal_access)
  const [subEnabled, setSubEnabled] = useState(user.sub_enabled)
  const { saving, close, submit } = useUserSubmit(onClose, notify, async () => {
    const profile = changedFields(
      { nickname: nickname.trim(), remark: remark.trim(), sub_enabled: subEnabled, portal_access: access },
      { nickname: user.nickname.trim(), remark: user.remark.trim(), sub_enabled: user.sub_enabled, portal_access: user.portal_access }
    )
    const patch = { ...profile, password: userPassword(newPassword) || undefined }
    if (!(await saveUserEdit(user.id, patch))) {
      notify('当前用户没有待保存的修改')
      return
    }
    notify('用户信息已保存')
    onSaved()
  })

  return (
    <Modal open onClose={close} hideCloseButton={saving} title={`编辑用户 · ${user.username}`} maxWidthClass="max-w-xl">
      <form inert={saving} onSubmit={submit} className="space-y-4 text-[13px]">
        <div className="space-y-3.5">
          <label className="block">
            <span className="block m-muted mb-1">昵称</span>
            <input className="m-input w-full" value={nickname} onChange={(e) => setNickname(e.target.value)} />
          </label>
          <div>
            <label className="block m-muted mb-1">用户中心密码（至少 4 位，留空不修改）</label>
            <input
              type="password"
              autoComplete="new-password"
              className="m-input w-full font-mono"
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              aria-label="用户中心新密码"
              placeholder="留空保持原密码"
            />
          </div>
          <div>
            <label className="block m-muted mb-1" htmlFor="edit-user-remark">管理员备注</label>
            <input id="edit-user-remark" className="m-input w-full" value={remark} onChange={(e) => setRemark(e.target.value)} />
          </div>
          <label className="flex items-center gap-2 cursor-pointer">
            <input type="checkbox" checked={subEnabled} onChange={(e) => setSubEnabled(e.target.checked)} />
            <span>允许用户通过订阅链接更新节点</span>
          </label>
          <PortalOptions access={access} onChange={setAccess} />
        </div>
        <div className="flex justify-end gap-2.5 pt-2">
          <button type="button" onClick={close} className="px-4 py-2 rounded-xl m-subtle cursor-pointer">
            取消
          </button>
          <button type="submit" disabled={saving} className="px-5 py-2 rounded-xl m-cocoa font-medium cursor-pointer">
            {saving ? '保存中...' : '保存修改'}
          </button>
        </div>
      </form>
    </Modal>
  )
}

const AddUserModal: React.FC<{
  plans: PlanModel[]
  notify: ToastFn
  onClose: () => void
  onCreated: (info: CreatedUserInfo) => void
  onPlanConflict: () => Promise<void>
}> = ({ plans, notify, onClose, onCreated, onPlanConflict }) => {
  const [username, setUsername] = useState('')
  const [nickname, setNickname] = useState('')
  const [remark, setRemark] = useState('')
  const [password, setPassword] = useState('')
  const [planId, setPlanId] = useState<number>(plans[0]?.ID || 0)
  const plan = plans.find(p => p.ID === planId)
  const [expireDays, setExpireDays] = useState('')
  const [access, setAccess] = useState(0)
  const [neverExpire, setNeverExpire] = useState(false)
  const { saving, close, submit } = useUserSubmit(onClose, notify, async () => {
    const expiry = enrollmentExpiry(plan, expireDays, neverExpire)
    try {
      onCreated(await createUser({ username, nickname, remark, password, portal_access: access }, expiry))
    } catch (err) {
      if (err instanceof ApiHTTPError && err.status === 409) await onPlanConflict()
      throw err
    }
  })

  return (
    <Modal
      open
      onClose={close}
      hideCloseButton={saving}
      title={
        <div className="flex items-center gap-2">
          <UserPlus className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
          <span>新增用户</span>
        </div>
      }
      maxWidthClass="max-w-xl"
    >
      <form inert={saving} onSubmit={submit} className="space-y-4 text-[13px]">
        <div className="space-y-3.5">
          <div>
            <label className="block m-muted mb-1">登录账号 *</label>
            <input className="m-input w-full" value={username} onChange={(e) => setUsername(e.target.value)} placeholder="英文或拼音，如 alice" />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block m-muted mb-1">好友昵称</label>
              <input className="m-input w-full" value={nickname} onChange={(e) => setNickname(e.target.value)} placeholder="选填" />
            </div>
            <div>
              <label className="block m-muted mb-1">门户密码 (留空随机)</label>
            <input type="password" autoComplete="new-password" className="m-input w-full font-mono" value={password} onChange={(e) => setPassword(e.target.value)} placeholder="留空自动生成" />
            </div>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block m-muted mb-1">绑定套餐 *</label>
              <SkinSelect
                value={planId}
                onChange={(v) => setPlanId(Number(v))}
                options={[
                  { value: 0, label: '请选择套餐...' },
                  ...plans.map((p) => ({ value: p.ID, label: p.Name })),
                ]}
                className="w-full"
                testId="user-add-plan"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">初始有效期（天）</label>
              <input
                type="number"
                min={0}
                disabled={neverExpire}
                className="m-input w-full font-mono disabled:opacity-50"
                value={neverExpire ? '' : expireDays}
                placeholder={neverExpire ? '永久有效' : '留空或填 0 跟随套餐'}
                onChange={(e) => setExpireDays(e.target.value)}
              />
              {plan && !neverExpire && (
                <p className="mt-1 text-xs m-muted">套餐默认有效期为{plan.DefaultExpireDays ? ` ${plan.DefaultExpireDays} 天` : '永久'}，留空或填 0 时生效。</p>
              )}
            </div>
          </div>
          <label className="flex items-center gap-2 cursor-pointer text-xs">
            <input
              type="checkbox"
              data-user-never-expire="true"
              checked={neverExpire}
              onChange={(e) => setNeverExpire(e.target.checked)}
            />
            <span>设为长期永久有效（忽略套餐默认到期天数）</span>
          </label>
          <div>
            <label className="block m-muted mb-1" htmlFor="edit-user-remark">管理员备注</label>
            <input id="edit-user-remark" className="m-input w-full" value={remark} onChange={(e) => setRemark(e.target.value)} placeholder="仅管理员可见" />
          </div>
          <PortalOptions access={access} onChange={setAccess} />
        </div>
        <div className="flex justify-end gap-2.5 pt-2">
          <button type="button" onClick={close} className="px-4 py-2 rounded-xl m-subtle cursor-pointer">
            取消
          </button>
          <button type="submit" disabled={saving} className="px-5 py-2 rounded-xl m-cocoa font-medium cursor-pointer">
            {saving ? '创建中...' : '确认创建'}
          </button>
        </div>
      </form>
    </Modal>
  )
}

function PortalOptions({ access, onChange }: { access: number; onChange: (value: number) => void }) {
  return (
    <fieldset className="space-y-2 border-t m-border pt-3">
      <legend className="font-semibold pr-2">用户中心权限</legend>
      <p className="m-muted text-xs">默认可登录、改密码、查套餐与本期用量。订阅开放时可获取链接和二维码。</p>
      <div className="grid grid-cols-2 gap-2">
        {([[portal.trend, '每日流量趋势'], [portal.lines, '线路用量明细'], [portal.template, '切换分流模板'], [portal.reset, '重置订阅链接']] as const)
          .map(([flag, label]) => (
            <label key={flag} className="inline-flex items-center gap-2 py-1 text-sm cursor-pointer">
              <input type="checkbox" checked={!!(access & flag)} onChange={() => onChange(access ^ flag)} />{label}
            </label>
          ))}
      </div>
    </fieldset>
  )
}
