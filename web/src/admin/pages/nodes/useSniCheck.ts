import { tr } from '../../../shared/language.ts'
import { useEffect, useRef, useState } from 'react'
import { apiFetch } from '@shared/format'
import { buildSniCheckDomains, findFastestSafeSni, findTypedSniResult, parseSniCheckOutput } from './inboundEdit'

type Result = { domain: string; is_cloudflare: boolean; reachable: boolean; recommended: boolean; warning?: string; error?: string; rtt_ms: number }

export function sniMessage(result?: Result | null) {
  if (!result) return tr('域名尚未验证', 'Domain unverified')
  if (result.is_cloudflare) return tr('检测到 Cloudflare，存在回落流量滥用风险', 'Cloudflare detected. Fallback traffic may be misused.')
  if (result.warning || result.error) return result.warning || tr('连接或 TLS 检查失败，未验证', 'Connection or TLS check failed. Unverified.')
  return result.reachable && result.recommended ? tr('TLS 1.3 · H2 · {0} ms · 未发现已知 CDN 风险', 'TLS 1.3 · H2 · {0} ms · No known CDN risk found', result.rtt_ms) : tr('域名未通过兼容性检查', 'Domain failed compatibility checks')
}

/** 输入停止后只检查所填域名。主动测速才比较其他候选，切换节点后丢弃旧回包。 */
export function useSniCheck(nodeId: number, sni: string, active: boolean) {
  const [results, setResults] = useState<Result[] | null>(null)
  const [status, setStatus] = useState('')
  const [round, setRound] = useState(0)
  const compared = useRef(0)
  const host = sni.trim().toLowerCase()
  useEffect(() => {
    setResults(null)
    setStatus('')
    if (!active || !nodeId || !host) return
    const ctrl = new AbortController()
    const batch = round !== compared.current
    const domains = batch ? buildSniCheckDomains(host) : [host]
    const run = async () => {
      compared.current = round
      setStatus(tr('正在检查…', 'Checking…'))
      try {
        const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
          method: 'POST', signal: ctrl.signal, body: JSON.stringify({ action: 'check_sni', payload: { domains } }),
        })
        if (!res.ok || !res.output) throw new Error(tr('未收到节点回执', 'No response from node'))
        const list = parseSniCheckOutput(res.output)
        if (!ctrl.signal.aborted) {
          setResults(list)
          setStatus('')
        }
      } catch {
        if (!ctrl.signal.aborted) setStatus(tr('节点未返回结果，请确认 Agent 在线后重试', 'No result from the node. Check that the Agent is online and try again.'))
      }
    }
    const timer = window.setTimeout(run, batch ? 0 : 600)
    return () => { window.clearTimeout(timer); ctrl.abort() }
  }, [active, host, nodeId, round])
  const typedSniRes = findTypedSniResult(results, host)
  return {
    typedSniRes, sniCheckRes: results, fastestSafeSni: findFastestSafeSni(results),
    checkingSni: status === tr('正在检查…', 'Checking…'), sniStatus: status || sniMessage(typedSniRes),
    checkSni: () => setRound(n => n + 1),
  }
}
