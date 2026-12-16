import { useEffect, useState } from 'react'
import { Eye, RefreshCw } from 'lucide-react'
import { apiFetch, formatBytes, formatLimitSpeed } from '@shared/format'
import { tr } from '@shared/language'
import type { Feature } from '../permissions'
import type { ChainRouteModel, InboundModel, NodeSummary, PlanModel, SubTemplateModel, UserSummary } from '../types'
import { NAV_ITEMS } from '../navigation'

// --- 查看账号仅请求本页数据，不加载编辑器及其关联资源。 ---
const name = tr('名称', 'Name')
const status = tr('状态', 'Status')
const speed = tr('限速', 'Speed limit')
const quota = (bytes: number) => bytes ? formatBytes(bytes) : tr('不限', 'Unlimited')
const enabled = (on: boolean) => on ? tr('启用', 'Enabled') : tr('停用', 'Disabled')

function list<T>(path: string, headers: string[], cells: (row: T) => (string | number)[]) {
  return { headers, load: async (signal: AbortSignal) => {
    const data = await apiFetch<T[]>('./api/' + path, { signal })
    return data.map(cells)
  } }
}

const pages = {
  users: list<UserSummary>('users', [tr('用户名', 'Username'), tr('套餐', 'Plan'), status, tr('已用 / 额度', 'Used / allowance'), speed, tr('到期', 'Expires')],
    u => [u.id, u.username, u.plan_name, enabled(u.enabled), formatBytes(u.traffic_used_bytes) + ' / ' + quota(u.traffic_limit_bytes), formatLimitSpeed(u.speed_limit_kbps), u.expire_at ? new Date(u.expire_at).toLocaleDateString() : tr('长期', 'No expiry')]),
  plans: list<PlanModel>('plans', [name, tr('流量额度', 'Allowance'), speed, tr('有效天数', 'Days valid')],
    p => [p.ID, p.Name, quota(p.TrafficLimitBytes), formatLimitSpeed(p.SpeedLimitKbps), p.DefaultExpireDays || tr('长期', 'No expiry')]),
  servers: list<NodeSummary>('nodes', [name, status, tr('本周期已用', 'Used this cycle'), tr('月额度', 'Monthly allowance')],
    n => [n.id, n.name, n.online ? tr('在线', 'Online') : tr('离线', 'Offline'), formatBytes(n.monthly_used_bytes), quota(n.monthly_quota_bytes)]),
  nodes: list<InboundModel>('inbounds', [name, tr('协议', 'Protocol'), tr('端口', 'Port'), status],
    n => [n.ID, n.Name, n.Protocol, n.ListenPort, enabled(n.Enabled)]),
  chains: list<ChainRouteModel>('chains', [name, tr('类型', 'Type'), tr('中转服务器 ID', 'Relay server ID'), status],
    c => [c.ID, c.Name, c.ChainType, c.TransitNodeID, enabled(c.Enabled)]),
  templates: list<SubTemplateModel>('templates', [name, tr('客户端', 'Client'), tr('用户可见', 'Visible to users')],
    t => [t.ID, t.Name, t.ClientFamily, t.UserVisible ? tr('是', 'Yes') : tr('否', 'No')]),
}

export function ReadOnlyPage({ page }: { page: Exclude<Feature, 'traffic'> }) {
  const { headers, load } = pages[page]
  const [rows, setRows] = useState<(string | number)[][]>()
  const [error, setError] = useState('')
  const [revision, refresh] = useState(0)
  const [query, setQuery] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    setError('')
    load(controller.signal).then(setRows).catch(err => {
      if (!controller.signal.aborted) setError(err.message)
    })
    return () => controller.abort()
  }, [load, revision])
  const filtered = rows?.filter(row => row.join(' ').toLowerCase().includes(query.trim().toLowerCase()))
  return <section className="m-card p-5 space-y-4">
    <header className="flex flex-wrap items-center gap-3">
      <h2 className="text-lg font-bold">{NAV_ITEMS.find(item => item.id === page)?.label}</h2>
      <span className="m-teal-pill flex items-center gap-1"><Eye size={14} />{tr('仅查看', 'View only')}</span>
      <input className="m-input ml-auto min-w-0" type="search" placeholder={tr('搜索当前列表', 'Search this list')} value={query} onChange={e => setQuery(e.target.value)} />
      <button className="m-subtle p-3 rounded-xl" onClick={() => refresh(v => v + 1)} aria-label={tr('刷新', 'Refresh')}><RefreshCw size={16} /></button>
    </header>
    {error ? <p role="alert">{error}</p> : !filtered ? <p>{tr('加载中…', 'Loading…')}</p> :
      !filtered.length ? <p className="m-muted">{tr('暂无匹配记录', 'No matching records')}</p> :
      <div className="overflow-x-auto">
        <table className="w-full text-sm text-left">
          <thead className="m-muted"><tr>{['ID', ...headers].map(h => <th className="py-3 pr-4" key={h}>{h}</th>)}</tr></thead>
          <tbody>{filtered.map(row => <tr className="border-t m-border" key={row[0]}>
            {row.map((value, i) => <td key={i} className="pr-4 py-3">{value}</td>)}
          </tr>)}</tbody>
        </table>
      </div>}
  </section>
}
