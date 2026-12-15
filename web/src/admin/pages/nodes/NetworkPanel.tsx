import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { Activity, RefreshCw } from 'lucide-react'
import { Modal } from '@shared/Modal'
import { SkinSelect } from '@shared/SkinSelect'
import { apiFetch } from '@shared/format'
import { clearSwrCache } from '@shared/swrCache'
import type { NodeSummary } from '../../types'
import { checkNetwork, networkAdvice, type NetworkReport } from './networkCheck'

type Props = { node: NodeSummary; reload: () => Promise<void>; entry?: number }

export function NetworkButton(props: Props) {
  const [container, setContainer] = useState<Element | null>(null)
  const { node } = props
  return <>
    <button type="button" className="inline-flex items-center gap-1 m-subtle rounded-lg px-2 py-1 text-xs cursor-pointer"
      onClick={e => setContainer(e.currentTarget.closest('.m-app') || document.body)} title="检查监听、本机防火墙、外部连通性与域名">
      <Activity size={13} />{node.last_config_error ? '配置异常 · 诊断' : '网络诊断'}
    </button>
    {container && createPortal(<NetworkPanel {...props} close={() => setContainer(null)} />, container)}
  </>
}

const localText = { unknown: '规则未确认', managed: '面板托管', existing: '检测到放行规则', none: '未检测到防火墙' }

function NetworkPanel({ node, reload, entry, close }: Props & { close: () => void }) {
  const [report, setReport] = useState<NetworkReport>()
  const [error, setError] = useState('')
  const [round, refresh] = useState(0)
  const [saving, setSaving] = useState(false)
  const [mode, setMode] = useState(node.firewall_mode || '')
  const [checked, setChecked] = useState('')
  useEffect(() => {
    const ctrl = new AbortController()
    setError('')
    setReport(undefined)
    checkNetwork(node.id, ctrl.signal, entry ? [entry] : []).then(result => {
      if (ctrl.signal.aborted) return
      setReport(result)
      setChecked(new Date().toLocaleTimeString())
    }).catch(err => {
      if (!ctrl.signal.aborted) setError(err.message || '网络诊断失败')
    })
    return () => ctrl.abort()
  }, [node.id, node.config_version, entry, round])

  const save = async () => {
    setSaving(true)
    try {
      await apiFetch(`./api/nodes/${node.id}`, { method: 'PUT', body: JSON.stringify({ firewall_mode: mode }) })
      clearSwrCache(['./api/nodes'])
      await reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : '未能保存端口设置')
    } finally {
      setSaving(false)
    }
  }

  const rows = report?.rows
  return <Modal open onClose={() => { if (!saving) close() }} title="网络诊断" subtitle={node.name} maxWidthClass="max-w-xl">
    <div className="space-y-4 text-sm text-left whitespace-normal font-sans">
      {!node.monitor_only && <section className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-semibold">服务器端口托管</span>
          <span className="m-muted text-xs">{(report?.auto ?? node.auto_firewall) ? '自动管理' : '手动管理'} · {report?.backend === 'none' ? '未检测到防火墙' : report?.backend || '等待检测'}</span>
        </div>
        <div className="flex items-center gap-2">
          <SkinSelect className="flex-1 min-w-0" ariaLabel="选择端口托管方式" disabled={saving} value={mode || 'inherit'}
            onChange={v => setMode(v === 'inherit' ? '' : String(v))}
            options={[{ value: 'inherit', label: '跟随系统设置' }, { value: 'on', label: '自动管理' }, { value: 'off', label: '手动管理' }]} />
          <button type="button" className="m-cocoa py-2 px-4 rounded-xl disabled:opacity-50" disabled={saving || mode === (node.firewall_mode || '')} onClick={save}>保存</button>
        </div>
        <p className="m-muted text-xs">自动管理会为本机对外监听添加放行规则。切到手动时回收托管规则，可能影响连接。云安全组需单独配置。</p>
      </section>}
      <div className="flex items-center justify-between border-t m-border pt-3">
        <span className="m-muted text-xs" role="status">{report ? '检查时间 ' + checked : error ? '检查未完成' : '正在核对节点状态…'}</span>
        <button type="button" disabled={saving || (!report && !error)} onClick={() => refresh(v => v + 1)} className="inline-flex items-center gap-1 text-xs m-muted"><RefreshCw size={13}/>重新诊断</button>
      </div>
      {(error || report?.warning) && <p role="alert" className="m-amber-pill p-3 rounded-xl break-words">{error || report?.warning}</p>}
      {!report?.warning && rows?.length === 0 && <p className="m-muted">没有已启用的入口。</p>}
      {rows?.map(row => {
        const advice = networkAdvice(row)
        return <section key={row.id + row.protocol} className="m-subtle rounded-xl p-3 space-y-1.5 break-words">
          <div className="flex items-center justify-between gap-2">
            <strong>{row.port} / {row.protocol.toUpperCase()}</strong>
            <span className={'text-xs rounded-lg px-2 py-1 ' + (advice || row.risk ? 'm-amber-pill' : 'm-teal-pill')}>
              {row.external === 'failed' ? '连接失败' : !row.listening ? '未监听' : advice ? '待核对' : row.external === 'ipv4' ? 'IPv4 已连通' : 'IPv6 已连通'}
            </span>
          </div>
          <div className="text-xs m-muted">{row.listening ? '已监听' : '未监听'} · {localText[row.local]}</div>
          {advice && <p className="text-xs leading-relaxed">{advice}</p>}
          {row.domain && <p className="text-xs break-all">{row.domain} · {row.risk || '本次 DNS 未发现已知 CDN 风险'}</p>}
        </section>
      })}
      {!!report?.managed?.length && <details className="text-xs m-muted">
        <summary className="cursor-pointer">本机托管规则（{report.managed.length}）</summary>
        <div className="mt-2">{report.managed.map(p => p.port + '/' + p.protocol.toUpperCase() + ' IPv' + p.family).join(' · ')}</div>
      </details>}
    </div>
  </Modal>
}
