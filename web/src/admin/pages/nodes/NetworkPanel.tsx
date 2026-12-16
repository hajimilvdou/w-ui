import { tr } from '../../../shared/language.ts'
import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { Activity, RefreshCw } from 'lucide-react'
import { useAccess } from '../../adminRole'
import { useConfirm } from '@shared/ConfirmDialog'
import { portModePrompt } from './portPolicy'
import { Modal } from '@shared/Modal'
import { SkinSelect } from '@shared/SkinSelect'
import { apiFetch } from '@shared/format'
import { clearSwrCache } from '@shared/swrCache'
import type { NodeSummary } from '../../types'
import { checkNetwork, networkAdvice, type NetworkReport } from './networkCheck'

type Props = { node: NodeSummary; reload: () => Promise<void>; entry?: number }

// --- 建节点和网络诊断共用同一保存流程。取消确认时不发送修改请求。 ---
function usePortMode(node: NodeSummary, reload: Props['reload']) {
  const confirm = useConfirm()
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  const save = async (mode: string) => {
    const prompt = portModePrompt(node, mode)
    if (prompt && !await confirm(prompt)) return
    setSaving(true)
    setError('')
    try {
      await apiFetch(`./api/nodes/${node.id}`, { method: 'PUT', body: JSON.stringify({ firewall_mode: mode }) })
      clearSwrCache(['./api/nodes'])
      await reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : tr('未能保存端口设置', 'Could not save port settings'))
    } finally {
      setSaving(false)
    }
  }
  return { save, saving, error }
}

/** 两种建节点流程显示服务器的实际策略，开关只影响选中的服务器。 */
export function PortManagement({ node, reload }: Pick<Props, 'node' | 'reload'>) {
  const canEdit = useAccess().servers === 'write'
  const { save, saving, error } = usePortMode(node, reload)
  if (node.monitor_only) return null

  return <div className="m-subtle rounded-xl px-3 py-2.5 flex flex-wrap items-center gap-2 text-xs">
    <div className="flex-1 basis-48">
      <div className="flex items-center gap-2">
        <strong>{node.auto_firewall ? tr('自动放行端口', 'Automatic port rules') : tr('手动管理端口', 'Manual port rules')}</strong>
        <span className="m-muted">{node.firewall_mode ? tr('本机单独设置', 'Server override') : tr('跟随系统设置', 'System default')}</span>
      </div>
      <p className="m-muted mt-1">{node.auto_firewall
        ? tr('节点启动后会自动放行所需端口。云安全组需要单独设置。', 'After startup, the Agent checks the server firewall and adds rules as needed. Configure cloud security groups separately.')
        : tr('已关闭自动放行，请自己在服务器防火墙中放行端口，并检查云安全组。', 'Automatic rules are off. Check the server firewall and cloud security group.')}</p>
    </div>
    {canEdit && <button type="button" disabled={saving} onClick={() => save(node.auto_firewall ? 'off' : 'on')}
      className={`rounded-xl px-3 py-2 font-medium disabled:opacity-50 ${node.auto_firewall ? 'm-card border m-border' : 'm-cocoa'}`}>
      {saving ? tr('正在保存…', 'Saving…') : node.auto_firewall
        ? tr('关闭自动放行', 'Turn off automatic rules')
        : tr('开启自动放行', 'Enable automatic rules')}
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
  const { save, saving, error: saveError } = usePortMode(node, reload)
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
            options={[{ value: 'inherit', label: node.auto_firewall_default ? tr('跟随系统（自动放行）', 'System default (automatic)') : tr('跟随系统（手动放行）', 'System default (manual)') }, { value: 'on', label: tr('自动管理', 'Automatic') }, { value: 'off', label: tr('手动管理', 'Manual') }]} />
          <button type="button" className="m-cocoa py-2 px-4 rounded-xl disabled:opacity-50" disabled={saving || mode === (node.firewall_mode || '')} onClick={() => save(mode)}>{tr('保存', 'Save')}</button>
        </div>
        <p className="m-muted text-xs">{tr('自动管理会为本机对外监听添加放行规则。切到手动时回收托管规则，可能影响连接。云安全组需单独配置。', 'Automatic mode allows public listeners through the local firewall. Switching to manual removes managed rules and may affect connections. Configure cloud security groups separately.')}</p>
      </section>}
      <div className="flex items-center justify-between border-t m-border pt-3">
        <span className="m-muted text-xs" role="status">{report ? tr('检查时间 ', 'Checked at ') + checked : error ? tr('检查未完成', 'Check incomplete') : tr('正在核对节点状态…', 'Checking node status…')}</span>
        <button type="button" disabled={saving || (!report && !error)} onClick={() => refresh(v => v + 1)} className="inline-flex items-center gap-1 text-xs m-muted"><RefreshCw size={13}/>{tr('重新诊断', 'Run diagnostics again')}</button>
      </div>
      {(saveError || error || report?.warning) && <p role="alert" className="m-amber-pill p-3 rounded-xl break-words">{saveError || error || report?.warning}</p>}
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
