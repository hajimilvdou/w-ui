import { english, tr } from './language.ts'
import { useEffect, useState } from 'react'
import { apiFetch, formatBytes } from './format'

// --- 与 store.PortalAccess 对应，四项权限可单独开关 ---
export const portal = { trend: 1, lines: 2, template: 4, reset: 8 } as const

interface Row { label: string; up: number; down: number; billed: number }
interface Visit extends Omit<Row, 'label'> { date: string; server: string; line: string }
interface Usage { days?: Row[]; lines?: Row[]; history?: Visit[] }

/** 两侧共用计费口径，用户端由服务端从会话确定查询对象。 */
export function PortalUsage({ userID, access }: { userID?: number; access: number }) {
  const [days, setDays] = useState(7)
  const [result, setResult] = useState<Usage>()
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const url = `./api/${userID ? 'users/' + userID : 'me'}/usage?days=${days}&lang=${english ? 'en' : 'zh'}`
  useEffect(() => {
    const controller = new AbortController()
    setResult(undefined)
    setError('')
    apiFetch<Usage>(url, { signal: controller.signal })
      .then(data => { if (!controller.signal.aborted) setResult(data) })
      .catch(err => { if (!controller.signal.aborted) setError(err.message || tr('查询流量失败', 'Could not load traffic data')) })
    return () => controller.abort()
  }, [url, revision, access])

  const max = Math.max(1, ...result?.days?.map(d => d.billed) ?? [])
  return (
    <section className="space-y-3 text-sm" aria-label={tr('用量查询', 'Usage')}>
      <div className="flex items-center gap-2 flex-wrap">
        <strong className="mr-auto">{tr('流量查询', 'Traffic')} <span className="m-muted text-xs font-normal">{tr('按 UTC 日期', 'Dates in UTC')}</span></strong>
        {[7, 30].map(n => <button key={n} className={`rounded-full px-3 py-1.5 ${days === n ? 'm-cocoa' : 'm-subtle'}`}
          aria-pressed={n === days} onClick={() => setDays(n)}>{tr('近', 'Last')} {n} {tr('天', 'days')}</button>)}
        <button className="px-2 py-1.5 underline" onClick={() => setRevision(v => v + 1)}>{tr('刷新', 'Refresh')}</button>
      </div>
      {error ? <p role="alert">{error}</p> : !result ? <p role="status">{tr('正在读取用量…', 'Loading usage…')}</p> : <>
        {userID && result.history && <details open>
          <summary className="cursor-pointer py-1 font-medium">{tr('使用记录', 'Usage history')} <span className="text-xs m-muted">{tr('按天汇总，最近 100 条', 'Latest 100 daily records')}</span></summary>
          <UsageTable rows={result.history.map(row => ({ ...row, label: [row.date, row.server, row.line].join(' · ') }))} label={tr('日期 · 服务器 · 线路', 'Date · Server · Route')} />
        </details>}
        {Boolean(access & portal.trend) && result.days && <>
          <div className="flex justify-between items-baseline">
            <span>{tr('每日计费用量', 'Daily billed usage')}</span>
            <strong>{formatBytes(result.days.reduce((sum, row) => sum + row.billed, 0))}</strong>
          </div>
          <div className="flex gap-1 items-end h-24 border-b m-border" aria-hidden="true">
            {result.days.map(row => <span key={row.label} className="flex-1 rounded-t-sm" title={row.label + ' · ' + formatBytes(row.billed)}
              style={{ background: 'var(--m-rose)', height: row.billed ? `max(2px, ${100 * row.billed / max}%)` : 0 }} />)}
          </div>
          <div className="flex justify-between text-xs m-muted"><span>{result.days[0].label}</span><span>{tr('今天', 'Today')}</span></div>
          <details><summary className="cursor-pointer py-1">{tr('查看每天上传、下载和计费用量', 'View daily uploads, downloads and billed usage')}</summary>
            <UsageTable rows={result.days} label={tr('日期', 'Date')} />
          </details>
        </>}
        {Boolean(access & portal.lines) && (result.lines?.length
          ? <UsageTable rows={result.lines} label={tr('线路', 'Route')} />
          : <p className="m-muted">{tr('所选日期内暂无线路用量。', 'No route usage for the selected dates.')}</p>)}
        <p className="text-xs m-muted">{tr('计费用量按套餐方向和倍率折算。重置本期额度会保留历史记录。', 'Billed usage reflects your plan\'s traffic directions and multiplier. Resetting this period\'s quota keeps your history.')}</p>
      </>}
    </section>
  )
}

function UsageTable({ rows, label }: { rows: Row[]; label: string }) {
  return <div className="overflow-auto max-h-72">
    <table className="w-full text-xs text-right">
      <thead className="m-muted"><tr><th className="text-left py-2">{label}</th><th>{tr('上传', 'Upload')}</th><th>{tr('下载', 'Download')}</th><th>{tr('计费用量', 'Billed usage')}</th></tr></thead>
      <tbody>{rows.map((row, i) => <tr key={i} className="border-t m-border">
        <th className="text-left py-2 max-w-40 break-words font-normal">{row.label}</th>
        {[row.up, row.down, row.billed].map((amount, col) => <td key={col} className="whitespace-nowrap pl-2 tabular-nums">{formatBytes(amount)}</td>)}
      </tr>)}</tbody>
    </table>
  </div>
}
