import { useEffect, useState } from 'react'
import { ShieldCheck } from 'lucide-react'
import { Modal } from '@shared/Modal'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import type { ToastFn } from '../types'

type Account = { id: number; username: string; otp: boolean; owner: boolean }

export function Administrators({ close, notify }: { close: () => void; notify: ToastFn }) {
  const confirm = useConfirm()
  const [accounts, setAccounts] = useState<Account[]>()
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [revision, setRevision] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    apiFetch<Account[]>('./api/admins', { signal: controller.signal }).then(setAccounts).catch(err => {
      if (!controller.signal.aborted) notify(err.message || '加载管理员失败', 'err')
    })
    return () => controller.abort()
  }, [revision, notify])

  async function change(target?: Account, remove = false) {
    const action = !target ? '新增管理员' : remove ? '删除管理员' : '重置二步验证'
    if (target && !await confirm({
      title: action, danger: true, confirmLabel: action,
      message: remove ? `删除「${target.username}」并结束其所有会话，不会删除已创建的用户和套餐。`
        : `重置「${target.username}」的验证器、作废恢复码并结束其会话。下次登录只需要密码，请先确认本人身份。`,
    })) return
    setBusy(true)
    try {
      const path = target ? `/${target.id}${remove ? '' : '/reset-otp'}` : ''
      await apiFetch('./api/admins' + path, {
        method: remove ? 'DELETE' : 'POST',
        body: target ? undefined : JSON.stringify({ username: name.trim(), password }),
      })
      setPassword('')
      setName('')
      setRevision(v => v + 1)
      notify(action + '成功')
    } catch (err) {
      notify(err instanceof Error ? err.message : action + '失败', 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal open title="管理员" maxWidthClass="max-w-2xl" onClose={close} hideCloseButton={busy}>
      <p className="text-sm m-muted">业务管理员可以管理用户、套餐、服务器与线路。系统设置、证书、备份、升级和管理员管理由主管理员负责。</p>
      <ul className="my-4 divide-y m-border">
        {accounts?.map(a => (
          <li key={a.id} className="py-3 flex flex-wrap gap-2 items-center text-sm">
            <ShieldCheck size={18} />
            <strong className="break-all">{a.username}</strong>
            <span className="m-muted">{a.owner ? '主管理员' : '业务管理员'}</span>
            <span className={a.otp ? 'm-teal-pill' : 'm-muted'}>二步验证{a.otp ? '已开' : '未开'}</span>
            {!a.owner && <div className="ml-auto flex items-center gap-2">
              {a.otp && <button className="m-subtle px-3 py-2 rounded-xl" disabled={busy} onClick={() => void change(a)}>重置二步验证</button>}
              <button className="text-red-500 px-2 py-2" disabled={busy} onClick={() => void change(a, true)}>删除</button>
            </div>}
          </li>
        ))}
      </ul>
      <form className="space-y-3 border-t m-border pt-4" onSubmit={e => { e.preventDefault(); void change() }}>
        <h3 className="font-semibold">新增业务管理员</h3>
        <div className="grid sm:grid-cols-2 gap-3 text-sm">
          <label>登录名<input className="m-input w-full mt-1" required autoComplete="off" value={name} onChange={e => setName(e.target.value)} /></label>
          <label>初始密码<input className="m-input w-full mt-1" required minLength={6} autoComplete="new-password" type="password" value={password} onChange={e => setPassword(e.target.value)} /></label>
        </div>
        <button className="m-cocoa rounded-xl px-4 py-2 text-sm" disabled={busy || !accounts}>新增管理员</button>
      </form>
    </Modal>
  )
}
