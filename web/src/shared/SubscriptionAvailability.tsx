import { serverMessage } from './serverMessages'
import { tr } from './language.ts'
import { useEffect, useState } from 'react'
import { apiFetch } from './format'

const labels = { clash: 'Clash', surge: 'Surge', singbox: 'sing-box', base64: 'Base64' }
type Format = keyof typeof labels
const formats = Object.keys(labels) as Format[]
const clients = { shadowrocket: 'base64', stash: 'clash', v2rayng: 'base64' } as const

export type Availability = Record<Format, { count: number; skipped?: string[] }>
export interface PlanImpact {
  availability: Availability
  members?: number
  total: number
  added?: string[]
  removed?: string[]
  limited?: { name: string; speed: number; connections: number; quota: number }[]
  reset_day?: number
  unavailable?: boolean
}

/** 仅列出真正限制了用量、速度或连接数的自管线路。 */
export function lineSummary(impact: PlanImpact) {
  return impact.limited?.map(line => [
    line.name,
    line.speed && line.speed + ' Mbps',
    line.connections && line.connections + tr(' 个连接', ' connections'),
    line.quota && line.quota + ' GB',
  ].filter(Boolean).join(' · ')).join('、')
}

/** 通用链接由客户端请求时选择格式，专用链接按实际编译结果判断。 */
export function canExport(data: Availability | undefined, client: Format | keyof typeof clients | 'auto') {
  if (!data) return false
  if (client === 'auto') return formats.some(key => data[key].count > 0)
  const format = client in clients ? clients[client as keyof typeof clients] : client as Format
  return data[format].count > 0
}

/** 只在交付或对比套餐时读取。切换用户时不展示上一个账号的结果。 */
export function usePlanImpact(userID?: number, planID?: number) {
  const [state, setState] = useState<{ url: string; data?: PlanImpact; error?: string }>()
  const url = userID ? `./api/users/${userID}/compatibility${planID ? '?plan_id=' + planID : ''}` : ''
  useEffect(() => {
    if (!url) return
    const controller = new AbortController()
    const { signal } = controller
    apiFetch<PlanImpact>(url, { signal })
      .then(data => { if (!signal.aborted) setState({ url, data }) })
      .catch(err => { if (!signal.aborted) setState({ url, error: err.message || tr('查询线路失败', 'Could not load routes') }) })
    return () => controller.abort()
  }, [url])
  return state?.url === url ? state : undefined
}

/** 同一线路即使提供两个地址也只计一次。 */
export function SubscriptionAvailability({ data, error }: { data?: Availability; error?: string }) {
  if (error) return <p role="alert" className="m-amber-pill rounded-xl p-3">{error}</p>
  if (!data) return <p role="status" className="m-muted text-sm">{tr('正在核对各客户端可用线路…', 'Checking available routes for each client…')}</p>
  const excluded = formats.filter(key => data[key].skipped?.length)
  return (
    <div className="space-y-2 text-[13px]">
      <p className="m-muted">{tr('以下为可导入的线路数。通用链接会根据客户端选择格式，实际连通情况请在客户端查看。', 'These counts show how many routes you can import. The universal link picks a format for your client. Check connectivity in the client.')}</p>
      <div className="flex flex-wrap gap-2" aria-label={tr('各格式可导入的线路数', 'Importable routes by format')}>
        {formats.map(key => (
          <span key={key} className={`rounded-lg px-2.5 py-1 font-medium ${data[key].count ? 'm-subtle' : 'm-amber-pill'}`}>
            {labels[key]} · {data[key].count} {tr('条', 'routes')}
          </span>
        ))}
      </div>
      {!canExport(data, 'auto') && <p role="alert">{tr('没有可导入的线路，请检查套餐分配和入口地址。', 'No routes to import. Check the plan assignment and entry address.')}</p>}
      {excluded.length > 0 && (
        <details className="m-muted">
          <summary className="cursor-pointer">{tr('部分格式会跳过线路，查看原因', 'Some formats skip routes. See why.')}</summary>
          <div className="max-h-40 overflow-auto py-2 space-y-2 break-words">
            {excluded.map(key => <div key={key}><strong>{labels[key]}</strong>　{data[key].skipped?.map(serverMessage).join(tr('、', ', '))}</div>)}
          </div>
        </details>
      )}
    </div>
  )
}
