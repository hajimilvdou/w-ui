import { tr } from '../../../shared/language.ts'
import type { WizardInbound } from './wizardInbounds'

type Entry = Pick<WizardInbound, 'Protocol' | 'ListenPort'>

/** 只核对本次向导的实际导出结果。错误消息不携带订阅地址和响应原文。 */
export async function verifyWizardClash(subToken: string, planTag: string, entries: Entry[]) {
  if (!entries.length) throw new Error(tr('缺少已确认的入口，无法核对订阅', 'No confirmed entry available to verify the subscription'))
  const timeout = new AbortController()
  const timer = setTimeout(() => timeout.abort(), 20000)
  try {
    const response = await fetch('/s/' + encodeURIComponent(subToken) + '?t=clash', {
      credentials: 'omit', redirect: 'error', cache: 'no-store', signal: timeout.signal,
      headers: { 'X-WUI-Wizard': planTag },
    }).catch(() => {
      throw new Error(tr('未能获取订阅，请核对访问策略后重试', 'Couldn\'t fetch the subscription. Check access settings and retry.'))
    })
    if (response.status !== 200) throw new Error(tr('订阅返回 HTTP {0}，请核对访问策略后重试', 'Subscription returned HTTP {0}. Check access settings and retry.', response.status))
    const type = response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase()
    const size = Number(response.headers.get('X-WUI-Clash-Bytes'))
    const delivered = response.headers.get('X-WUI-Clash-Entries')?.split(',') ?? []
    if (type !== 'text/yaml' || !Number.isSafeInteger(size) || size <= 0 || delivered.length === 0) {
      throw new Error(tr('未收到有效的 Clash 入口回执，请核对节点分配和订阅内容', 'No valid Clash entry confirmation. Check node assignments and subscription details.'))
    }
    const missing = entries.filter(row => !delivered.includes(row.Protocol + ':' + row.ListenPort))
    if (missing.length) {
      const labels = missing.map(row => row.Protocol.toUpperCase() + ' / ' + row.ListenPort)
      throw new Error(tr('Clash 订阅缺少本次入口 ', 'Clash subscription is missing the new entry ') + labels.join('、'))
    }
    if (delivered.length !== entries.length || new Set(delivered).size !== entries.length) {
      throw new Error(tr('订阅入口与本次搭建不一致，请核对套餐节点', 'Subscription entry does not match the setup. Check the plan’s nodes.'))
    }
    const bytes = await response.arrayBuffer().catch(() => null)
    if (bytes?.byteLength !== size) throw new Error(tr('订阅内容接收不完整，请重试校验', 'Incomplete subscription data. Retry verification.'))
  } finally {
    clearTimeout(timer)
  }
}
