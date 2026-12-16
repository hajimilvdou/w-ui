import { useEffect, useState } from 'react'
import { Copy, KeyRound } from 'lucide-react'
import { Modal } from '@shared/Modal'
import { useConfirm } from '@shared/ConfirmDialog'
import { apiFetch, copyToClipboard } from '@shared/format'
import { tr } from '@shared/language'
import type { ToastFn } from '../types'

const scopes = {
  'users.read': tr('查询用户', 'View users'),
  'users.create': tr('开通用户', 'Create users'),
  'users.renew': tr('续期', 'Renew users'),
  'users.status': tr('停用与启用', 'Suspend and enable'),
  'plans.read': tr('查询套餐', 'View plans'),
  'servers.read': tr('服务器状态', 'Server status'),
  'traffic.read': tr('流量统计', 'Traffic totals'),
}

type KeyInfo = { id: number; name: string; expires_at: string | null; scopes: (keyof typeof scopes)[] }

export function APIKeys({ close, notify }: { close: () => void; notify: ToastFn }) {
  const confirm = useConfirm()
  const [keys, setKeys] = useState<KeyInfo[]>()
  const [token, setToken] = useState('')
  const [revision, refresh] = useState(0)
  const [busy, setBusy] = useState(false)
  const base = new URL('./api/v1/', location.href).href

  useEffect(() => {
    const controller = new AbortController()
    apiFetch<KeyInfo[]>('./api/keys', { signal: controller.signal }).then(setKeys).catch(err => {
      if (!controller.signal.aborted) notify(err.message, 'err')
    })
    return () => controller.abort()
  }, [revision, notify])

  async function create(form: HTMLFormElement) {
    const fields = new FormData(form)
    const grants = fields.getAll('scope')
    if (!grants.length) return notify(tr('至少勾选一项权限', 'Select at least one permission'), 'err')
    const date = fields.get('expiry') as string
    setBusy(true)
    try {
      const key = await apiFetch<{ token: string }>('./api/keys', {
        method: 'POST',
        body: JSON.stringify({ name: fields.get('name'), scopes: grants, expires_at: date ? new Date(date).toISOString() : null }),
      })
      setToken(key.token)
      refresh(v => v + 1)
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('创建密钥失败', 'Could not create key'), 'err')
    } finally {
      setBusy(false)
    }
  }

  async function revoke(key: KeyInfo) {
    if (!await confirm({
      title: tr('撤销密钥', 'Revoke key'), danger: true, confirmLabel: tr('撤销', 'Revoke'),
      message: tr('使用「{0}」的系统将立即失去访问权限。', 'Systems using “{0}” will lose access immediately.', key.name),
    })) return
    setBusy(true)
    try {
      await apiFetch('./api/keys/' + key.id, { method: 'DELETE' })
      setKeys(list => list?.filter(item => item.id !== key.id))
      setToken('')
      notify(tr('已撤销密钥', 'Key revoked'))
    } catch (err) {
      notify(err instanceof Error ? err.message : tr('撤销失败', 'Could not revoke key'), 'err')
    } finally {
      setBusy(false)
    }
  }

  async function copy(text: string) {
    if (await copyToClipboard(text)) notify(tr('已复制', 'Copied'))
    else notify(tr('请选中文本手动复制', 'Select the text to copy manually'), 'err')
  }

  return <Modal open title={tr('API 密钥', 'API keys')} maxWidthClass="max-w-2xl" onClose={() => { if (!busy) close() }} hideCloseButton={busy}>
    <div className="space-y-5 text-sm">
      <div className="flex gap-2 items-center">
        <strong>{tr('接口地址', 'Base URL')}</strong>
        <a className="ml-auto underline" href="https://github.com/hajimilvdou/w-ui/blob/main/docs/api.md" target="_blank" rel="noreferrer">{tr('接口文档', 'API documentation')}</a>
      </div>
      <div className="flex gap-2 items-center">
        <code className="break-all select-all m-subtle p-3 rounded-xl flex-1">{base}</code>
        <button className="p-2" aria-label={tr('复制接口地址', 'Copy base URL')} onClick={() => void copy(base)}><Copy size={18} /></button>
      </div>
      {token ? <div className="m-subtle rounded-xl p-4 space-y-3">
        <strong role="status">{tr('密钥仅显示一次，请立即保存到安全的地方。', 'This key is shown only once. Save it securely now.')}</strong>
        <code className="block break-all select-all">{token}</code>
        <div className="flex flex-wrap gap-4">
          <button className="m-cocoa rounded-xl px-4 py-2" onClick={() => void copy(token)}>{tr('复制密钥', 'Copy key')}</button>
          <button onClick={() => setToken('')}>{tr('已保存，隐藏密钥', 'Saved, hide key')}</button>
        </div>
      </div> : <form className="space-y-4" onSubmit={e => { e.preventDefault(); void create(e.currentTarget) }}>
        <div className="grid sm:grid-cols-2 gap-3">
          <label>{tr('密钥名称', 'Key name')}<input className="m-input w-full mt-1" name="name" autoComplete="off" maxLength={64} required placeholder={tr('例如 订单系统', 'e.g. Billing')} /></label>
          <label className="min-w-0">{tr('到期时间（本地时间，可选）', 'Expiry (local time, optional)')}<input type="datetime-local" className="m-input w-full min-w-0 mt-1" name="expiry" /></label>
        </div>
        <fieldset className="grid grid-cols-1 min-[360px]:grid-cols-2 sm:grid-cols-3 gap-3">
          <legend className="mb-2 m-muted">{tr('只勾选业务需要的权限', 'Select only the permissions this system needs')}</legend>
          {Object.entries(scopes).map(([id, label]) => <label className="flex items-start gap-2" key={id}>
            <input name="scope" value={id} type="checkbox" className="mt-1" />
            <span className="min-w-0 break-words">{label}<code className="m-muted block text-xs">{id}</code></span>
          </label>)}
        </fieldset>
        <button className="m-cocoa rounded-xl inline-flex items-center gap-2 px-4 py-2" disabled={busy}>
          <KeyRound size={16} />{tr('创建密钥', 'Create key')}
        </button>
      </form>}
      <ul className="divide-y m-border">
        {keys?.map(key => <li key={key.id} className="flex items-center py-3 gap-3">
          <div className="flex-1 min-w-0 break-words">
            <strong>{key.name}</strong>
            <p className="m-muted text-xs py-1">{key.scopes.map(scope => scopes[scope]).join(' · ')}</p>
            <p className="text-xs">{!key.expires_at ? tr('长期', 'No expiry') : tr('到期时间 {0}', 'Expires {0}', new Date(key.expires_at).toLocaleString())}</p>
          </div>
          <button className="text-red-500 px-2 py-2" disabled={busy || !!token} onClick={() => void revoke(key)}>{tr('撤销', 'Revoke')}</button>
        </li>)}
      </ul>
    </div>
  </Modal>
}
