import React, { useEffect, useMemo, useState } from 'react'
import {
  CalendarPlus,
  CheckSquare,
  Copy,
  Edit3,
  KeyRound,
  Link2,
  Plus,
  RotateCcw,
  Search,
  Trash2,
  UserPlus,
  X,
} from 'lucide-react'
import { apiFetch, copyToClipboard, formatBytes, formatShortDate, formatSpeed } from '@shared/format'
import { BatchUserActionResponse } from '@shared/apiTypes'
import { useConfirm } from '@shared/ConfirmDialog'
import { Modal } from '@shared/Modal'
import { TableSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { SkinMeterBar } from '@shared/StatusBlocks'
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { PlanModel, ToastFn, UserSummary } from '../types'
import { changedFields, planLimitDraft, userLimitFields } from './planLimits'

function formatLimitSpeed(kbps: number): string {
  if (!kbps || kbps <= 0) return '不限'
  if (kbps >= 1000) return `${kbps / 1000} Mbps`
  return `${kbps} Kbps`
}

export const UsersPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const [users, setUsers] = useState<UserSummary[]>(() => readSwrCache<UserSummary[]>('./api/users') || [])
  const [plans, setPlans] = useState<PlanModel[]>(() => readSwrCache<PlanModel[]>('./api/plans') || [])
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/users'))
  const [search, setSearch] = useState('')
  const [view, setView] = useState<'full' | 'renew'>('full')
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [batchPlanId, setBatchPlanId] = useState<number>(() => {
    const cached = readSwrCache<PlanModel[]>('./api/plans')
    return cached && cached.length > 0 ? cached[0].ID : 0
  })
  const [batchBusy, setBatchBusy] = useState(false)
  const [addOpen, setAddOpen] = useState(false)
  const [editingUser, setEditingUser] = useState<UserSummary | null>(null)
  const [createdInfo, setCreatedInfo] = useState<{ username: string; password: string; subUrl: string } | null>(null)
  const [uriModal, setUriModal] = useState<{ username: string; base64: string; count: number } | null>(null)

  const load = async () => {
    try {
      const [us, ps] = await Promise.all([
        fetchSwr<UserSummary[]>('./api/users'),
        fetchSwr<PlanModel[]>('./api/plans'),
      ])
      const list = us || []
      setUsers(list)
      setPlans(ps || [])
      setSelectedIds((prev) => prev.filter((id) => list.some((u) => u.id === id)))
      if (ps && ps.length > 0 && batchPlanId === 0) {
        setBatchPlanId(ps[0].ID)
      }
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message, 'err')
    } finally {
      setLoaded(true)
    }
  }

  useEffect(() => {
    load()
  }, [])

  const filtered = useMemo(() => {
    return users.filter((u) => {
      if (!search.trim()) return true
      const q = search.toLowerCase()
      return (
        u.username.toLowerCase().includes(q) ||
        u.nickname.toLowerCase().includes(q) ||
        u.plan_name.toLowerCase().includes(q) ||
        u.remark.toLowerCase().includes(q)
      )
    })
  }, [users, search])

  const allFilteredSelected =
    filtered.length > 0 && filtered.every((u) => selectedIds.includes(u.id))

  const toggleSelectAll = () => {
    if (allFilteredSelected) {
      const filteredSet = new Set(filtered.map((u) => u.id))
      setSelectedIds((prev) => prev.filter((id) => !filteredSet.has(id)))
    } else {
      const merged = new Set([...selectedIds, ...filtered.map((u) => u.id)])
      setSelectedIds(Array.from(merged))
    }
  }

  const toggleSelectOne = (id: number) => {
    setSelectedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const runBatchAction = async (
    action: 'renew_days' | 'never_expire' | 'set_plan' | 'enable' | 'disable' | 'delete',
    opts?: { days?: number; plan_id?: number }
  ) => {
    if (selectedIds.length === 0) return
    if (action === 'delete') {
      const ok = await confirm({
        title: `批量删除 ${selectedIds.length} 名用户`,
        message: `确认永久删除已选中的 ${selectedIds.length} 名用户？将同步从所有运行节点剔除，不可撤销。`,
        confirmLabel: '确认批量删除',
        danger: true,
      })
      if (!ok) return
    } else if (action === 'disable') {
      const ok = await confirm({
        title: `批量停用 ${selectedIds.length} 名用户`,
        message: `确认停用已选中的 ${selectedIds.length} 名用户并立即断开其在线连接？`,
        confirmLabel: '确认停用',
      })
      if (!ok) return
    }

    setBatchBusy(true)
    try {
      const res = await apiFetch<BatchUserActionResponse>('./api/users/batch-action', {
        method: 'POST',
        body: JSON.stringify({
          user_ids: selectedIds,
          action,
          days: opts?.days || 0,
          plan_id: opts?.plan_id || 0,
        }),
      })
      const cnt = res?.affected ?? selectedIds.length
      const labelMap: Record<string, string> = {
        renew_days: `已批量为 ${cnt} 名用户续期 +${opts?.days} 天`,
        never_expire: `已批量将 ${cnt} 名用户设为永久有效`,
        set_plan: `已批量切换 ${cnt} 名用户的套餐`,
        enable: `已批量启用 ${cnt} 名用户`,
        disable: `已批量停用 ${cnt} 名用户`,
        delete: `已批量删除 ${cnt} 名用户`,
      }
      notify(labelMap[action] || `批量操作已完成 (${cnt})`)
      if (action === 'delete') setSelectedIds([])
      await load()
    } catch (err: any) {
      notify(err.message || '批量操作失败', 'err')
    } finally {
      setBatchBusy(false)
    }
  }

  const copy = async (txt: string, label: string) => {
    const ok = await copyToClipboard(txt)
    if (ok) notify(`已复制${label}`)
    else notify('复制失败，请手动选中复制', 'err')
  }

  const renew = async (u: UserSummary, days: number) => {
    try {
      await apiFetch(`./api/users/${u.id}/renew`, {
        method: 'POST',
        body: JSON.stringify({ days }),
      })
      notify(`已为「${u.username}」续期 ${days} 天`)
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const resetTraffic = async (u: UserSummary) => {
    const ok = await confirm({
      title: '清空已用流量',
      message: `确认清空「${u.username}」本周期已用流量并立即解封？`,
      confirmLabel: '确认清空',
    })
    if (!ok) return
    try {
      await apiFetch(`./api/users/${u.id}/reset-traffic`, { method: 'POST' })
      notify('已重置用户已用流量')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const resetToken = async (u: UserSummary) => {
    const ok = await confirm({
      title: '轮换订阅链接 Token',
      message: `确认重置「${u.username}」的订阅链接 Token？旧订阅链接将立即失效。`,
      confirmLabel: '确认轮换',
      danger: true,
    })
    if (!ok) return
    try {
      await apiFetch(`./api/users/${u.id}/reset-token`, { method: 'POST' })
      notify('订阅 Token 已轮换')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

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

  const openUris = async (u: UserSummary) => {
    try {
      const res = await apiFetch(`./api/users/${u.id}/uris`)
      setUriModal({ username: u.username, base64: res.base64 || '', count: res.count || 0 })
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteUser = async (u: UserSummary) => {
    const ok = await confirm({
      title: '删除好友用户',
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
              onClick={() => setView('full')}
              className={`px-3.5 py-1 rounded-full text-xs font-medium cursor-pointer ${view === 'full' ? 'm-cocoa' : 'm-muted'}`}
            >
              完整管理
            </button>
            <button
              onClick={() => setView('renew')}
              className={`px-3.5 py-1 rounded-full text-xs font-medium cursor-pointer ${view === 'renew' ? 'm-cocoa' : 'm-muted'}`}
            >
              快速续期视图
            </button>
          </div>
          <div className="relative">
            <Search className="w-3.5 h-3.5 m-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜索用户名 / 备注 / 套餐..."
              className="m-input pl-9 w-56"
            />
          </div>
        </div>

        <button
          onClick={() => setAddOpen(true)}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium shadow-sm cursor-pointer"
        >
          <Plus className="w-3.5 h-3.5" />
          新增好友用户
        </button>
      </div>

      {/* U4: Floating Batch Action Bar */}
      {selectedIds.length > 0 && (
        <div
          data-users-batch-bar="true"
          className="m-card p-3.5 flex flex-wrap items-center justify-between gap-3 border"
          style={{ borderColor: 'var(--m-rose)' }}
        >
          <div className="flex items-center gap-2 text-xs font-semibold">
            <CheckSquare className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <span>已选中 {selectedIds.length} 名用户</span>
            <button
              type="button"
              onClick={() => setSelectedIds([])}
              className="px-2 py-0.5 rounded-full m-subtle m-muted text-[11px] hover:opacity-80 cursor-pointer"
            >
              取消选择
            </button>
          </div>
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <button
              type="button"
              data-batch-action="renew_30"
              disabled={batchBusy}
              onClick={() => runBatchAction('renew_days', { days: 30 })}
              className="px-3 py-1.5 rounded-xl m-rose-pill font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              批量续期 +30天
            </button>
            <button
              type="button"
              data-batch-action="renew_90"
              disabled={batchBusy}
              onClick={() => runBatchAction('renew_days', { days: 90 })}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              +90天
            </button>
            <button
              type="button"
              data-batch-action="never_expire"
              disabled={batchBusy}
              onClick={() => runBatchAction('never_expire')}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium hover:opacity-85 cursor-pointer disabled:opacity-45"
            >
              设为永久
            </button>
            {plans.length > 0 && (
              <div className="inline-flex items-center gap-1.5">
                <SkinSelect
                  value={batchPlanId || plans[0]?.ID || 0}
                  onChange={(v) => setBatchPlanId(Number(v))}
                  options={plans.map((p) => ({ value: p.ID, label: p.Name }))}
                  className="w-36"
                  testId="users-batch-plan"
                />
                <button
                  type="button"
                  data-batch-action="set_plan"
                  disabled={batchBusy || !(batchPlanId || plans[0]?.ID)}
                  onClick={() => runBatchAction('set_plan', { plan_id: batchPlanId || plans[0]?.ID })}
                  className="px-3 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-45"
                >
                  切套餐
                </button>
              </div>
            )}
            <button
              type="button"
              data-batch-action="enable"
              disabled={batchBusy}
              onClick={() => runBatchAction('enable')}
              className="px-3 py-1.5 rounded-xl m-teal-pill font-medium cursor-pointer disabled:opacity-45"
            >
              批量启用
            </button>
            <button
              type="button"
              data-batch-action="disable"
              disabled={batchBusy}
              onClick={() => runBatchAction('disable')}
              className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium cursor-pointer disabled:opacity-45"
            >
              批量停用
            </button>
            <button
              type="button"
              data-batch-action="delete"
              disabled={batchBusy}
              onClick={() => runBatchAction('delete')}
              className="px-3 py-1.5 rounded-xl bg-red-600 text-white font-medium hover:bg-red-700 cursor-pointer disabled:opacity-45"
            >
              批量删除
            </button>
          </div>
        </div>
      )}

      <div className="m-card p-5 overflow-x-auto">
        {!loaded && users.length === 0 ? (
          <TableSkeleton rows={5} cols={6} bare />
        ) : filtered.length === 0 ? (
          <div className="py-12 text-center space-y-2">
            <div className="text-sm font-medium">暂无代理用户</div>
            <div className="text-xs m-muted">请先在「套餐管理」创建套餐，然后点击「新增好友用户」发放订阅</div>
          </div>
        ) : (
          <table className="w-full text-xs text-left">
            <thead>
              <tr className="m-muted border-b m-border">
                <th className="py-2 pr-2 w-8">
                  <input
                    type="checkbox"
                    aria-label="全选用户"
                    data-users-select-all="true"
                    checked={allFilteredSelected}
                    onChange={toggleSelectAll}
                  />
                </th>
                <th className="py-2 pr-3">用户 / 备注</th>
                <th className="py-2 pr-3">套餐与流控</th>
                <th className="py-2 pr-3">已用 / 配额</th>
                {view === 'full' ? (
                  <>
                    <th className="py-2 pr-3">实时状态</th>
                    <th className="py-2 pr-3">到期</th>
                    <th className="py-2 pr-3">启用</th>
                    <th className="py-2 text-right">操作</th>
                  </>
                ) : (
                  <>
                    <th className="py-2 pr-3">当前到期</th>
                    <th className="py-2 text-right">快捷续期</th>
                  </>
                )}
              </tr>
            </thead>
            <tbody className="divide-y m-border">
              {filtered.map((u) => {
                const pct =
                  u.traffic_limit_bytes > 0 ? Math.min(100, (u.traffic_used_bytes / u.traffic_limit_bytes) * 100) : 0
                const checked = selectedIds.includes(u.id)
                return (
                  <tr key={u.id} data-user-row={u.username}>
                    <td className="py-3 pr-2">
                      <input
                        type="checkbox"
                        aria-label={`选择用户 ${u.username}`}
                        data-user-select={u.id}
                        checked={checked}
                        onChange={() => toggleSelectOne(u.id)}
                      />
                    </td>
                    <td className="py-3 pr-3">
                      <div className="font-semibold">
                        {u.username}
                        {u.nickname && <span className="ml-1.5 font-normal m-muted">({u.nickname})</span>}
                      </div>
                      {u.remark && <div className="text-[10px] m-muted">{u.remark}</div>}
                    </td>
                    <td className="py-3 pr-3">
                      <span className="px-2 py-0.5 rounded-full text-[10px] m-rose-pill font-medium">
                        {u.plan_name || '未绑定'}
                      </span>
                      <div className="text-[10px] m-muted mt-1">
                        限速 {formatLimitSpeed(u.speed_limit_kbps)} · IP≤
                        {u.max_online_ips || '∞'}
                      </div>
                    </td>
                    <td className="py-3 pr-3 min-w-[140px]">
                      <div className="font-mono text-[11px]">
                        {formatBytes(u.traffic_used_bytes)} /{' '}
                        {u.traffic_limit_bytes > 0 ? formatBytes(u.traffic_limit_bytes) : '不限'}
                      </div>
                      {u.traffic_limit_bytes > 0 && (
                        <div className="mt-1">
                          <SkinMeterBar
                            pct={pct}
                            color={pct >= 100 ? 'var(--m-danger)' : pct >= 80 ? 'var(--m-amber)' : 'var(--m-teal)'}
                            label={`${u.username} · 配额消耗`}
                            valueText={`${formatBytes(u.traffic_used_bytes)} / ${formatBytes(u.traffic_limit_bytes)}`}
                            detailText={`已用 ${pct.toFixed(1)}%`}
                          />
                        </div>
                      )}
                    </td>

                    {view === 'full' ? (
                      <>
                        <td className="py-3 pr-3 font-mono text-[11px]">
                          {u.active_conns > 0 ? (
                            <span style={{ color: 'var(--m-teal)' }}>
                              ↓{formatSpeed(u.live_down_bps)} · {u.online_ips} IP
                            </span>
                          ) : (
                            <span className="m-muted">离线</span>
                          )}
                        </td>
                        <td className="py-3 pr-3 text-[11px] m-muted">{formatShortDate(u.expire_at)}</td>
                        <td className="py-3 pr-3">
                          <button
                            type="button"
                            data-user-toggle-enable={u.username}
                            onClick={() => toggleEnable(u)}
                            className={`px-2.5 py-0.5 rounded-full text-[10px] font-medium cursor-pointer ${
                              u.enabled ? 'm-teal-pill' : 'bg-red-500/15 text-red-500'
                            }`}
                          >
                            {u.enabled ? '正常' : '已停用'}
                          </button>
                        </td>
                        <td className="py-3 text-right">
                          <div className="inline-flex items-center gap-1">
                            <button
                              onClick={() => setEditingUser(u)}
                              title="编辑用户"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <Edit3 className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => copy(u.sub_url, '订阅链接')}
                              title="复制通用订阅链接"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <Copy className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => openUris(u)}
                              title="查看节点 URI"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <Link2 className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => renew(u, 30)}
                              title="续期 30 天"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <CalendarPlus className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => resetTraffic(u)}
                              title="清空已用流量"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <RotateCcw className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => resetToken(u)}
                              title="轮换订阅 Token"
                              className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer"
                            >
                              <KeyRound className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => deleteUser(u)}
                              title="删除用户"
                              className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                            >
                              <Trash2 className="w-3.5 h-3.5" />
                            </button>
                          </div>
                        </td>
                      </>
                    ) : (
                      <>
                        <td className="py-3 pr-3 font-mono text-[11px]">{formatShortDate(u.expire_at)}</td>
                        <td className="py-3 text-right space-x-1.5">
                          {[30, 60, 90, 365].map((d) => (
                            <button
                              key={d}
                              onClick={() => renew(u, d)}
                              className="px-2.5 py-1 rounded-lg m-rose-pill font-medium hover:opacity-85 cursor-pointer"
                            >
                              +{d}天
                            </button>
                          ))}
                        </td>
                      </>
                    )}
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
          onCreated={(res) => {
            setAddOpen(false)
            load()
            const subUrl = res.sub_url || `${window.location.origin}/s/${res.user.SubToken}`
            setCreatedInfo({
              username: res.user.Username,
              password: res.initial_password,
              subUrl,
            })
          }}
        />
      )}

      {/* Edit User Modal */}
      {editingUser && (
        <EditUserModal
          user={editingUser}
          plans={plans}
          notify={notify}
          onClose={() => setEditingUser(null)}
          onSaved={() => {
            setEditingUser(null)
            load()
          }}
        />
      )}

      {/* Newly Created Credentials Modal */}
      <Modal
        open={!!createdInfo}
        onClose={() => setCreatedInfo(null)}
        title="用户创建成功 · 凭证信息"
        maxWidthClass="max-w-xl"
        footer={
          createdInfo && (
            <>
              <button
                onClick={() => copy(createdInfo.subUrl, '订阅链接')}
                className="px-4 py-2 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
              >
                复制订阅链接
              </button>
              <button
                onClick={() => setCreatedInfo(null)}
                className="px-4 py-2 rounded-xl m-subtle text-xs cursor-pointer"
              >
                完成
              </button>
            </>
          )
        }
      >
        {createdInfo && (
          <div className="rounded-xl m-subtle p-4 space-y-2.5 font-mono text-[13px]">
            <div className="flex justify-between">
              <span className="m-muted font-sans">登录账号</span>
              <span className="font-semibold">{createdInfo.username}</span>
            </div>
            <div className="flex justify-between">
              <span className="m-muted font-sans">自助门户初始密码</span>
              <span className="font-semibold" style={{ color: 'var(--m-rose)' }}>
                {createdInfo.password}
              </span>
            </div>
            <div className="pt-2.5 border-t m-border">
              <div className="m-muted font-sans mb-1">通用订阅链接 (Clash / sing-box / v2ray 自动识别)</div>
              <div className="break-all select-all text-xs">{createdInfo.subUrl}</div>
            </div>
          </div>
        )}
      </Modal>

      {/* Node URIs Modal */}
      <Modal
        open={!!uriModal}
        onClose={() => setUriModal(null)}
        title={uriModal ? `${uriModal.username} 的节点链接 (${uriModal.count} 条)` : ''}
        maxWidthClass="max-w-2xl"
        footer={
          uriModal && (
            <button
              onClick={() => copy(uriModal.base64, 'Base64 订阅内容')}
              className="px-4 py-2 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
            >
              复制 Base64
            </button>
          )
        }
      >
        {uriModal && (
          <textarea
            readOnly
            rows={8}
            className="m-input w-full font-mono text-xs"
            value={uriModal.base64}
          />
        )}
      </Modal>
    </div>
  )
}

const EditUserModal: React.FC<{
  user: UserSummary
  plans: PlanModel[]
  notify: ToastFn
  onClose: () => void
  onSaved: () => void
}> = ({ user, plans, notify, onClose, onSaved }) => {
  const [nickname, setNickname] = useState(user.nickname || '')
  const [remark, setRemark] = useState(user.remark || '')
  const [planId, setPlanId] = useState(user.plan_id)
  const [newPassword, setNewPassword] = useState('')
  const [subEnabled, setSubEnabled] = useState(user.sub_enabled)
  const initialLimits = planLimitDraft(user.traffic_limit_override, user.speed_limit_override)
  const [limits, setLimits] = useState(initialLimits)
  const plan = plans.find((p) => p.ID === planId)
  const [saving, setSaving] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    const trimmedPwd = newPassword.trim()
    if (trimmedPwd.length > 0 && trimmedPwd.length < 4) {
      notify('新密码至少需要 4 位字符（留空则不修改密码）', 'err')
      return
    }
    setSaving(true)
    try {
      const profile = changedFields(
        { nickname: nickname.trim(), remark: remark.trim(), plan_id: planId, sub_enabled: subEnabled },
        { nickname: user.nickname.trim(), remark: user.remark.trim(), plan_id: user.plan_id, sub_enabled: user.sub_enabled }
      )
      const patch = { ...profile, ...userLimitFields(limits, initialLimits), password: trimmedPwd || undefined }
      await apiFetch(`./api/users/${user.id}`, {
        method: 'PUT',
        body: JSON.stringify(patch),
      })
      notify('用户信息已保存')
      onSaved()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal open onClose={onClose} title={`编辑用户 · ${user.username}`} maxWidthClass="max-w-xl">
      <form onSubmit={submit} className="space-y-4 text-[13px]">
        <div className="space-y-3.5">
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block m-muted mb-1">好友昵称</label>
              <input className="m-input w-full" value={nickname} onChange={(e) => setNickname(e.target.value)} />
            </div>
            <div>
              <label className="block m-muted mb-1">所属套餐</label>
              <SkinSelect
                value={planId}
                onChange={(v) => setPlanId(Number(v))}
                options={plans.map((p) => ({ value: p.ID, label: p.Name }))}
                className="w-full"
                testId="user-edit-plan"
              />
            </div>
          </div>
          <fieldset>
            <div className="grid grid-cols-2 gap-3">
              <label className="min-w-0">
                <span className="block m-muted mb-1">个人流量额度 (GB)</span>
                <input
                  className="m-input w-full font-mono"
                  type="number"
                  min={0}
                  step="any"
                  value={limits.quotaGB}
                  onChange={(e) => setLimits({ ...limits, quotaGB: e.target.value })}
                  placeholder={plan ? (plan.TrafficLimitBytes ? formatBytes(plan.TrafficLimitBytes) : '不限') : '继承套餐'}
                />
              </label>
              <label className="min-w-0">
                <span className="block m-muted mb-1">个人限速 (Mbps)</span>
                <input
                  className="m-input w-full font-mono"
                  type="number"
                  min={0}
                  step="0.001"
                  value={limits.speedMbps}
                  onChange={(e) => setLimits({ ...limits, speedMbps: e.target.value })}
                  placeholder={plan ? formatLimitSpeed(plan.SpeedLimitKbps) : '继承套餐'}
                />
              </label>
            </div>
            <p className="mt-1.5 text-xs m-muted">留空继承所选套餐，填 0 表示不限。切换套餐会保留个人设置。</p>
          </fieldset>
          <div>
            <label className="block m-muted mb-1">重置门户密码 (留空不修改，至少 4 位)</label>
            <input
              type="password"
              className="m-input w-full font-mono"
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              placeholder="留空保持原密码"
            />
          </div>
          <div>
            <label className="block m-muted mb-1">管理员备注</label>
            <input className="m-input w-full" value={remark} onChange={(e) => setRemark(e.target.value)} />
          </div>
          <label className="flex items-center gap-2 cursor-pointer">
            <input type="checkbox" checked={subEnabled} onChange={(e) => setSubEnabled(e.target.checked)} />
            <span>允许通过 /s/&lt;token&gt; 拉取订阅</span>
          </label>
        </div>
        <div className="flex justify-end gap-2.5 pt-2">
          <button type="button" onClick={onClose} className="px-4 py-2 rounded-xl m-subtle cursor-pointer">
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
  onCreated: (res: any) => void
}> = ({ plans, notify, onClose, onCreated }) => {
  const [username, setUsername] = useState('')
  const [nickname, setNickname] = useState('')
  const [remark, setRemark] = useState('')
  const [password, setPassword] = useState('')
  const [planId, setPlanId] = useState<number>(plans[0]?.ID || 0)
  const [expireDays, setExpireDays] = useState(30)
  const [neverExpire, setNeverExpire] = useState(false)
  const [saving, setSaving] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!username.trim() || !planId) {
      notify('请填写用户名并选择套餐', 'err')
      return
    }
    if (password.trim().length > 0 && password.trim().length < 4) {
      notify('密码至少需要 4 位（留空自动生成随机密码）', 'err')
      return
    }
    setSaving(true)
    try {
      const res = await apiFetch('./api/users', {
        method: 'POST',
        body: JSON.stringify({
          username: username.trim(),
          nickname: nickname.trim(),
          remark: remark.trim(),
          password: password.trim(),
          plan_id: Number(planId),
          expire_days: neverExpire ? 0 : Math.max(0, Number(expireDays) || 0),
          never_expire: neverExpire,
        }),
      })
      onCreated(res)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      title={
        <div className="flex items-center gap-2">
          <UserPlus className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
          <span>新增好友用户</span>
        </div>
      }
      maxWidthClass="max-w-xl"
    >
      <form onSubmit={submit} className="space-y-4 text-[13px]">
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
              <input className="m-input w-full font-mono" value={password} onChange={(e) => setPassword(e.target.value)} placeholder="留空自动生成" />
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
              <label className="block m-muted mb-1">初始有效期 (天, 0=跟随套餐默认)</label>
              <input
                type="number"
                min={0}
                disabled={neverExpire}
                className="m-input w-full font-mono disabled:opacity-50"
                value={neverExpire ? 0 : expireDays}
                onChange={(e) => setExpireDays(Number(e.target.value))}
              />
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
            <label className="block m-muted mb-1">管理员备注</label>
            <input className="m-input w-full" value={remark} onChange={(e) => setRemark(e.target.value)} placeholder="仅管理员可见" />
          </div>
        </div>
        <div className="flex justify-end gap-2.5 pt-2">
          <button type="button" onClick={onClose} className="px-4 py-2 rounded-xl m-subtle cursor-pointer">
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
