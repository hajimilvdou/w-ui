import { tr } from '../../shared/language.ts'
import { useState } from 'react'
import { ChartNoAxesCombined } from 'lucide-react'
import { formatBytes } from '@shared/format'
import type { BrutalHostStatus, BrutalRuntimeSnapshot } from '../types'
import { compareWindows, observation, summarizeWindow, type Observation, type WindowResult } from './acceleration'

function WindowSummary({ result: r }: { result: WindowResult }) {
  return <article className="m-subtle rounded-xl p-3 space-y-1 text-xs tabular-nums">
    <div className="flex justify-between gap-2">
      <strong>{r.dual ? tr('S13 + 首包双发', 'S13 + first-packet duplication') : tr('仅 S13', 'S13 only')}</strong>
      <span className="m-muted">{r.seconds.toFixed(1)} {tr('秒', 'seconds')}</span>
    </div>
    <div className="text-base font-semibold">{r.acked ? r.mbps.toFixed(2) + ' Mbps' : tr('未采到确认数据', 'No acknowledged data')}</div>
    <p>{tr('已确认', 'Acknowledged')} {formatBytes(r.acked)} {tr('· 估算重传', '· Estimated retransmissions')} {r.retransPct == null ? tr('无样本', 'No samples') : r.retransPct.toFixed(2) + '%'}</p>
    <p>{tr('副本', 'Copies')} {formatBytes(r.bytes)} · {r.packets} {tr('包', 'packets')}{r.dual && tr(' · 预算不足跳过 {0} 包 · 失败 {1} 包', ' · Skipped {0} packets over budget · {1} failed', r.skipped, r.failed)}</p>
    {r.hits > 0 && <p className="m-muted">{tr('期间触发拥堵保护', 'Congestion protection triggered')} {r.hits} {tr('次', 'times')}</p>}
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

  return <section className="rounded-2xl border m-border p-4 space-y-2 text-sm" aria-label={tr('加速效果与流量', 'Acceleration and traffic')}>
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h3 className="inline-flex items-center gap-2 font-bold"><ChartNoAxesCombined size={17} />{tr('加速效果与流量', 'Acceleration and traffic')}</h3>
      {sharing && <div className="text-xs tabular-nums">
        {tr('共享池 ·', 'Shared pool ·')} {sharing.sources} {tr('个持续用量较大的来源', 'sources with sustained high usage')}
        {sharing.fairness_pct > 0
          ? <strong className="ml-2" style={{ color: 'var(--m-teal)' }}>{tr('均衡度', 'Fairness')} {sharing.fairness_pct}% · {sharing.min_mbps.toFixed(1)} – {sharing.max_mbps.toFixed(1)} Mbps</strong>
          : tr(' · 暂无足够样本', ' · Not enough samples')}
      </div>}
    </div>
    {!sharing ? <p className="text-xs m-muted">{tr('更新服务器 Agent 后可记录分速和副本用量。', 'Update the server Agent to track bandwidth sharing and copies.')}</p> : <>
      <p className="text-xs m-muted leading-relaxed">{tr('均衡度越接近 100%，各来源速度越接近。同一出口 IP 合并统计，独享模式和单独限速端口不参与。点「刷新实时指标」更新。', 'Closer to 100% means more even speeds. Connections with the same public IP count as one source. Exclusive mode and ports with their own limits are excluded. Select “Refresh live metrics” to update.')}</p>
      <div className="flex flex-wrap items-center gap-2">
        <button className="m-cocoa rounded-full px-4 py-2 font-semibold disabled:opacity-50" disabled={loading || disabled} onClick={record}>
          {loading ? tr('读取中…', 'Reading…') : start ? tr('结束本段', 'End period') : tr('开始记录', 'Start recording')}
        </button>
        {(start || results.length > 0) && <button disabled={loading} className="m-subtle rounded-full px-3 py-2" onClick={() => {
          if (start) setStart(undefined)
          else setResults([])
          setMessage('')
        }}>{start ? tr('取消本段', 'Cancel period') : tr('清空对比', 'Clear comparison')}</button>}
        <span className="text-xs m-muted">{start
          ? tr('正在记录{0}时的用量，请在结束后再改设置。', 'Recording usage with {0}. Finish before changing settings.', start.dual ? tr('双发开启', 'duplication on') : tr('双发关闭', 'duplication off'))
          : tr('只读已有流量。保持相似负载，双发关、开各记录一段，建议每段 30 秒以上。', 'Records existing traffic only. Keep the load similar and record once with duplication off and once with it on, ideally for at least 30 seconds each.')}</span>
      </div>
      {message && <p role="alert" style={{ color: 'var(--m-rose)' }}>{message}</p>}
      {results.length > 0 && <>
        <div className="grid sm:grid-cols-2 gap-2">{results.map((r, i) => <WindowSummary key={i} result={r} />)}</div>
        <p role="status" className="font-semibold">{compareWindows(results)}</p>
        <p className="text-xs m-muted leading-relaxed">{tr('只保留最近两段。速率来自公网加速连接的确认字节，短连接可能漏采。副本按网卡发送前的大小统计，请勿再加到网卡账单。负载和线路也会变化，不能仅凭速率差判断加速效果。', 'Only the last two periods are kept. Rates use acknowledged bytes on accelerated public connections. Brief connections may be missed. Copy sizes are counted before transmission, so don\'t add them to the network bill. Load and route changes can also affect speeds.')}</p>
      </>}
    </>}
  </section>
}
