import type { CheckGateResult } from './droolPresets'
import type { WizardInbound } from './wizardInbounds'

type Entry = Pick<WizardInbound, 'Protocol' | 'ListenPort'>

/** 只核对本次向导的实际导出结果。错误消息不携带订阅地址和响应原文。 */
export async function verifyWizardClash(subToken: string, planTag: string, entries: Entry[]) {
  if (!entries.length) throw new Error('缺少已确认的入口，无法核对订阅')
  const timeout = new AbortController()
  const timer = setTimeout(() => timeout.abort(), 20000)
  try {
    const response = await fetch('/s/' + encodeURIComponent(subToken) + '?t=clash', {
      credentials: 'omit', redirect: 'error', cache: 'no-store', signal: timeout.signal,
      headers: { 'X-WUI-Wizard': planTag },
    }).catch(() => {
      throw new Error('未能获取订阅，请核对访问策略后重试')
    })
    if (response.status !== 200) throw new Error(`订阅返回 HTTP ${response.status}，请核对访问策略后重试`)
    const type = response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase()
    const size = Number(response.headers.get('X-WUI-Clash-Bytes'))
    const delivered = response.headers.get('X-WUI-Clash-Entries')?.split(',') ?? []
    if (type !== 'text/yaml' || !Number.isSafeInteger(size) || size <= 0 || delivered.length === 0) {
      throw new Error('未收到有效的 Clash 入口回执，请核对节点分配和订阅内容')
    }
    const missing = entries.filter(row => !delivered.includes(row.Protocol + ':' + row.ListenPort))
    if (missing.length) {
      const labels = missing.map(row => row.Protocol.toUpperCase() + ' / ' + row.ListenPort)
      throw new Error('Clash 订阅缺少本次入口 ' + labels.join('、'))
    }
    if (delivered.length !== entries.length || new Set(delivered).size !== entries.length) {
      throw new Error('订阅入口与本次搭建不一致，请核对套餐节点')
    }
    const bytes = await response.arrayBuffer().catch(() => null)
    if (bytes?.byteLength !== size) throw new Error('订阅内容接收不完整，请重试校验')
  } finally {
    clearTimeout(timer)
  }
}

/** 只采信与首个入口匹配的端口回执，不能把空闲或未知状态当作监听成功。 */
export function wizardPortResult(result: CheckGateResult | null, entry: Entry, protocol: 'tcp' | 'udp'): CheckGateResult {
  const detail = result?.detail
  if (detail?.port === entry.ListenPort && detail.protocol === protocol) {
    if (result?.passed === false && typeof result.message === 'string' && result.message.trim()) return result
    if (result?.passed === true && result.status === 'pass' && detail.listening === true && !detail.port_free &&
      (protocol === 'udp' ? detail.owned === true : detail.reachable === true)) return result
  }
  return { status: 'warn', passed: false, message: '未能确认首个入口的端口状态，请在节点管理中核对。' }
}
