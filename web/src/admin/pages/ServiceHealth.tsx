import { serverMessage } from '@shared/serverMessages'
import { english, tr } from '../../shared/language.ts'
import { useEffect, useState } from 'react'
import { RefreshCw, Users } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { Modal } from '@shared/Modal'
import type { NodeSummary } from '../types'

interface Health {
  id: number
  username: string
  issues?: string[]
  lines?: { name: string; servers: string[]; issues?: string[]; quota_warnings?: string[] }[]
  alternatives: number
  at_risk?: number
}

// --- 只在打开详情时查询影响名单，不随服务器列表轮询 ---
function HealthReport({ userID, serverID }: { userID: number; serverID?: never } | { userID?: never; serverID: number }) {
  const [rows, setRows] = useState<Health[]>()
  const [error, setError] = useState('')
  const [revision, refresh] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    setError('')
    setRows(undefined)
    const request = userID
      ? apiFetch<Health>(`./api/users/${userID}/diagnosis`, { signal }).then(item => [item])
      : apiFetch<Health[]>(`./api/nodes/${serverID}/impact`, { signal })
    request.then(items => { if (!signal.aborted) setRows(items) })
      .catch(err => { if (!signal.aborted) setError(err.message) })
    return () => controller.abort()
  }, [userID, serverID, revision])

  return <section className="text-sm space-y-3">
    <div className="flex items-center gap-3 justify-between">
      <strong>{userID ? tr('账号与线路诊断', 'Account and route diagnostics') : rows ? tr('可能受影响的用户（{0}）', 'Users potentially affected ({0})', rows.length) : tr('影响范围', 'Impact')}</strong>
      <button className="m-subtle rounded-full py-1.5 px-3 inline-flex items-center gap-1" onClick={() => refresh(n => n + 1)}>
        <RefreshCw size={14} />{tr('刷新状态', 'Refresh status')}
      </button>
    </div>
    {serverID && rows && rows.length > 0 && <div className="m-subtle p-3 rounded-xl space-y-1">
      <strong>{rows.reduce((n, row) => n + (row.lines?.length ?? 0), 0)} {tr('条用户线路依赖此机 ·', 'user routes depend on this server ·')} {rows.filter(row => !row.alternatives).length} {tr('人暂无稳妥备用线路', 'users have no reliable backup route')}</strong>
      <p className="text-xs m-muted">{tr('若此机停服，请优先给没有备用线路的用户补充授权。已用完或预计提前用完配额的服务器不计入稳妥备用。', 'If this server goes offline, prioritize users without a backup route. Servers with depleted quotas or predicted shortfalls don\'t count as reliable backups.')}</p>
    </div>}
    <p className="text-xs m-muted">{tr('按套餐授权、剩余额度和服务器上报判断。只统计自管线路，不主动测试连接。服务器配额用完不会触发面板自动停服。', 'Based on plan access, remaining allowances and server reports. Only self-hosted routes are included. No connection tests are run. Running out of data doesn\'t automatically stop the server.')}</p>
    {error ? <p role="alert">{error}</p> : !rows ? <p role="status">{tr('正在核对授权和线路…', 'Checking access and routes…')}</p>
      : !rows.length ? <p>{tr('没有可用账号依赖这台服务器。', 'No eligible accounts depend on this server.')}</p>
      : rows.map(row => <div key={row.id} className="border-t m-border pt-3 space-y-2">
        {!userID && <div className="flex justify-between gap-2 flex-wrap">
          <strong className="break-all">{row.username}</strong>
          <span className="text-xs m-muted">{row.alternatives ? tr('{0} 条备用线路状态正常', '{0} healthy backup routes', row.alternatives) : tr('暂无稳妥备用线路', 'No reliable backup route')}
            {!!row.at_risk && tr(' · 另有 {0} 条有配额风险', ' · {0} more at risk of running out of data', row.at_risk)}</span>
        </div>}
        {row.issues?.map(issue => <p key={issue} className="font-medium" style={{ color: 'var(--m-rose)' }}>{serverMessage(issue)}</p>)}
        {!row.lines?.length && <p>{tr('没有已启用的自管线路，请检查套餐选线及转发授权。外部订阅请联系提供方。', 'No active self-hosted routes. Check plan routes and forwarding access. Contact the provider for external subscriptions.')}</p>}
        {row.lines?.map((line, i) => <div key={i} className="grid sm:grid-cols-2 gap-x-4 gap-y-1 items-baseline break-words">
          <div>{line.name}<div className="text-xs m-muted">{line.servers.join(' → ')}</div></div>
          <div>
            <span style={{ color: line.issues ? 'var(--m-rose)' : 'var(--m-teal)' }}>{line.issues?.map(serverMessage).join(english ? '. ' : '。') || tr('服务器在线，配置已同步', 'Server online, settings synced')}</span>
            {line.quota_warnings?.map(note => <p key={note} style={{ color: 'var(--m-amber)' }}>{serverMessage(note)}</p>)}
          </div>
        </div>)}
      </div>)}
  </section>
}

export function UserDiagnosis({ id }: { id: number }) {
  return <HealthReport key={id} userID={id} />
}

export function ImpactDialog({ id, name, onClose }: { id: number; name: string; onClose: () => void }) {
  return <Modal open onClose={onClose} title={name + tr(' · 停服影响', ' · Outage impact')} maxWidthClass="max-w-2xl">
    <HealthReport key={id} serverID={id} />
  </Modal>
}

function problem(n: NodeSummary) {
  if (!n.online) return tr('离线', 'Offline')
  if (n.last_config_error) return tr('同步失败', 'Sync failed')
  if ((n.config_version ?? 0) > (n.applied_config_version ?? 0)) return tr('待同步', 'Sync pending')
  if (n.monthly_quota_bytes > 0 && (n.monthly_used_bytes ?? 0) >= n.monthly_quota_bytes) return tr('配额已用完', 'Quota exhausted')
}

export function ServerImpact({ nodes }: { nodes: NodeSummary[] }) {
  const [selected, setSelected] = useState<NodeSummary>()
  const problems = nodes.filter(n => !n.monitor_only && problem(n))
  return <>
    {problems.length > 0 && <section className="m-card p-4 flex flex-wrap items-center gap-3 text-sm" aria-label={tr('服务器异常', 'Server issues')}>
      <strong>{tr('查看受影响用户', 'View affected users')}</strong>
      {problems.map(n => <button key={n.id} className="m-rose-pill rounded-full px-3 py-2 flex items-center gap-2 break-all" onClick={() => setSelected(n)}>
        <Users size={16} />{n.name} · {problem(n)}
      </button>)}
    </section>}
    {selected && <ImpactDialog id={selected.id} name={selected.name} onClose={() => setSelected(undefined)} />}
  </>
}
