import { tr } from '../../../shared/language.ts'
import React, { useState } from 'react'
import { KeyRound } from 'lucide-react'
import { apiFetch } from '@shared/format'
import type { ToastFn } from '@shared/apiTypes'
import { OTPSettings } from './OTPSettings'

export function AccountSecurity({ notify, onSaved, children }: React.PropsWithChildren<{ notify: ToastFn; onSaved?: () => void }>) {
  const [curPwd, setCurPwd] = useState('')
  const [newPwd, setNewPwd] = useState('')
  const [confirmPwd, setConfirmPwd] = useState('')
  const [changingPwd, setChangingPwd] = useState(false)
  const submitChangePassword = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!curPwd || !newPwd) {
      notify(tr('请输入当前密码与新密码', 'Enter your current and new passwords'), 'err')
      return
    }
    if (newPwd.length < 6) {
      notify(tr('新密码至少需要 6 位字符', 'New password must have at least 6 characters'), 'err')
      return
    }
    if (newPwd !== confirmPwd) {
      notify(tr('两次输入的新密码不一致', 'New passwords do not match'), 'err')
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
      notify(tr('管理员密码已修改，其他设备会话已全部强制失效', 'Admin password changed. Other devices have been signed out.'))
      onSaved?.()
    } catch (err: any) {
      notify(err.message || tr('密码修改失败', 'Couldn\'t change password'), 'err')
    } finally {
      setChangingPwd(false)
    }
  }

  return (
    <div className="lg:col-span-5 m-card p-6 space-y-4" data-admin-password-card="true">
      <div>
        <div className="text-base font-bold flex items-center gap-2">
          <KeyRound className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
          <span>{tr('管理员密码与会话控制', 'Admin password & sessions')}</span>
        </div>
        <div className="text-xs m-muted mt-1">
          {tr('修改密码后请在其他设备重新登录。', 'Sign in again on your other devices after changing the password.')}
        </div>
      </div>
      <form onSubmit={submitChangePassword} className="space-y-3">
        <div>
          <label className="block text-xs m-muted mb-1">{tr('当前密码', 'Current password')}</label>
          <input
            type="password"
            data-admin-cur-pwd="true"
            className="m-input w-full"
            value={curPwd}
            onChange={(e) => setCurPwd(e.target.value)}
            placeholder={tr('输入当前登录密码', 'Enter your current password')}
            required
          />
        </div>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-xs m-muted mb-1">{tr('新密码 (至少 6 位)', 'New password (at least 6 characters)')}</label>
            <input
              type="password"
              data-admin-new-pwd="true"
              className="m-input w-full"
              value={newPwd}
              onChange={(e) => setNewPwd(e.target.value)}
              placeholder={tr('至少 6 位字符', 'At least 6 characters')}
              minLength={6}
              required
            />
          </div>
          <div>
            <label className="block text-xs m-muted mb-1">{tr('确认新密码', 'Confirm new password')}</label>
            <input
              type="password"
              data-admin-confirm-pwd="true"
              className="m-input w-full"
              value={confirmPwd}
              onChange={(e) => setConfirmPwd(e.target.value)}
              placeholder={tr('再次输入新密码', 'Re-enter the new password')}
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
            {changingPwd ? tr('修改中...', 'Changing…') : tr('修改管理员密码', 'Change admin password')}
          </button>
          {children}
        </div>
      </form>
      <OTPSettings notify={notify} onSaved={onSaved} />
    </div>
  )
}
