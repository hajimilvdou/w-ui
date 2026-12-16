import { tr } from '../../../shared/language.ts'
import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { Activity, RefreshCw } from 'lucide-react'
import { useAccess } from '../../adminRole'
import { useConfirm } from '@shared/ConfirmDialog'
import { Modal } from '@shared/Modal'
import { SkinSelect } from '@shared/SkinSelect'
import { apiFetch } from '@shared/format'
import { clearSwrCache } from '@shared/swrCache'
import type { NodeSummary } from '../../types'
import { checkNetwork, networkAdvice, type NetworkReport } from './networkCheck'

type Props = { node: NodeSummary; reload: () => Promise<void>; entry?: number }

async function savePortMode(id: number, mode: string, reload: Props['reload']) {
  await apiFetch(`./api/nodes/${id}`, { method: 'PUT', body: JSON.stringify({ firewall_mode: mode }) })
  clearSwrCache(['./api/nodes'])
  await reload()
}

/** 两种建节点流程共用服务器的实际策略，单独开启时不修改全局默认值。 */
export function PortManagement({ node, reload }: Pick<Props, 'node' | 'reload'>) {
  const canEdit = useAccess().servers === 'write'
  const confirm = useConfirm()
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  if (node.monitor_only) return null

  const enable = async () => {
    if (!await confirm({
      title: tr('为这台服务器开启自动放行？', 'Enable automatic port management?'),
      message: tr('「{0}」现有和今后启用的对外监听端口都会由面板管理。如果只允许指定来源访问，请保留手动管理。', 'W-UI will manage ports for all current and future public listeners on “{0}”. Keep manual mode if access is limited to specific sources.', node.name),
      confirmLabel: tr('开启自动放行', 'Enable automatic rules'),
    })) return
    setSaving(true)
    setError('')
    try {
      await savePortMode(node.id, 'on', reload)
    } catch (err) {
      setError(err instanceof Error ? err.message : tr('未能保存端口设置', 'Could not save port settings'))
    } finally {
      setSaving(false)
    }
  }

  return <div className="m-subtle rounded-xl px-3 py-2.5 flex flex-wrap items-center gap-2 text-xs">
    <div className="flex-1 basis-48">
      <div className="flex items-center gap-2">
        <strong>{node.auto_firewall ? tr('自动放行端口', 'Automatic port rules') : tr('手动管理端口', 'Manual port rules')}</strong>
        <span className="m-muted">{node.firewall_mode ? tr('本机单独设置', 'Server override') : tr('跟随系统设置', 'System default')}</span>
      </div>
      <p className="m-muted mt-1">{node.auto_firewall
        ? tr('节点启动后，Agent 会检查并按需放行服务器防火墙。云安全组需另行配置。', 'After startup, the Agent checks the server firewall and adds rules as needed. Configure cloud security groups separately.')
        : tr('当前不会自动放行。请手动核对服务器防火墙和云安全组。', 'Automatic rules are off. Check the server firewall and cloud security group.')}</p>
    </div>
    {!node.auto_firewall && canEdit && <button type="button" disabled={saving} onClick={enable}
      className="m-cocoa rounded-xl px-3 py-2 font-medium disabled:opacity-50">
      {saving ? tr('正在保存…', 'Saving…') : tr('开启自动放行', 'Enable automatic rules')}
    </button>}
    {error && <p className="basis-full m-amber-pill rounded-lg p-2" role="alert">{error}</p>}
  </div>
}

export function NetworkButton(props: Props) {
  const [container, setContainer] = useState<Element | null>(null)
  const { node } = props
  return <>
    <button type="button" className="inline-flex items-center gap-1 m-subtle rounded-lg px-2 py-1 text-xs cursor-pointer"
      onClick={e => setContainer(e.currentTarget.closest('.m-app') || document.body)} title={tr('检查监听、本机防火墙、外部连通性与域名', 'Check listeners, local firewall, external connectivity and domains')}>
      <Activity size={13} />{node.last_config_error ? tr('配置异常 · 诊断', 'Configuration issue · Diagnose') : tr('网络诊断', 'Network diagnostics')}
    </button>
    {container && createPortal(<NetworkPanel {...props} close={() => setContainer(null)} />, container)}
  </>
}

const localText = { ipv4_only: tr('仅确认 IPv4', 'IPv4 confirmed only'), ipv6_only: tr('仅确认 IPv6', 'IPv6 confirmed only'), unknown: tr('规则未确认', 'Rules unconfirmed'), managed: tr('面板托管', 'Managed by panel'), existing: tr('已有放行策略', 'Existing firewall policy allows access'), none: tr('未检测到防火墙', 'No firewall detected') }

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
      if (!ctrl.signal.aborted) setError(err.message || tr('网络诊断失败', 'Network diagnostics failed'))
    })
    return () => ctrl.abort()
  }, [node.id, node.config_version, entry, round])

  const save = async () => {
    setSaving(true)
    try {
      await savePortMode(node.id, mode, reload)
    } catch (err) {
      setError(err instanceof Error ? err.message : tr('未能保存端口设置', 'Couldn\'t save port settings'))
    } finally {
      setSaving(false)
    }
  }

  const rows = report?.rows
  return <Modal open onClose={() => { if (!saving) close() }} title={tr('网络诊断', 'Network diagnostics')} subtitle={node.name} maxWidthClass="max-w-xl">
    <div className="space-y-4 text-sm text-left whitespace-normal font-sans">
      {!node.monitor_only && <section className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-semibold">{tr('服务器端口托管', 'Server port management')}</span>
          <span className="m-muted text-xs">{(report?.auto ?? node.auto_firewall) ? tr('自动管理', 'Automatic') : tr('手动管理', 'Manual')} · {report?.backend === 'none' ? tr('未检测到防火墙', 'No firewall detected') : report?.backend || tr('等待检测', 'Waiting for check')}</span>
        </div>
        <div className="flex items-center gap-2">
          <SkinSelect className="flex-1 min-w-0" ariaLabel={tr('选择端口托管方式', 'Select port management mode')} disabled={saving} value={mode || 'inherit'}
            onChange={v => setMode(v === 'inherit' ? '' : String(v))}
            options={[{ value: 'inherit', label: tr('跟随系统设置', 'Use system settings') }, { value: 'on', label: tr('自动管理', 'Automatic') }, { value: 'off', label: tr('手动管理', 'Manual') }]} />
          <button type="button" className="m-cocoa py-2 px-4 rounded-xl disabled:opacity-50" disabled={saving || mode === (node.firewall_mode || '')} onClick={save}>{tr('保存', 'Save')}</button>
        </div>
        <p className="m-muted text-xs">{tr('自动管理会为本机对外监听添加放行规则。切到手动时回收托管规则，可能影响连接。云安全组需单独配置。', 'Automatic mode allows public listeners through the local firewall. Switching to manual removes managed rules and may affect connections. Configure cloud security groups separately.')}</p>
      </section>}
      <div className="flex items-center justify-between border-t m-border pt-3">
        <span className="m-muted text-xs" role="status">{report ? tr('检查时间 ', 'Checked at ') + checked : error ? tr('检查未完成', 'Check incomplete') : tr('正在核对节点状态…', 'Checking node status…')}</span>
        <button type="button" disabled={saving || (!report && !error)} onClick={() => refresh(v => v + 1)} className="inline-flex items-center gap-1 text-xs m-muted"><RefreshCw size={13}/>{tr('重新诊断', 'Run diagnostics again')}</button>
      </div>
      {(error || report?.warning) && <p role="alert" className="m-amber-pill p-3 rounded-xl break-words">{error || report?.warning}</p>}
      {!report?.warning && rows?.length === 0 && <p className="m-muted">{tr('没有已启用的入口。', 'No enabled entries.')}</p>}
      {rows?.map(row => {
        const advice = networkAdvice(row)
        return <section key={row.id + row.protocol} className="m-subtle rounded-xl p-3 space-y-1.5 break-words">
          <div className="flex items-center justify-between gap-2">
            <strong>{row.port} / {row.protocol.toUpperCase()}</strong>
            <span className={'text-xs rounded-lg px-2 py-1 ' + (advice || row.risk ? 'm-amber-pill' : 'm-teal-pill')}>
              {row.external === 'failed' ? tr('连接失败', 'Connection failed') : !row.listening ? tr('未监听', 'Not listening') : advice ? tr('待核对', 'Review pending') : row.external === 'ipv4' ? tr('IPv4 已连通', 'IPv4 connected') : tr('IPv6 已连通', 'IPv6 connected')}
            </span>
          </div>
          <div className="text-xs m-muted">{row.listening ? tr('已监听', 'Listening') : tr('未监听', 'Not listening')} · {localText[row.local]}</div>
          {advice && <p className="text-xs leading-relaxed">{advice}</p>}
          {row.domain && <p className="text-xs break-all">{row.domain} · {row.risk || tr('本次 DNS 未发现已知 CDN 风险', 'No known CDN risk found in this DNS check')}</p>}
        </section>
      })}
      {!!report?.managed?.length && <details className="text-xs m-muted">
        <summary className="cursor-pointer">{tr('本机托管规则（', 'Local managed rules (')}{report.managed.length}）</summary>
        <div className="mt-2">{report.managed.map(p => p.port + '/' + p.protocol.toUpperCase() + ' IPv' + p.family).join(' · ')}</div>
      </details>}
    </div>
  </Modal>
}
