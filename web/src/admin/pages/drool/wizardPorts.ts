import { tr } from '../../../shared/language.ts'
import type { CheckGateResult, PreflightResp, ProtoKey } from './droolPresets'

const defaults: Record<ProtoKey, number> = {
  vless: 20443, anytls: 20543, hysteria2: 20643, trojan: 20743,
  vmess: 8443, ss2022: 20843, socks5: 20943, http: 21043,
}

type Ports = Record<ProtoKey, number>
type Transport = 'tcp' | 'udp'
type Endpoint = { port: number; protocol: Transport }

/** 与向导生成的监听配置对应，双协议端口逐项核对。 */
export function transports(key: ProtoKey): Transport[] {
  if (key === 'hysteria2') return ['udp']
  if (key === 'ss2022' || key === 'socks5') return ['tcp', 'udp']
  return ['tcp']
}

/** 用户清空的端口保留为空，避免未确认就改回推荐值。 */
export function wizardPorts(
  keys: ProtoKey[], snapshot: PreflightResp | null, edits: Partial<Record<ProtoKey, string>>, cdnPorts: number[],
): Ports {
  const ports = { ...defaults, ...snapshot?.suggested_port_map }
  for (const key of keys) {
    const value = edits[key]
    if (value !== undefined) ports[key] = Number(value)
  }
  if (cdnPorts.length && keys.includes('vmess') && edits.vmess === undefined) {
    const reserved = new Set([
      ...(snapshot?.env.listening_tcp ?? []), ...(snapshot?.db_listeners?.tcp ?? snapshot?.db_used_ports ?? []),
      ...keys.filter(key => key !== 'vmess').map(key => ports[key]),
    ])
    ports.vmess = cdnPorts.find(port => !reserved.has(port)) ?? ports.vmess
  }
  return ports
}

/** 检查、预览和部署共用同一组端口。只比较实际占用相同传输协议的监听。 */
export function wizardEndpoints(keys: ProtoKey[], ports: Ports, hop: string, snapshot: PreflightResp | null): Endpoint[] {
  if (!keys.length) throw new Error(tr('请至少选择一种协议', 'Select at least one protocol'))
  const endpoints: Endpoint[] = []
  const used = new Set<string>()
  for (const key of keys) {
    const port = ports[key]
    if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error(tr('{0} 端口请填写 1 到 65535 之间的整数', 'Enter a whole number from 1 to 65535 for the {0} port', key))
    for (const protocol of transports(key)) {
      const label = `${port}/${protocol.toUpperCase()}`
      const assigned = snapshot?.db_listeners?.[protocol] ?? snapshot?.db_used_ports
      if (assigned?.includes(port)) throw new Error(tr('{0} 已分配给其他配置，请更换端口', '{0} is already assigned. Choose a different port.', label))
      if (used.has(label)) throw new Error(tr('多个协议重复使用 {0}，请分别设置端口', 'Multiple protocols use {0}. Set a separate port for each.', label))
      const listening = protocol === 'tcp' ? snapshot?.env.listening_tcp : snapshot?.env.listening_udp
      if (snapshot?.env_checked && listening?.includes(port)) throw new Error(tr('目标服务器上的 {0} 已被占用', '{0} is already in use on the target server', label))
      used.add(label)
      endpoints.push({ port, protocol })
    }
  }
  if (keys.includes('hysteria2') && hop.trim()) {
    const match = /^(\d+)\s*-\s*(\d+)$/.exec(hop.trim())
    const start = Number(match?.[1])
    const end = Number(match?.[2])
    if (!match || start < 1 || end > 65535 || start >= end) throw new Error(tr('跳跃端口请填写 1 到 65535 之间的递增范围', 'Enter an ascending port hopping range between 1 and 65535'))
    for (const { port, protocol } of endpoints) {
      if (protocol === 'udp' && port !== ports.hysteria2 && port >= start && port <= end) {
        throw new Error(tr('跳跃范围与其他协议的 UDP 端口 {0} 冲突', 'The hopping range conflicts with another protocol’s UDP port {0}', port))
      }
    }
  }
  return endpoints
}

/** 未知防火墙规则不能当作已放行。 */
export function portAllowed(env: PreflightResp['env'], port: number, protocol: Transport) {
  if (!env.ufw_active && !env.firewalld_active) return !env.firewall_active && (!env.firewall_backend || env.firewall_backend === 'none')
  const ranges = env.ufw_active
    ? (protocol === 'udp' ? env.ufw_allowed_udp : env.ufw_allowed_tcp)
    : (protocol === 'udp' ? env.firewalld_allowed_udp : env.firewalld_allowed_tcp)
  return !!ranges?.some(rule => port >= rule.start && port <= rule.end)
}

/** 只核对节点回报的端口与规则，云安全组仍由管理员确认。 */
export function checkWizardPorts(snapshot: PreflightResp, keys: ProtoKey[], ports: Ports, hop: string): CheckGateResult {
  const endpoints = wizardEndpoints(keys, ports, hop, snapshot)
  if (!snapshot.env_checked) return { passed: false, status: 'warn', message: tr('未获取目标节点的环境信息，无法确认端口状态。', 'Node environment unavailable. Cannot verify port status.') }
  const blocked = endpoints.filter(({ port, protocol }) => !portAllowed(snapshot.env, port, protocol))
  if (blocked.length) {
    return {
      passed: false, status: 'warn',
      message: tr('未能确认以下端口已放行：', 'Couldn\'t verify access to these ports:') + blocked.map(e => `${e.port}/${e.protocol.toUpperCase()}`).join('、'),
      detail: { needs_firewall_open: true },
    }
  }
  const extra = keys.includes('hysteria2') && hop.trim() ? tr('及跳跃范围', 'and the hopping range') : ''
  return { passed: true, status: 'pass', message: tr('已核对 {0} 个监听端口，云安全组{1}需另行确认。', 'Checked {0} listening ports. Verify cloud security groups{1} separately.', endpoints.length, extra) }
}

/** 切换目标或重发请求后，旧回执和旧请求的清理逻辑都失效。 */
export class WizardRequest {
  private generation = 0

  invalidate() {
    this.generation++
  }

  begin() {
    const current = ++this.generation
    return () => current === this.generation
  }
}
