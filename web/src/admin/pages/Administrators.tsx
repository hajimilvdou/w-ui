import { tr } from '../../shared/language.ts'
import { useEffect, useState } from 'react'
import { ShieldCheck } from 'lucide-react'
import { Modal } from '@shared/Modal'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import type { ToastFn } from '../types'
import { features, requiredBy, setGrant, type Access } from '../permissions'
import { NAV_ITEMS } from '../navigation'

type Account = { access: Access | null; id: number; username: string; otp: boolean; owner: boolean }

export function Administrators({ close, notify }: { close: () => void; notify: ToastFn }) {
  const confirm = useConfirm()
  const [accounts, setAccounts] = useState<Account[]>()
  const [editing, setEditing] = useState<Account>()
  const [access, setAccess] = useState<Access>({})
  function select(account?: Account) {
    setEditing(account)
    setAccess(account?.access ?? {})
    setPassword('')
    setName('')
  }
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [revision, setRevision] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    apiFetch<Account[]>('./api/admins', { signal: controller.signal }).then(setAccounts).catch(err => {
      if (!controller.signal.aborted) notify(err.message || tr('加载管理员失败', 'Could not load administrators'), 'err')
    })
    return () => controller.abort()
  }, [revision, notify])

  async function change(target?: Account, remove = false) {
    const updating = !target && editing
    const action = updating ? tr('保存权限', 'Save permissions') : !target ? tr('新增管理员', 'Add administrator') : remove ? tr('删除管理员', 'Delete administrator') : tr('重置二步验证', 'Reset two-step verification')
    if (target && !await confirm({
      title: action, danger: true, confirmLabel: action,
      message: remove ? tr('删除「{0}」并结束其所有会话，不会删除已创建的用户和套餐。', 'Delete “{0}” and end all their sessions? Users and plans they created will remain.', target.username)
        : tr('重置「{0}」的验证器、作废恢复码并结束其会话。下次登录只需要密码，请先确认本人身份。', 'Reset the authenticator for “{0}”, invalidate recovery codes and end all sessions? Verify their identity first. Next sign-in will only require a password.', target.username),
    })) return
    setBusy(true)
    try {
      const path = updating ? '/' + updating.id + '/access' : target ? `/${target.id}${remove ? '' : '/reset-otp'}` : ''
      await apiFetch('./api/admins' + path, {
        method: updating ? 'PUT' : remove ? 'DELETE' : 'POST',
        body: target ? undefined : JSON.stringify(updating ? { access } : { username: name.trim(), password, access }),
      })
      if (!target || target.id === editing?.id) select()
      setRevision(v => v + 1)
      notify(tr('{0}成功', '{0} succeeded', action))
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('{0}失败', '{0} failed', action), 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal open title={tr('管理员', 'Administrators')} maxWidthClass="max-w-2xl" onClose={close} hideCloseButton={busy}>
      <p className="text-sm m-muted">{tr('只有主管理员能管理其他管理员、API 密钥、证书、系统设置、备份和升级。', 'Only the owner can manage administrators, API keys, certificates, system settings, backups and upgrades.')}</p>
      <ul className="my-4 divide-y m-border">
        {accounts?.map(a => (
          <li key={a.id} className="py-3 flex flex-wrap gap-2 items-center text-sm">
            <ShieldCheck size={18} />
            <strong className="break-all">{a.username}</strong>
            <span className="m-muted">{a.owner ? tr('主管理员', 'Owner') : tr('业务管理员', 'Operator')}</span>
            <span className={a.otp ? 'm-teal-pill' : 'm-muted'}>{a.otp ? tr('二步验证已开', 'Two-step verification on') : tr('二步验证未开', 'Two-step verification off')}</span>
            {!a.owner && <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
              <button className="m-subtle px-3 py-2 rounded-xl" disabled={busy} onClick={() => select(a)}>{tr('编辑权限', 'Permissions')}</button>
              {a.otp && <button className="m-subtle px-3 py-2 rounded-xl" disabled={busy} onClick={() => void change(a)}>{tr('重置二步验证', 'Reset two-step verification')}</button>}
              <button className="text-red-500 px-2 py-2" disabled={busy} onClick={() => void change(a, true)}>{tr('删除', 'Delete')}</button>
            </div>}
          </li>
        ))}
      </ul>
      <form className="space-y-3 border-t m-border pt-4" onSubmit={e => { e.preventDefault(); void change() }}>
        <h3 className="font-semibold">{editing ? tr('编辑 {0} 的权限', 'Permissions for {0}', editing.username) : tr('新增业务管理员', 'Add operator')}</h3>
        {!editing && <div className="grid sm:grid-cols-2 gap-3 text-sm">
          <label>{tr('登录名', 'Username')}<input className="m-input w-full mt-1" required autoComplete="off" value={name} onChange={e => setName(e.target.value)} /></label>
          <label>{tr('初始密码', 'Initial password')}<input className="m-input w-full mt-1" required minLength={6} autoComplete="new-password" type="password" value={password} onChange={e => setPassword(e.target.value)} /></label>
        </div>}
        <fieldset disabled={busy} className="space-y-2 text-sm">
          <legend className="text-xs m-muted mb-2">{tr('修改包含查看。编辑用到的关联列表会自动勾选。未勾选任何权限时，只能管理自己的账号安全。', 'Edit includes view. Required lists are selected automatically. With no permissions, operators can only manage their own sign-in security.')}</legend>
          <div className="m-subtle rounded-xl px-2 sm:px-4 py-2">
            <div className="grid grid-cols-[minmax(0,1fr)_3rem_3rem] sm:grid-cols-[1fr_5rem_5rem] text-center m-muted py-1">
              <span className="text-left">{tr('功能', 'Feature')}</span><span>{tr('查看', 'View')}</span><span>{tr('修改', 'Edit')}</span>
            </div>
            {features.map(key => {
              const label = (id: string) => NAV_ITEMS.find(item => item.id === id)?.label
              const deps = requiredBy(access, key)
              return <div key={key} className="grid grid-cols-[minmax(0,1fr)_3rem_3rem] sm:grid-cols-[1fr_5rem_5rem] items-center py-1.5 border-t m-border">
                <span className="break-words">{key === 'traffic' ? tr('流量信息和明细', 'Traffic overview and details') : label(key)}
                  {!!deps.length && <small className="block m-muted">{tr('编辑{0}时需要', 'Needed to edit {0}', deps.map(label).join(' / '))}</small>}
                </span>
                <input className="mx-auto size-4" type="checkbox" checked={!!access[key]} disabled={!!deps.length}
                  aria-label={tr('查看{0}', 'View {0}', label(key))} onChange={e => setAccess(setGrant(access, key, 'read', e.target.checked))} />
                {key !== 'traffic' && <input className="mx-auto size-4" type="checkbox" checked={access[key] === 'write'}
                  aria-label={tr('修改{0}', 'Edit {0}', label(key))} onChange={e => setAccess(setGrant(access, key, 'write', e.target.checked))} />}
              </div>
            })}
          </div>
          {editing && <p className="m-muted text-xs">{tr('保存后，这位管理员需要重新登录。', 'After saving, this operator must sign in again.')}</p>}
        </fieldset>
        <div className="flex flex-wrap gap-2 justify-end text-sm">
          {editing && <button type="button" className="m-subtle rounded-xl px-4 py-2" disabled={busy} onClick={() => select()}>{tr('取消', 'Cancel')}</button>}
          <button className="m-cocoa rounded-xl px-4 py-2" disabled={busy || !accounts}>{editing ? tr('保存权限', 'Save permissions') : tr('新增管理员', 'Add administrator')}</button>
        </div>
      </form>
    </Modal>
  )
}
