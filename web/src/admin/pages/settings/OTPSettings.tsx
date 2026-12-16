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
      if (!controller.signal.aborted) notify(err.message || '无法读取二步验证状态', 'err')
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
      notify(err instanceof Error ? err.message : '生成验证器二维码失败', 'err')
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
      notify(setup ? '二步验证已开启，请保存恢复码' : '已关闭二步验证')
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存二步验证失败', 'err')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="border-t m-border pt-4 text-sm space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="font-semibold">登录二步验证</h3>
        {status && <span className={status.enabled ? 'm-teal-pill' : 'm-muted'}>
          {status.enabled ? `已开启 · 剩余 ${status.remaining} 个恢复码` : '未开启'}
        </span>}
      </div>
      {codes.length > 0 ? (
        <div className="space-y-3" role="status">
          <p>恢复码只显示这一次。手机丢失时，每个码能代替一次动态码。请保存在独立的安全位置。</p>
          <pre className="m-subtle p-3 rounded-xl text-center text-sm select-all">{codes.join('\n')}</pre>
          <div className="flex gap-2 flex-wrap">
            <button className="m-subtle px-3 py-2 rounded-xl" onClick={() => void copy(codes.join('\n'), '恢复码已复制')}>复制恢复码</button>
            <button className="m-cocoa px-3 py-2 rounded-xl" onClick={() => setCodes([])}>已妥善保存</button>
          </div>
        </div>
      ) : setup || closing ? (
        <form onSubmit={save} className="space-y-3">
          {setup && <>
            <p>用验证器 App 扫码，或输入下方密钥。登录时除了密码，还需要 App 中的 6 位动态码。</p>
            <QrCodeBox value={setup.uri} label="验证器绑定码，请勿分享" />
            <code className="block break-all select-all">{setup.secret}</code>
          </>}
          <label className="block">当前管理员密码
            <input className="m-input mt-1 w-full" type="password" autoComplete="current-password" required value={password} onChange={e => setPassword(e.target.value)} />
          </label>
          <label className="block">{setup ? '验证器动态码' : '动态码或一次性恢复码'}
            <input className="m-input mt-1 w-full" autoComplete="one-time-code" required value={code} onChange={e => setCode(e.target.value)} />
          </label>
          <div className="flex gap-2">
            <button className="m-cocoa px-3 py-2 rounded-xl" disabled={busy}>{setup ? '验证并开启' : '确认关闭并作废恢复码'}</button>
            <button className="m-subtle px-3 py-2 rounded-xl" type="button" disabled={busy} onClick={clearForm}>取消</button>
          </div>
        </form>
      ) : status && <>
        <p className="text-xs m-muted">更换手机前，请先用动态码或恢复码关闭验证，再绑定新手机。</p>
        <button disabled={busy} className="m-subtle px-3 py-2 rounded-xl" onClick={() => status.enabled ? setClosing(true) : void begin()}>
          {status.enabled ? '关闭二步验证' : '绑定验证器'}
        </button>
      </>}
    </section>
  )
}
