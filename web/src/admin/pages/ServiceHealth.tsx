import { useEffect, useState } from 'react'
import { RefreshCw, Users } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { Modal } from '@shared/Modal'
import type { NodeSummary } from '../types'

interface Health {
  id: number
  username: string
  issues?: string[]
  lines?: { name: string; servers: string[]; issues?: string[] }[]
  alternatives: number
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
      <strong>{userID ? '账号与线路诊断' : rows ? `可能受影响的用户（${rows.length}）` : '影响范围'}</strong>
      <button className="m-subtle rounded-full py-1.5 px-3 inline-flex items-center gap-1" onClick={() => refresh(n => n + 1)}>
        <RefreshCw size={14} />刷新状态
      </button>
    </div>
    <p className="text-xs m-muted">按套餐授权、剩余额度和服务器上报判断。仅含自管线路，未进行连接测试。</p>
    {error ? <p role="alert">{error}</p> : !rows ? <p role="status">正在核对授权和线路…</p>
      : !rows.length ? <p>没有可用账号依赖这台服务器。</p>
      : rows.map(row => <div key={row.id} className="border-t m-border pt-3 space-y-2">
        {!userID && <div className="flex justify-between gap-2 flex-wrap">
          <strong className="break-all">{row.username}</strong>
          <span className="text-xs m-muted">{row.alternatives ? `另有 ${row.alternatives} 条自管线路状态正常` : '暂无状态正常的备用自管线路'}</span>
        </div>}
        {row.issues?.map(issue => <p key={issue} className="font-medium" style={{ color: 'var(--m-rose)' }}>{issue}</p>)}
        {!row.lines?.length && <p>没有已启用的自管线路，请检查套餐选线及转发授权。外部订阅请联系提供方。</p>}
        {row.lines?.map((line, i) => <div key={i} className="grid sm:grid-cols-2 gap-x-4 gap-y-1 items-baseline break-words">
          <div>{line.name}<div className="text-xs m-muted">{line.servers.join(' → ')}</div></div>
          <div className="text-sm" style={{ color: line.issues ? 'var(--m-rose)' : 'var(--m-teal)' }}>{line.issues?.join('。') || '服务器在线，配置已同步'}</div>
        </div>)}
      </div>)}
  </section>
}

export function UserDiagnosis({ id }: { id: number }) {
  return <HealthReport key={id} userID={id} />
}

export function ServerImpact({ nodes }: { nodes: NodeSummary[] }) {
  const [selected, setSelected] = useState<NodeSummary>()
  const problems = nodes.filter(n => !n.monitor_only && (!n.online || n.last_config_error || (n.config_version ?? 0) > (n.applied_config_version ?? 0)))
  return <>
    {problems.length > 0 && <section className="m-card p-4 flex flex-wrap items-center gap-3 text-sm" aria-label="服务器异常">
      <strong>查看受影响用户</strong>
      {problems.map(n => <button key={n.id} className="m-rose-pill rounded-full px-3 py-2 flex items-center gap-2 break-all" onClick={() => setSelected(n)}>
        <Users size={16} />{n.name} · {!n.online ? '离线' : n.last_config_error ? '同步失败' : '待同步'}
      </button>)}
    </section>}
    {selected && <Modal open onClose={() => setSelected(undefined)} title={selected.name} maxWidthClass="max-w-2xl">
      <HealthReport serverID={selected.id} />
    </Modal>}
  </>
}
