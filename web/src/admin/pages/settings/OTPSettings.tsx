import { tr } from '../../../shared/language.ts'
import { useEffect, useState } from 'react'
import type { ToastFn } from '@shared/apiTypes'
import { apiFetch } from '@shared/format'
import { QrCodeBox } from '@shared/QrCodeBox'
import { useCopyWithToast } from '@shared/useScopedCopy'

type Status = { enabled: boolean; remaining: number }
type Setup = { secret: string; uri: string }

export function OTPSettings({ notify, onSaved }: { notify: ToastFn; onSaved?: () => void }) {
  const [status, setStatus] = useState<Status>()
  const [setup, setSetup] = useState<Setup>()
  const [closing, setClosing] = useState(false)
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [codes, setCodes] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  const copy = useCopyWithToast(codes[0], notify)

  useEffect(() => {
    const controller = new AbortController()
    apiFetch<Status>('./api/auth/otp', { signal: controller.signal }).then(setStatus).catch(err => {
      if (!controller.signal.aborted) notify(err.message || tr('无法读取二步验证状态', 'Could not load two-factor authentication status'), 'err')
    })
    return () => controller.abort()
  }, [notify])

  function clearForm() {
    setPassword('')
    setCode('')
    setSetup(undefined)
    setClosing(false)
  }

  async function begin() {
    setBusy(true)
    try {
      setSetup(await apiFetch<Setup>('./api/auth/otp/setup', { method: 'POST' }))
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('生成验证器二维码失败', 'Could not generate the authenticator QR code'), 'err')
    } finally {
      setBusy(false)
    }
  }

  async function save(event: React.FormEvent) {
    event.preventDefault()
    setBusy(true)
    try {
      const result = await apiFetch<{ codes: string[] | null }>('./api/auth/otp', {
        method: 'PUT', body: JSON.stringify({ enabled: !!setup, secret: setup?.secret, password, code }),
      })
      const recovery = result.codes ?? []
      setCodes(recovery)
      setStatus({ enabled: !!setup, remaining: recovery.length })
      clearForm()
      onSaved?.()
      notify(setup ? tr('二步验证已开启，请保存恢复码', 'Two-factor authentication enabled. Save your recovery codes.') : tr('已关闭二步验证', 'Two-factor authentication disabled'))
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('保存二步验证失败', 'Could not save two-factor authentication settings'), 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="border-t m-border pt-4 text-sm space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="font-semibold">{tr('登录二步验证', 'Two-factor authentication')}</h3>
        {status && <span className={status.enabled ? 'm-teal-pill' : 'm-muted'}>
          {status.enabled ? tr('已开启 · 剩余 {0} 个恢复码', 'Enabled · {0} recovery codes left', status.remaining) : tr('未开启', 'Off')}
        </span>}
      </div>
      {codes.length > 0 ? (
        <div className="space-y-3" role="status">
          <p>{tr('恢复码只显示这一次。手机丢失时，每个码能代替一次动态码。请保存在独立的安全位置。', 'These codes appear only once. If you lose your phone, each code can replace one authenticator code. Store them separately in a safe place.')}</p>
          <pre className="m-subtle p-3 rounded-xl text-center text-sm select-all">{codes.join('\n')}</pre>
          <div className="flex gap-2 flex-wrap">
            <button className="m-subtle px-3 py-2 rounded-xl" onClick={() => void copy(codes.join('\n'), tr('恢复码已复制', 'Recovery codes copied'))}>{tr('复制恢复码', 'Copy recovery codes')}</button>
            <button className="m-cocoa px-3 py-2 rounded-xl" onClick={() => setCodes([])}>{tr('已妥善保存', 'I\'ve saved my codes')}</button>
          </div>
        </div>
      ) : setup || closing ? (
        <form onSubmit={save} className="space-y-3">
          {setup && <>
            <p>{tr('用验证器 App 扫码，或输入下方密钥。登录时除了密码，还需要 App 中的 6 位动态码。', 'Scan the QR code with your authenticator app or enter the key below. To sign in, enter your password and the six-digit code from the app.')}</p>
            <QrCodeBox value={setup.uri} label={tr('验证器绑定码，请勿分享', 'Authenticator setup code. Keep it private.')} />
            <code className="block break-all select-all">{setup.secret}</code>
          </>}
          <label className="block">{tr('当前管理员密码', 'Current admin password')}
            <input className="m-input mt-1 w-full" type="password" autoComplete="current-password" required value={password} onChange={e => setPassword(e.target.value)} />
          </label>
          <label className="block">{setup ? tr('验证器动态码', 'Authenticator code') : tr('动态码或一次性恢复码', 'Authenticator code or single-use recovery code')}
            <input className="m-input mt-1 w-full" autoComplete="one-time-code" required value={code} onChange={e => setCode(e.target.value)} />
          </label>
          <div className="flex gap-2">
            <button className="m-cocoa px-3 py-2 rounded-xl" disabled={busy}>{setup ? tr('验证并开启', 'Verify and enable') : tr('确认关闭并作废恢复码', 'Disable and invalidate recovery codes')}</button>
            <button className="m-subtle px-3 py-2 rounded-xl" type="button" disabled={busy} onClick={clearForm}>{tr('取消', 'Cancel')}</button>
          </div>
        </form>
      ) : status && <>
        <p className="text-xs m-muted">{tr('更换手机前，请先用动态码或恢复码关闭验证，再绑定新手机。', 'Before replacing your phone, use an authenticator or recovery code to disable two-factor authentication. Then set it up on your new phone.')}</p>
        <button disabled={busy} className="m-subtle px-3 py-2 rounded-xl" onClick={() => status.enabled ? setClosing(true) : void begin()}>
          {status.enabled ? tr('关闭二步验证', 'Disable two-factor authentication') : tr('绑定验证器', 'Set up authenticator')}
        </button>
      </>}
    </section>
  )
}
