import { tr } from '../../../shared/language.ts'
import { useEffect, useState } from 'react'
import { Download, LockKeyhole } from 'lucide-react'
import { apiFetch, downloadBlob } from '@shared/format'
import type { ToastFn } from '@shared/apiTypes'

interface Schedule { enabled: boolean; hour: number; keep: number }
interface Snapshots { schedule: Schedule; dates: string[] }

export function BackupSchedule({ notify }: { notify: ToastFn }) {
  const [plan, setPlan] = useState<Schedule>()
  const [dates, setDates] = useState<string[]>([])
  const [date, setDate] = useState('')
  const [password, setPassword] = useState('')
  const [repeat, setRepeat] = useState('')
  const [error, setError] = useState('')
  const [refresh, reload] = useState(0)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    apiFetch<Snapshots>('./api/backup/schedule', { signal }).then(data => {
      if (signal.aborted) return
      setPlan(current => current ?? data.schedule)
      setError('')
      setDates(data.dates)
      setDate(current => data.dates.includes(current) ? current : '')
    }).catch(err => { if (!signal.aborted) setError(err.message) })
    return () => controller.abort()
  }, [refresh])

  async function save() {
    setBusy(true)
    try {
      await apiFetch('./api/backup/schedule', { method: 'PUT', body: JSON.stringify(plan) })
      notify(tr('备份计划已保存', 'Backup schedule saved'))
    } catch (err: any) { notify(err.message, 'err') }
    finally { setBusy(false) }
  }

  async function download() {
    if ([...password.trim()].length < 10) return notify(tr('迁移密码至少需要 10 个字符', 'Migration password must have at least 10 characters'), 'err')
    if (repeat !== password) return notify(tr('两次输入的密码不一致', 'Passwords do not match'), 'err')
    setBusy(true)
    try {
      const file = await apiFetch<Blob>('./api/backup/migration', { method: 'POST', body: JSON.stringify({ date, password }) })
      if (!downloadBlob(file, `w-ui-${date || new Date().toISOString().slice(0, 10)}.wui`)) throw new Error(tr('浏览器未能保存文件', 'Browser couldn\'t save the file'))
      setPassword('')
      setRepeat('')
      notify(tr('已生成加密迁移包，请将密码分开保管', 'Encrypted migration package created. Store its password separately.'))
    } catch (err: any) { notify(err.message, 'err') }
    finally { setBusy(false) }
  }

  return <section className="m-card p-5 sm:p-6 space-y-5 text-sm">
    <div className="flex items-baseline justify-between gap-2">
      <h3 className="font-bold text-base">{tr('定时备份', 'Scheduled backups')}</h3>
      <button className="m-muted underline" disabled={busy} onClick={() => reload(n => n + 1)}>{tr('刷新备份列表', 'Refresh backup list')}</button>
    </div>
    {error && <p role="alert">{error}</p>}
    {plan ? <form onSubmit={e => { e.preventDefault(); void save() }}>
      <fieldset className="flex flex-wrap gap-3 items-center" disabled={busy}>
        <label className="flex gap-2 items-center">
          <input type="checkbox" checked={plan.enabled} onChange={e => setPlan({ ...plan, enabled: e.target.checked })} />{tr('每天备份到主控', 'Back up to the controller daily')}
        </label>
        <label>{tr('北京时间', 'Beijing time')} <select className="m-input" value={(plan.hour + 8) % 24}
          onChange={e => setPlan({ ...plan, hour: (Number(e.target.value) + 16) % 24 })}>
          {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{String(h).padStart(2, '0')}:00</option>)}
        </select></label>
        <label>{tr('保留', 'Keep')} <input className="m-input w-20" type="number" required min={1} max={30} value={plan.keep || ''}
          onChange={e => setPlan({ ...plan, keep: Number(e.target.value) })} /> {tr('份', 'backups')}</label>
        <button className="m-cocoa rounded-xl px-4 py-2">{tr('保存计划', 'Save schedule')}</button>
      </fieldset>
      <p className="m-muted text-xs leading-relaxed mt-3">{tr('最近备份（UTC）', 'Latest backup (UTC)')} {dates[0] || tr('暂无', 'None')}{tr('。每天最多一份，错过时间会在当天补做。新备份完成后才清理旧文件，停用会保留现有文件。', '. Missed backups run later the same day, at most once a day. Old files are removed only after a new backup succeeds. Turning off backups keeps existing files.')}</p>
    </form> : !error && <p role="status">{tr('正在读取备份计划…', 'Loading backup schedule…')}</p>}
    <form className="border-t m-border pt-5 space-y-3" onSubmit={e => { e.preventDefault(); void download() }}>
      <h3 className="font-bold text-base flex items-center gap-2"><LockKeyhole size={17} />{tr('迁移到另一台主控', 'Move to another controller')}</h3>
      <p className="m-muted leading-relaxed">{tr('选择数据，设置一次迁移密码。下载的 .wui 文件已加密，密码丢失后无法找回。', 'Choose your data and set a migration password. The downloaded .wui file is encrypted. A lost password cannot be recovered.')}</p>
      <fieldset disabled={busy} className="grid gap-3 sm:grid-cols-2">
        <label className="sm:col-span-2">{tr('备份来源', 'Backup source')}
          <select className="m-input w-full mt-1" value={date} onChange={e => setDate(e.target.value)}>
            <option value="">{tr('当前数据（立即生成）', 'Current data (create now)')}</option>
            {dates.map(day => <option value={day} key={day}>{day} {tr('定时备份（UTC）', 'Scheduled backup (UTC)')}</option>)}
          </select>
        </label>
        <label>{tr('迁移密码', 'Migration password')}<input className="m-input w-full mt-1" type="password" required autoComplete="new-password" placeholder={tr('至少 10 个字符', 'At least 10 characters')} value={password} onChange={e => setPassword(e.target.value)} /></label>
        <label>{tr('再次输入', 'Confirm password')}<input className="m-input w-full mt-1" type="password" required autoComplete="new-password" value={repeat} onChange={e => setRepeat(e.target.value)} /></label>
        <button className="m-cocoa rounded-xl px-4 py-2 inline-flex items-center justify-center gap-2"><Download size={16} />{tr('下载加密迁移包', 'Download encrypted migration package')}</button>
      </fieldset>
    </form>
    <a href="./api/backup/download" download data-backup-download="true" className="underline inline-block text-xs m-muted">{tr('仅下载当前数据库（.db，未加密）', 'Download current database only (.db, unencrypted)')}</a>
  </section>
}
