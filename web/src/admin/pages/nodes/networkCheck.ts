import { tr } from '../../../shared/language.ts'
import { transports } from '../drool/wizardPorts.ts'
import type { ProtoKey } from '../drool/droolPresets'
import { apiFetch } from '../../../shared/format.ts'

export type NetworkRow = {
  id: number
  port: number
  protocol: 'tcp' | 'udp'
  listening: boolean
  hop?: string
  local: 'unknown' | 'managed' | 'existing' | 'none' | 'ipv4_only' | 'ipv6_only'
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
  if (!row.listening) return tr('未检测到监听，请核对服务日志、绑定地址和端口占用。', 'No listener detected. Check logs, bind address and port conflicts.')
  if (row.local === 'ipv4_only') return tr('IPv4 放行已确认，IPv6 规则未确认。', 'IPv4 rule confirmed. Check the IPv6 firewall.')
  if (row.local === 'ipv6_only') return tr('IPv6 放行已确认，IPv4 规则未确认。', 'IPv6 rule confirmed. Check the IPv4 firewall.')
  if (row.external === 'ipv4' || row.external === 'ipv6') return ''
  if (row.local === 'unknown') return tr('未确认本机放行，请检查防火墙入站规则、网卡区域及 Agent 权限。', 'Local access unconfirmed. Check inbound firewall rules, network zones and Agent permissions.')
  if (row.external === 'udp') return tr('UDP 公网可达性未验证，请核对云安全组的 UDP 规则。', 'Public UDP access is unverified. Check the UDP rules in the cloud security group.') + (row.hop ? tr('跳跃范围 {0}。', ' Hopping range {0}.', row.hop) : '')
  if (row.external === 'failed') return tr('主控连接失败。请核对本机规则、云厂商安全组、NAT 映射和上游网络。', 'Controller connection failed. Check local rules, cloud security groups, NAT mapping and upstream connectivity.')
  if (row.local === 'managed' || row.local === 'existing') return tr('服务器放行规则已确认，公网连接尚未验证。请核对云安全组。', 'Server firewall rule confirmed. Public access is unverified. Check the cloud security group.')
  return tr('公网连接尚未验证，请核对云安全组。', 'Public access is unverified. Check the cloud security group.')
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

/** 普通创建按接口指定的入口汇报。快速开通还需要逐项核对本次批量创建的结果。 */
export function networkSummary(report: NetworkReport, entries?: { ID: number; ListenPort: number; Protocol: string }[]) {
  const target = entries && new Set(entries.map(item => item.ID))
  const rows = target ? report.rows.filter(row => target.has(row.id)) : report.rows
  const details = rows.flatMap(row => {
    const issue = [networkAdvice(row), row.risk].filter(Boolean).join(' · ')
    return issue ? [`${row.port}/${row.protocol.toUpperCase()} · ${issue}`] : []
  })
  if (report.warning) details.push(report.warning)
  const missing = !rows.length || entries?.some(entry => transports(entry.Protocol as ProtoKey).some(protocol =>
    !rows.some(row => row.id === entry.ID && row.port === entry.ListenPort && row.protocol === protocol),
  ))
  if (missing && !report.warning) details.push(tr('部分入口未返回状态，请重新诊断', 'Some entries returned no status. Run diagnostics again.'))
  if (details.length) return { passed: false, message: details.join(' · '), status: 'warn' as const }

  const ports = rows.map(row => row.port).join(', ')
  const message = rows.every(row => row.local === 'managed' || row.local === 'existing')
    ? tr('端口 {0} 的服务器放行规则已确认，TCP 连接正常。', 'Server firewall rules confirmed for ports {0}. TCP connections succeeded.', ports)
    : tr('端口 {0} 已通过 TCP 连通性检查。', 'TCP connectivity confirmed for ports {0}.', ports)
  return { passed: true, message, status: 'pass' as const }
}
