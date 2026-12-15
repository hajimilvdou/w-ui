import { transports } from '../drool/wizardPorts.ts'
import type { ProtoKey } from '../drool/droolPresets'
import { apiFetch } from '../../../shared/format.ts'

export type NetworkRow = {
  id: number
  port: number
  protocol: 'tcp' | 'udp'
  listening: boolean
  hop?: string
  local: 'unknown' | 'managed' | 'existing' | 'none'
  external: 'failed' | 'ipv4' | 'ipv6' | 'udp' | 'unverified'
  domain?: string
  risk?: string
}

export type NetworkReport = {
  backend: string
  auto: boolean
  pending?: boolean
  warning?: string
  managed: { port: number; protocol: string; family: number }[] | null
  rows: NetworkRow[]
}

export function networkAdvice(row: NetworkRow): string {
  if (!row.listening) return '未检测到监听，请核对服务日志、绑定地址和端口占用。'
  if (row.external === 'ipv4' || row.external === 'ipv6') return ''
  if (row.local === 'unknown') return '未确认本机放行，请检查防火墙入站规则、网卡区域及 Agent 权限。'
  if (row.external === 'udp') return 'UDP 外网未验证。请核对云安全组 UDP 入站规则' + (row.hop ? '及跳跃范围 ' + row.hop : '') + '。'
  if (row.external === 'failed') return '主控连接失败。请核对本机规则、云厂商安全组、NAT 映射和上游网络。'
  return '缺少独立且地址匹配的外部检查点，公网可达性未验证。'
}

/** 只等待配置回执，网络故障不会触发重复创建。 */
export async function checkNetwork(id: number, signal?: AbortSignal, entries: number[] = []) {
  const query = new URLSearchParams(entries.map(entry => ['entry', String(entry)]))
  const url = `./api/nodes/${id}/network-check` + (entries.length ? '?' + query : '')
  for (let attempt = 0; ; attempt++) {
    const report = await apiFetch<NetworkReport>(url, { method: 'POST', signal })
    if (!report.pending || attempt >= 4) return report
    await new Promise(resolve => setTimeout(resolve, 700))
  }
}

export function networkSummary(report: NetworkReport, entries: { ID: number; ListenPort: number; Protocol: string }[]) {
  const target = new Set(entries.map(item => item.ID))
  const rows = report.rows.filter(r => target.has(r.id))
  const missing = !entries.length || entries.some(entry => transports(entry.Protocol as ProtoKey).some(protocol =>
    !rows.some(row => row.id === entry.ID && row.port === entry.ListenPort && row.protocol === protocol),
  ))
  const issues = rows.filter(row => row.risk || networkAdvice(row))
  const detail = issues.map(row => `${row.port}/${row.protocol.toUpperCase()}`).join('、')
  const message = report.warning || (missing ? '部分入口未返回状态，请重新诊断' : detail ? '需要核对 ' + detail : '本次入口均已通过 TCP 连通性检查')
  const passed = !missing && !report.warning && !issues.length
  return { passed, message, status: passed ? 'pass' as const : 'warn' as const }
}
