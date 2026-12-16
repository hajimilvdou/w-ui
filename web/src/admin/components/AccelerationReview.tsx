import { useState } from 'react'
import { ChartNoAxesCombined } from 'lucide-react'
import { formatBytes } from '@shared/format'
import type { BrutalHostStatus, BrutalRuntimeSnapshot } from '../types'
import { compareWindows, observation, summarizeWindow, type Observation, type WindowResult } from './acceleration'

function WindowSummary({ result: r }: { result: WindowResult }) {
  return <article className="m-subtle rounded-xl p-3 space-y-1 text-xs tabular-nums">
    <div className="flex justify-between gap-2">
      <strong>{r.dual ? 'S13 + 首包双发' : '仅 S13'}</strong>
      <span className="m-muted">{r.seconds.toFixed(1)} 秒</span>
    </div>
    <div className="text-base font-semibold">{r.acked ? r.mbps.toFixed(2) + ' Mbps' : '未采到确认数据'}</div>
    <p>已确认 {formatBytes(r.acked)} · 估算重传 {r.retransPct == null ? '无样本' : r.retransPct.toFixed(2) + '%'}</p>
    <p>副本 {formatBytes(r.bytes)} · {r.packets} 包{r.dual && ` · 预算不足跳过 ${r.skipped} 包 · 失败 ${r.failed} 包`}</p>
    {r.hits > 0 && <p className="m-muted">期间触发拥堵保护 {r.hits} 次</p>}
  </article>
}

interface Props {
  runtime: BrutalRuntimeSnapshot
  read: () => Promise<BrutalHostStatus | undefined>
  disabled: boolean
}

export function AccelerationReview({ runtime, read, disabled }: Props) {
  const [start, setStart] = useState<Observation>()
  const [results, setResults] = useState<WindowResult[]>([])
  const [message, setMessage] = useState('')
  const [loading, setLoading] = useState(false)
  const sharing = runtime.sample?.sharing

  async function record() {
    setLoading(true)
    const host = await read()
    setLoading(false)
    if (!host) return
    const point = observation(host)
    if (typeof point === 'string') return setMessage(point)
    setMessage('')
    if (!start) return setStart(point)
    const result = summarizeWindow(start, point)
    setStart(undefined)
    if (typeof result === 'string') return setMessage(result)
    setResults(prev => [...prev.slice(-1), result])
  }

  return <section className="rounded-2xl border m-border p-4 space-y-2 text-sm" aria-label="加速效果与流量">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h3 className="inline-flex items-center gap-2 font-bold"><ChartNoAxesCombined size={17} />加速效果与流量</h3>
      {sharing && <div className="text-xs tabular-nums">
        共享池 · {sharing.sources} 个持续用量较大的来源
        {sharing.fairness_pct > 0
          ? <strong className="ml-2" style={{ color: 'var(--m-teal)' }}>均衡度 {sharing.fairness_pct}% · {sharing.min_mbps.toFixed(1)} – {sharing.max_mbps.toFixed(1)} Mbps</strong>
          : ' · 暂无足够样本'}
      </div>}
    </div>
    {!sharing ? <p className="text-xs m-muted">更新服务器 Agent 后可记录分速和副本用量。</p> : <>
      <p className="text-xs m-muted leading-relaxed">均衡度越接近 100%，各来源速度越接近。同一出口 IP 合并统计，独享模式和单独限速端口不参与。点「刷新实时指标」更新。</p>
      <div className="flex flex-wrap items-center gap-2">
        <button className="m-cocoa rounded-full px-4 py-2 font-semibold disabled:opacity-50" disabled={loading || disabled} onClick={record}>
          {loading ? '读取中…' : start ? '结束本段' : '开始记录'}
        </button>
        {(start || results.length > 0) && <button disabled={loading} className="m-subtle rounded-full px-3 py-2" onClick={() => {
          if (start) setStart(undefined)
          else setResults([])
          setMessage('')
        }}>{start ? '取消本段' : '清空对比'}</button>}
        <span className="text-xs m-muted">{start
          ? `正在记录${start.dual ? '双发开启' : '双发关闭'}时的用量，请在结束后再改设置。`
          : '只读已有流量。保持相似负载，双发关、开各记录一段，建议每段 30 秒以上。'}</span>
      </div>
      {message && <p role="alert" style={{ color: 'var(--m-rose)' }}>{message}</p>}
      {results.length > 0 && <>
        <div className="grid sm:grid-cols-2 gap-2">{results.map((r, i) => <WindowSummary key={i} result={r} />)}</div>
        <p role="status" className="font-semibold">{compareWindows(results)}</p>
        <p className="text-xs m-muted leading-relaxed">只保留最近两段。速率来自公网加速连接的确认字节，短连接可能漏采。副本按网卡发送前的大小统计，请勿再加到网卡账单。负载和线路也会变化，不能仅凭速率差判断加速效果。</p>
      </>}
    </>}
  </section>
}
