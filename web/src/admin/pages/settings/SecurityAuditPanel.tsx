import React, { useCallback, useEffect, useState } from 'react'
import {
  FileText,
  KeyRound,
  LogOut,
  RefreshCw,
  Save,
  Search,
  ShieldAlert,
  ShieldCheck,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { AuditLogItem, AuditLogResponse, ToastFn } from '@shared/apiTypes'
import { useConfirm } from '@shared/ConfirmDialog'
import { TableSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'

interface SecurityAuditPanelProps {
  settings: Record<string, string>
  setVal: (k: string, v: string) => void
  saving: boolean
  saveSettings: (keys: readonly string[]) => Promise<boolean>
  notify: ToastFn
  onOpenCerts?: () => void
  onRevokedAll?: () => void
}

function formatAuditTime(ts: string): string {
  if (!ts) return '—'
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ts
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

const DEFAULT_AUDIT_KEY = './api/audit-logs?limit=15&offset=0'

export const SecurityAuditPanel: React.FC<SecurityAuditPanelProps> = ({
  settings,
  setVal,
  saving,
  saveSettings,
  notify,
  onOpenCerts,
  onRevokedAll,
}) => {
  const confirm = useConfirm()

  // U1: Admin password change + revoke all sessions
  const [curPwd, setCurPwd] = useState('')
  const [newPwd, setNewPwd] = useState('')
  const [confirmPwd, setConfirmPwd] = useState('')
  const [changingPwd, setChangingPwd] = useState(false)
  const [revoking, setRevoking] = useState(false)

  // U3: Operation audit log viewer
  const cachedAudit = readSwrCache<AuditLogResponse>(DEFAULT_AUDIT_KEY)
  const [logs, setLogs] = useState<AuditLogItem[]>(() => cachedAudit?.items || [])
  const [total, setTotal] = useState<number>(() => cachedAudit?.total || 0)
  const [roleFilter, setRoleFilter] = useState('')
  const [actionFilter, setActionFilter] = useState('')
  const [page, setPage] = useState(0)
  const [loadingLogs, setLoadingLogs] = useState<boolean>(() => !hasSwrCache(DEFAULT_AUDIT_KEY))
  const [loadedLogs, setLoadedLogs] = useState<boolean>(() => hasSwrCache(DEFAULT_AUDIT_KEY))
  const pageSize = 15

  const loadAuditLogs = useCallback(async () => {
    setLoadingLogs(true)
    try {
      const qs = new URLSearchParams()
      qs.set('limit', String(pageSize))
      qs.set('offset', String(page * pageSize))
      if (roleFilter) qs.set('role', roleFilter)
      if (actionFilter.trim()) qs.set('q', actionFilter.trim())
      const url = `./api/audit-logs?${qs.toString()}`
      const res = await fetchSwr<AuditLogResponse>(url)
      setLogs(res?.items || [])
      setTotal(res?.total || 0)
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message || '加载审计日志失败', 'err')
    } finally {
      setLoadingLogs(false)
      setLoadedLogs(true)
    }
  }, [page, roleFilter, actionFilter, notify])

  useEffect(() => {
    loadAuditLogs()
  }, [loadAuditLogs])

  const submitChangePassword = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!curPwd || !newPwd) {
      notify('请输入当前密码与新密码', 'err')
      return
    }
    if (newPwd.length < 6) {
      notify('新密码至少需要 6 位字符', 'err')
      return
    }
    if (newPwd !== confirmPwd) {
      notify('两次输入的新密码不一致', 'err')
      return
    }
    setChangingPwd(true)
    try {
      await apiFetch('./api/auth/change-password', {
        method: 'POST',
        body: JSON.stringify({ current_password: curPwd, new_password: newPwd }),
      })
      setCurPwd('')
      setNewPwd('')
      setConfirmPwd('')
      notify('管理员密码已修改，其他设备会话已全部强制失效')
      loadAuditLogs()
    } catch (err: any) {
      notify(err.message || '密码修改失败', 'err')
    } finally {
      setChangingPwd(false)
    }
  }

  const handleRevokeAllSessions = async () => {
    const ok = await confirm({
      title: '强制踢出所有已登录会话',
      message: '此操作将立即作废包括当前浏览器在内的全部管理员登录 Cookie，您需要立即使用密码重新登录。确认执行？',
      confirmLabel: '确认全部下线',
      danger: true,
    })
    if (!ok) return
    setRevoking(true)
    try {
      await apiFetch('./api/auth/revoke-sessions', { method: 'POST' })
      notify('已吊销全部管理员会话，请重新登录')
      if (onRevokedAll) {
        onRevokedAll()
      } else {
        window.dispatchEvent(new CustomEvent('wui:unauthorized'))
      }
    } catch (err: any) {
      notify(err.message || '会话吊销失败', 'err')
    } finally {
      setRevoking(false)
    }
  }

  const totalPages = Math.max(1, Math.ceil(total / pageSize))

  return (
    <div className="space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="security">
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-5 items-start">
        {/* Brute-force & rate limit settings */}
        <div className="lg:col-span-7 m-card p-6 space-y-5">
          <div>
            <div className="text-base font-bold">安全防护与防爆破限流</div>
            <div className="text-xs m-muted mt-1">
              保护管理后台登录接口与订阅下发端点，自动拦截高频密码撞库与恶意扫描。
            </div>
          </div>
          <label className="flex items-start gap-3 p-4 rounded-2xl m-subtle cursor-pointer">
            <input
              type="checkbox"
              className="mt-0.5"
              checked={settings.security_never_ban_local_ip !== 'false'}
              onChange={(e) => setVal('security_never_ban_local_ip', e.target.checked ? 'true' : 'false')}
            />
            <div>
              <div className="font-semibold">不封禁本地 / 内网 IP (推荐开启)</div>
              <div className="text-xs m-muted mt-0.5">
                防止 Nginx / Caddy 反向代理或本机调试时因密码输错导致 127.0.0.1 / 内网段被误锁
              </div>
            </div>
          </label>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div>
              <label className="block m-muted mb-1.5">最大登录失败次数</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                placeholder="8"
                value={settings.security_login_max_attempts ?? '8'}
                onChange={(e) => setVal('security_login_max_attempts', e.target.value)}
              />
            </div>
            <div>
              <label className="block m-muted mb-1.5">触发锁定分钟数</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                placeholder="15"
                value={settings.security_login_lock_minutes ?? '15'}
                onChange={(e) => setVal('security_login_lock_minutes', e.target.value)}
              />
            </div>
            <div>
              <label className="block m-muted mb-1.5">订阅拉取每分钟限流</label>
              <input
                type="number"
                className="m-input w-full font-mono"
                placeholder="30"
                value={settings.security_sub_rate_limit_per_min ?? '30'}
                onChange={(e) => setVal('security_sub_rate_limit_per_min', e.target.value)}
              />
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2.5">
            <button
              type="button"
              disabled={saving}
              onClick={() =>
                saveSettings([
                  'security_never_ban_local_ip',
                  'security_login_max_attempts',
                  'security_login_lock_minutes',
                  'security_sub_rate_limit_per_min',
                ])
              }
              className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl m-cocoa font-medium cursor-pointer"
            >
              <Save className="w-4 h-4" />
              保存安全设置
            </button>
            {onOpenCerts && (
              <button
                type="button"
                onClick={onOpenCerts}
                className="px-4 py-2.5 rounded-xl m-subtle border m-border font-medium inline-flex items-center gap-1.5 hover:opacity-85 cursor-pointer"
              >
                <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                域名与安全路径配置
              </button>
            )}
          </div>
        </div>

        {/* U1: Admin Password & Session Revocation */}
        <div className="lg:col-span-5 m-card p-6 space-y-4" data-admin-password-card="true">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <KeyRound className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              <span>管理员密码与会话控制</span>
            </div>
            <div className="text-xs m-muted mt-1">
              修改密码后将自动递增会话纪元，保留当前浏览器并即刻踢出其他所有旧设备。
            </div>
          </div>
          <form onSubmit={submitChangePassword} className="space-y-3">
            <div>
              <label className="block text-xs m-muted mb-1">当前密码</label>
              <input
                type="password"
                data-admin-cur-pwd="true"
                className="m-input w-full"
                value={curPwd}
                onChange={(e) => setCurPwd(e.target.value)}
                placeholder="输入当前登录密码"
                required
              />
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <label className="block text-xs m-muted mb-1">新密码 (至少 6 位)</label>
                <input
                  type="password"
                  data-admin-new-pwd="true"
                  className="m-input w-full"
                  value={newPwd}
                  onChange={(e) => setNewPwd(e.target.value)}
                  placeholder="至少 6 位字符"
                  minLength={6}
                  required
                />
              </div>
              <div>
                <label className="block text-xs m-muted mb-1">确认新密码</label>
                <input
                  type="password"
                  data-admin-confirm-pwd="true"
                  className="m-input w-full"
                  value={confirmPwd}
                  onChange={(e) => setConfirmPwd(e.target.value)}
                  placeholder="再次输入新密码"
                  minLength={6}
                  required
                />
              </div>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <button
                type="submit"
                data-admin-change-pwd-btn="true"
                disabled={changingPwd}
                className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-50"
              >
                <KeyRound className="w-3.5 h-3.5" />
                {changingPwd ? '修改中...' : '修改管理员密码'}
              </button>
              <button
                type="button"
                data-admin-revoke-sessions="true"
                disabled={revoking}
                onClick={handleRevokeAllSessions}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl text-red-500 border border-red-500/30 hover:bg-red-500/10 text-xs font-medium cursor-pointer"
              >
                <LogOut className="w-3.5 h-3.5" />
                {revoking ? '处理中...' : '强制下线所有设备'}
              </button>
            </div>
          </form>
        </div>
      </div>

      {/* U3: Operation Audit Log Table */}
      <div className="m-card p-6 space-y-4" data-audit-log-section="true">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <FileText className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
              <span>关键操作审计日志</span>
              <span className="px-2 py-0.5 rounded-full m-subtle text-[11px] font-mono m-muted">
                共 {total} 条
              </span>
            </div>
            <div className="text-xs m-muted mt-0.5">
              自动记录登录、改密、会话吊销、节点/用户增删、批量操作及数据库恢复等高敏事件（自动保留 90 天或最近 10,000 条）。
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative">
              <Search className="w-3.5 h-3.5 m-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
              <input
                value={actionFilter}
                onChange={(e) => {
                  setActionFilter(e.target.value)
                  setPage(0)
                }}
                placeholder="搜索动作 / 目标 / IP..."
                className="m-input pl-8 w-60 text-xs"
              />
            </div>
            <SkinSelect
              value={roleFilter}
              onChange={(v) => {
                setRoleFilter(String(v))
                setPage(0)
              }}
              options={[
                { value: '', label: '全部角色' },
                { value: 'admin', label: '管理员 (admin)' },
                { value: 'user', label: '好友用户 (user)' },
              ]}
              className="w-36"
              testId="audit-role-filter"
            />
            <button
              type="button"
              onClick={loadAuditLogs}
              disabled={loadingLogs}
              className="inline-flex items-center gap-1.5 px-3 py-2 rounded-xl m-subtle border m-border text-xs font-medium cursor-pointer hover:opacity-85"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loadingLogs ? 'animate-spin' : ''}`} />
              刷新
            </button>
          </div>
        </div>

        <div className="overflow-x-auto">
          {!loadedLogs && logs.length === 0 ? (
            <TableSkeleton rows={5} cols={6} bare />
          ) : logs.length === 0 ? (
            <div className="py-10 text-center text-xs m-muted flex flex-col items-center gap-2">
              <ShieldAlert className="w-5 h-5 opacity-60" />
              <span>{loadingLogs ? '正在加载审计日志...' : '暂无符合条件的审计记录'}</span>
            </div>
          ) : (
            <table className="w-full text-xs text-left">
              <thead>
                <tr className="m-muted border-b m-border">
                  <th className="py-2 pr-3">时间</th>
                  <th className="py-2 pr-3">操作者</th>
                  <th className="py-2 pr-3">动作</th>
                  <th className="py-2 pr-3">目标对象</th>
                  <th className="py-2 pr-3">详情</th>
                  <th className="py-2 text-right">来源 IP</th>
                </tr>
              </thead>
              <tbody className="divide-y m-border">
                {logs.map((row) => (
                  <tr key={row.id} data-audit-row={row.action}>
                    <td className="py-2.5 pr-3 font-mono text-[11px] m-muted whitespace-nowrap">
                      {formatAuditTime(row.created_at)}
                    </td>
                    <td className="py-2.5 pr-3 whitespace-nowrap">
                      <span className="font-semibold">{row.actor || 'system'}</span>
                      <span className="ml-1.5 px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted">
                        {row.role}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 font-mono whitespace-nowrap">
                      <span className="px-2 py-0.5 rounded-full text-[11px] m-rose-pill font-medium">
                        {row.action}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 font-mono text-[11px]">{row.target || '—'}</td>
                    <td className="py-2.5 pr-3 text-[11px] m-muted max-w-md truncate" title={row.detail}>
                      {row.detail || '—'}
                    </td>
                    <td className="py-2.5 text-right font-mono text-[11px] m-muted whitespace-nowrap">
                      {row.client_ip || '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>

        {totalPages > 1 && (
          <div className="flex items-center justify-between pt-2 text-xs m-muted">
            <span>
              第 {page + 1} / {totalPages} 页
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={page === 0}
                onClick={() => setPage((p) => Math.max(0, p - 1))}
                className="px-3 py-1 rounded-lg m-subtle disabled:opacity-40 cursor-pointer"
              >
                上一页
              </button>
              <button
                type="button"
                disabled={page + 1 >= totalPages}
                onClick={() => setPage((p) => p + 1)}
                className="px-3 py-1 rounded-lg m-subtle disabled:opacity-40 cursor-pointer"
              >
                下一页
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
