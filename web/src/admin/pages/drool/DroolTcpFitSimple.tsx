import { tr } from '../../../shared/language.ts'
import React, { useEffect, useState } from 'react'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Flame,
  Gauge,
  Loader2,
  RotateCcw,
  Server,
  ShieldCheck,
  Sliders,
  Sparkles,
  Square,
  X,
  Zap,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { NodeSummary, ToastFn } from '../../types'
import { DroolBrutalSimple } from './DroolBrutalSimple'
import { useTcpFitTask } from '../../components/useTcpFitTask'
import type { TcpFitTask } from '../../components/tcpFitTask'

interface SimpleStatus {
  applied: boolean
  backup_exists: boolean
  current?: Record<string, string>
  profile?: {
    ram_mb: number
    active_qdisc: string
    shaper_rate_mbit: number
    initcwnd: number
    low_ram_warning: boolean
  }
  active_task?: SimpleTask
}

interface SimpleTask extends TcpFitTask {
  mode?: string
  progress_pct?: number
  peer_label?: string
  verify_single?: { goodput_mbps: number; loss_pct: number; rtt_ms: number; verdict: string }
  verify_multi?: { goodput_mbps: number; loss_pct: number; rtt_ms: number; verdict: string }
}

function parseOut(raw: any): any {
  if (typeof raw !== 'string') return raw
  const s = raw.trim()
  if (!s) return null
  try {
    return JSON.parse(s)
  } catch {
    return { output: s }
  }
}

interface SimpleProps {
  nodes: NodeSummary[]
  selectedNodeId: number
  onSelectNode: (id: number) => void
  onEnableLocal?: () => void
  enablingLocal?: boolean
  onOpenAdvanced: (node: NodeSummary) => void
  onOpenBrutalAdvanced?: (node: NodeSummary) => void
  onUpdated: () => void
  notify: ToastFn
  modal?: boolean
  fixedNode?: NodeSummary
  onClose?: () => void
}

export const DroolTcpFitSimple: React.FC<SimpleProps> = (props) => {
  const { nodes, selectedNodeId, fixedNode } = props
  const selectedNode = fixedNode || nodes.find((n) => n.id === selectedNodeId) || nodes.find((n) => n.online) || nodes[0] || null
  return <NodePanel key={`${selectedNode?.id}-${selectedNode?.online}`} {...props} selectedNode={selectedNode} />
}

const NodePanel: React.FC<SimpleProps & { selectedNode: NodeSummary | null }> = ({
  nodes,
  selectedNode,
  onSelectNode,
  onEnableLocal,
  enablingLocal = false,
  onOpenAdvanced,
  onOpenBrutalAdvanced,
  onUpdated,
  notify,
  modal = false,
  onClose,
}) => {
  const confirm = useConfirm()
  const [modalMode, setModalMode] = useState<'server' | 'brutal'>('server')
  const isMonitorOnly = Boolean(selectedNode?.monitor_only)
  const effectiveModalMode = isMonitorOnly ? 'server' : modalMode
  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [status, setStatus] = useState<SimpleStatus | null>(null)
  const sendCmd = async (nodeId: number, action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || tr('执行失败', 'Action failed'))
    return parseOut(res?.output)
  }

  const tracking = useTcpFitTask<SimpleTask>(
    async (action, payload, signal) => {
      if (!selectedNode) throw new Error(tr('请选择节点', 'Select a node'))
      return sendCmd(selectedNode.id, action, payload, signal)
    },
    notify,
    () => {
      if (selectedNode) void refresh(selectedNode.id)
      onUpdated()
    },
  )
  const { task } = tracking

  const refresh = async (nid: number) => {
    const current = tracking.beginRefresh()
    setLoading(true)
    try {
      const st = (await sendCmd(nid, 'detect_network', {})) as SimpleStatus
      if (!current()) return
      setStatus(st)
      tracking.update(st?.active_task)
    } catch {
      if (current()) setStatus(null)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (selectedNode?.online) void refresh(selectedNode.id)
  }, [selectedNode?.id, selectedNode?.online])

  const runQuickBaseTune = async () => {
    if (!selectedNode) return
    setBusy('base')
    try {
      const out = await sendCmd(selectedNode.id, 'tune_network', {
        role: 'proxy',
        rtt_ms: 150,
        enable_initcwnd: true,
      })
      if (out?.status) setStatus(out.status)
      else await refresh(selectedNode.id)
      notify(tr('「{0}」已完成 3 秒极速基础调优（BBR + FQ + 智能缓冲 + 首屏加速）！', 'Basic tuning complete on “{0}” in 3 seconds (BBR + FQ, adaptive buffering and faster startup).', selectedNode.name))
      onUpdated()
    } catch (err: any) {
      notify(tr('基础调优失败：', 'Basic tuning failed:') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const runFullAutoTune = async () => {
    if (!selectedNode) return
    setBusy('auto')
    try {
      const res = await apiFetch(`./api/nodes/${selectedNode.id}/tcpfit/run`, {
        method: 'POST',
        body: JSON.stringify({
          mode: 'auto',
          peer_kind: 'iperf3', // Always uses public 18 iperf3 peers automatically (works on single VPS!)
          role: 'proxy',
          duration_sec: 6,
          apply_result: true,
        }),
      })
      const st: SimpleTask = parseOut(res?.output)
      if (!tracking.started(st)) return
      notify(tr('已开始一键全面深度调优，正在自动优选公共测速节点并实测优化...', 'Full tuning started. Selecting public speed test servers and checking performance…'))
    } catch (err: any) {
      notify(tr('启动全面调优失败：', 'Couldn\'t start full tuning:') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const cancelAutoTune = async () => {
    if (!selectedNode) return
    setBusy('cancel')
    try {
      await tracking.cancel()
    } finally {
      setBusy('')
    }
  }

  const runRollback = async () => {
    if (!selectedNode) return
    const ok = await confirm({
      title: tr('一键还原出厂网络设置', 'Restore original network settings'),
      message: tr('确定将「{0}」恢复到调优前的原始网络状态？', 'Restore “{0}” to its network settings before tuning?', selectedNode.name),
      confirmLabel: tr('确认还原', 'Confirm restore'),
      danger: true,
    })
    if (!ok || !tracking.active.current) return
    setBusy('rollback')
    try {
      const out = await sendCmd(selectedNode.id, 'rollback_network', { purge_swap: false })
      if (out?.status) setStatus(out.status)
      else await refresh(selectedNode.id)
      notify(tr('「{0}」已无损还原至出厂设置', 'Restored original settings on “{0}”', selectedNode.name))
      onUpdated()
    } catch (err: any) {
      notify(tr('还原失败：', 'Restore failed:') + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  useEffect(() => {
    if (!modal || !onClose) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [modal, onClose])

  const isRunning = task?.status === 'running'
  const cc = status?.current?.['net.ipv4.tcp_congestion_control'] || ''
  const rmemMB = Math.round(Number(status?.current?.['net.core.rmem_max'] || 0) / 1048576)
  const isTuned = Boolean(status?.applied || (cc === 'bbr' && rmemMB >= 4))

  const serverTuningCard = selectedNode && selectedNode.online && (
    <div className={modal ? 'space-y-4' : 'm-card p-5 space-y-4'}>
      {!modal && (
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <Sparkles className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <span className="text-sm font-bold">{tr('第二步：挑一种最适合你的服务器调优方式（不用懂任何参数）', 'Step 2: Choose how to tune your server. No manual settings needed.')}</span>
          </div>
          {loading && (
            <span className="text-xs m-muted inline-flex items-center gap-1.5">
              <Loader2 className="w-3.5 h-3.5 animate-spin" /> {tr('检测状态中...', 'Checking status…')}
            </span>
          )}
        </div>
      )}

      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        {/* Option A: 3-second Base Tune */}
        <div className="p-5 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-4">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="w-10 h-10 rounded-2xl m-teal-pill flex items-center justify-center">
                <Zap className="w-5 h-5" />
              </div>
              <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">{tr('约 3 秒 · 零等待', 'About 3 seconds · No speed test')}</span>
            </div>
            <div>
              <div className="text-sm font-bold">{tr('极速基础调优（不想等选这个）', 'Quick basic tuning')}</div>
              <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                {tr('立即开启 BBR 拥塞加速 + FQ 调度 + 按本机内存自动算安全大缓冲 + 首包提速，全程无需测速等待，零流量消耗，3 秒直接起飞。', 'Enable BBR and FQ, adjust buffers to available memory and speed up initial packets. Takes about 3 seconds with no test traffic.')}
              </p>
            </div>
            <div className="flex flex-wrap gap-1.5 text-[10px]">
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('开启 BBR + FQ', 'Enable BBR + FQ')}</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('防卡顿智能缓冲', 'Adaptive buffering')}</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('不消耗流量', 'No traffic used')}</span>
            </div>
          </div>
          <button
            type="button"
            data-drool-base-tune="true"
            disabled={!!busy || isRunning}
            onClick={runQuickBaseTune}
            className="w-full py-2.5 rounded-xl tcpfit-tab-btn text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer"
          >
            {busy === 'base' ? <Loader2 className="w-4 h-4 animate-spin" /> : <Zap className="w-4 h-4" />}
            {busy === 'base' ? tr('正在应用基础加速...', 'Applying basic tuning…') : isTuned ? tr('重新应用 3 秒基础调优', 'Reapply 3-second basic tuning') : tr('立即 3 秒基础调优', 'Run 3-second basic tuning')}
          </button>
        </div>

        {/* Option B: Full Auto Deep Tune */}
        <div className="p-5 rounded-2xl m-subtle border border-[var(--m-rose)] flex flex-col justify-between gap-4">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="w-10 h-10 rounded-2xl m-rose-pill flex items-center justify-center">
                <Gauge className="w-5 h-5" />
              </div>
              <span className="px-2.5 py-0.5 rounded-full text-[11px] m-rose-pill font-semibold">{tr('约 1~2 分钟 · 效果最好', 'About 1–2 minutes · Best results')}</span>
            </div>
            <div>
              <div className="text-sm font-bold">{tr('全面深度调优（实测带宽与防限速）', 'Full tuning with bandwidth and throttling checks')}</div>
              <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                {tr('自动挑选最近的全球公共测速节点（没装组件自动补装），现场实测真实口子并排查机房限速器，自动定制专属参数并测速验证效果。', 'Choose a nearby public test server, install missing components, measure bandwidth, check provider limits, tune settings and retest.')}
              </p>
            </div>
            <div className="flex flex-wrap gap-1.5 text-[10px]">
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('自动选最近公共测速点', 'Choose nearest test server')}</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('防机房限速暴跌', 'Reduce speed drops from throttling')}</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('调完自动测速复验', 'Automatic retest')}</span>
            </div>
          </div>
          {!isRunning ? (
            <button
              type="button"
              data-drool-auto-tune="true"
              disabled={!!busy}
              onClick={runFullAutoTune}
              className="w-full py-2.5 rounded-xl m-cocoa text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer"
            >
              {busy === 'auto' ? <Loader2 className="w-4 h-4 animate-spin" /> : <Gauge className="w-4 h-4" />}
              {busy === 'auto' ? tr('正在启动全面调优...', 'Starting full tuning…') : tr('一键全面深度调优（推荐）', 'Run full tuning (recommended)')}
            </button>
          ) : (
            <button
              type="button"
              disabled={busy === 'cancel' || !task?.task_id}
              onClick={cancelAutoTune}
              className="w-full py-2.5 rounded-xl m-rose-pill text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer"
            >
              <Square className="w-3.5 h-3.5" />
              {tr('取消调优，保留已应用的设置', 'Cancel tuning and keep applied settings')}
            </button>
          )}
        </div>
      </div>

      {/* Live Beginner-Friendly Progress & Plain-Language Result */}
      {task && task.status !== 'idle' && (
        <div className="p-4 rounded-2xl tcpfit-metric-tile space-y-3">
          <div className="flex items-center justify-between gap-2 flex-wrap text-xs">
            <div className="font-bold flex items-center gap-2">
              {task.status === 'running' ? (
                <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-cocoa)' }} />
              ) : task.status === 'done' ? (
                <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
              ) : (
                <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              )}
              <span>{task.stage || tr('处理中...', 'Processing…')}</span>
            </div>
            <span className="font-mono text-[11px] m-muted">
              {task.peer_label ? tr('测速点：{0} · ', 'Test server: {0} · ', task.peer_label) : ''}
              {task.progress_pct || 0}%
            </span>
          </div>

          <div className="h-2.5 rounded-full overflow-hidden m-subtle">
            <div
              className="h-full transition-all duration-300"
              style={{
                width: `${Math.max(5, task.progress_pct || 0)}%`,
                background: task.status === 'error' ? 'var(--m-danger)' : 'var(--m-teal)',
              }}
            />
          </div>

          {task.summary && (
            <div className="p-3 rounded-xl m-teal-pill text-xs font-semibold">{task.summary}</div>
          )}
          {task.error && (
            <div className="p-3 rounded-xl m-rose-pill text-xs font-medium">{task.error}</div>
          )}

          {(task.verify_single || task.verify_multi) && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs pt-1">
              {task.verify_single && (
                <div className="p-3 rounded-xl m-subtle flex items-center justify-between">
                  <div>
                    <div className="text-[11px] m-muted">{tr('单线程看视频 / 下载实测', 'Single-stream video / download test')}</div>
                    <div className="text-base font-mono font-bold mt-0.5" style={{ color: 'var(--m-teal)' }}>
                      {task.verify_single.goodput_mbps.toFixed(1)} Mbps
                    </div>
                  </div>
                  <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">
                    {tr('丢包', 'Packet loss')} {task.verify_single.loss_pct.toFixed(2)}%
                  </span>
                </div>
              )}
              {task.verify_multi && (
                <div className="p-3 rounded-xl m-subtle flex items-center justify-between">
                  <div>
                    <div className="text-[11px] m-muted">{tr('多人并发极限带宽实测', 'Multi-user maximum bandwidth test')}</div>
                    <div className="text-base font-mono font-bold mt-0.5" style={{ color: 'var(--m-teal)' }}>
                      {task.verify_multi.goodput_mbps.toFixed(1)} Mbps
                    </div>
                  </div>
                  <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">
                    {task.verify_multi.verdict}
                  </span>
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {/* Simple Safety Footer + On-Demand Pro Link */}
      <div className="pt-3 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
        <div className="flex items-center gap-2 m-muted">
          <ShieldCheck className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
          <span>
            {status?.backup_exists
              ? tr('已安全备份出厂网络设置，不满意可随时一键还原。', 'Original network settings backed up. Restore them at any time.')
              : tr('首次调优将自动备份出厂设置，绝对不怕改坏机器。', 'The first tuning run automatically backs up the original settings.')}
          </span>
        </div>
        <div className="flex items-center gap-2 flex-wrap">
          <button
            type="button"
            disabled={!!busy || isRunning}
            onClick={runRollback}
            className="px-3 py-1.5 rounded-xl tcpfit-tab-btn text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
          >
            {busy === 'rollback' ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <RotateCcw className="w-3.5 h-3.5" />}
            {tr('还原出厂设置', 'Restore original settings')}
          </button>
          <button
            type="button"
            data-drool-open-pro-tcpfit="true"
            onClick={() => onOpenAdvanced(selectedNode)}
            className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
          >
            <Sliders className="w-3.5 h-3.5" />
            {tr('专业面板（高级）', 'Full panel (advanced)')}
          </button>
        </div>
      </div>
    </div>
  )

  if (modal) {
    return (
      <div
        className="fixed inset-0 z-50 bg-black/50 backdrop-blur-sm flex items-center justify-center p-3 sm:p-4"
        onClick={(e) => {
          if (e.target === e.currentTarget && onClose) onClose()
        }}
      >
        <div
          className="m-card tcpfit-modal w-full max-w-3xl max-h-[88vh] flex flex-col p-5 sm:p-6 text-[13px]"
          data-drool-tcpfit-simple="true"
          data-drool-tcpfit-modal="true"
        >
          <div className="flex items-start justify-between gap-3 pb-3.5 border-b m-border shrink-0">
            <div className="space-y-2 min-w-0">
              <div className="flex items-center gap-2 flex-wrap">
                <div
                  className={`w-8 h-8 rounded-xl flex items-center justify-center shrink-0 ${
                    modalMode === 'brutal' ? 'm-rose-pill' : 'm-teal-pill'
                  }`}
                >
                  {modalMode === 'brutal' ? <Flame className="w-4 h-4" /> : <Gauge className="w-4 h-4" />}
                </div>
                <div className="text-base font-bold tracking-tight">
                  {modalMode === 'brutal'
                    ? tr('节点狂暴加速 · {0}', 'Node acceleration · {0}', selectedNode?.name || tr('当前服务器', 'Current server'))
                    : tr('一键服务器加速 · {0}', 'Server acceleration · {0}', selectedNode?.name || tr('当前服务器', 'Current server'))}
                </div>
                {modalMode === 'server' && status && (
                  <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${isTuned ? 'm-teal-pill' : 'm-amber-pill'}`}>
                    {isTuned
                      ? tr('已加速 · {0} + {1} · {2} MB', 'Accelerated · {0} + {1} · {2} MB', cc.toUpperCase() || 'BBR', status.profile?.active_qdisc || 'fq', rmemMB)
                      : tr('尚未调优', 'Not tuned')}
                  </span>
                )}
                {modalMode === 'server' && loading && <Loader2 className="w-3.5 h-3.5 animate-spin m-muted" />}
              </div>
              <div className="text-xs m-muted">
                {modalMode === 'brutal'
                  ? tr('给选中的 TCP 节点开启 S13 自适应加速（可选融合首包双发秒开，手机/电脑订阅不用改）。', 'Enable S13 adaptive acceleration for selected TCP nodes, with optional first-packet duplication. No subscription changes needed.')
                  : tr('给整台服务器做基础网络提速和测速（测出来的带宽可直接给节点加速使用，随时可一键还原）。', 'Tune and test the server network. Use measured bandwidth for node acceleration or restore original settings at any time.')}
              </div>

              {/* Clean Segmented Option Switcher separating Server Tuning vs Node Brutal Optimization */}
              {!isMonitorOnly && (
                <div className="inline-flex items-center p-1 mt-0.5 rounded-xl m-subtle border m-border gap-1">
                  <button
                    type="button"
                    data-modal-opt-mode="server"
                    onClick={() => setModalMode('server')}
                    className={`px-3 py-1 rounded-lg text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer transition ${
                      effectiveModalMode === 'server' ? 'm-cocoa shadow-xs' : 'm-muted hover:opacity-90'
                    }`}
                  >
                    <Gauge className="w-3.5 h-3.5" />
                    {tr('服务器调优与测速', 'Server tuning & speed test')}
                  </button>
                  <button
                    type="button"
                    data-modal-opt-mode="brutal"
                    onClick={() => setModalMode('brutal')}
                    className={`px-3 py-1 rounded-lg text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer transition ${
                      effectiveModalMode === 'brutal' ? 'm-cocoa shadow-xs' : 'm-muted hover:opacity-90'
                    }`}
                  >
                    <Flame className="w-3.5 h-3.5" />
                    {tr('节点加速 (S13 Brutal)', 'Node acceleration (S13 Brutal)')}
                  </button>
                </div>
              )}
            </div>

            {onClose && (
              <button
                type="button"
                onClick={onClose}
                aria-label={tr('关闭加速弹窗', 'Close acceleration dialog')}
                className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer shrink-0"
              >
                <X className="w-4 h-4" />
              </button>
            )}
          </div>

          <div className="flex-1 min-h-0 overflow-y-auto pt-4 pr-0.5">
            {effectiveModalMode === 'server' ? (
              serverTuningCard
            ) : selectedNode && !selectedNode.monitor_only ? (
              <DroolBrutalSimple
                embedded
                fixedNode={selectedNode}
                nodes={nodes}
                selectedNodeId={selectedNode.id}
                onSelectNode={onSelectNode}
                onOpenAdvanced={(n) => {
                  if (onOpenBrutalAdvanced) onOpenBrutalAdvanced(n)
                }}
                onUpdated={onUpdated}
                notify={notify}
              />
            ) : null}
          </div>
        </div>
      </div>
    )
  }

  // Full Page Mode in 流口水模式 · 一键服务器加速: 100% Pure Server Tuning (ZERO node Brutal mixed in!)
  return (
    <div className="space-y-4" data-drool-tcpfit-simple="true">
      {/* Step 1: Pick Server */}
      <div className="m-card p-5 space-y-3">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <Server className="w-4 h-4" style={{ color: 'var(--m-cocoa)' }} />
            <span className="text-sm font-bold">{tr('第一步：点选要加速的服务器', 'Step 1: Select the server to accelerate')}</span>
          </div>
          {selectedNode && status && (
            <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${isTuned ? 'm-teal-pill' : 'm-amber-pill'}`}>
              {isTuned
                ? tr('当前已加速 · {0} + {1} · 缓冲 {2} MB', 'Accelerated · {0} + {1} · Buffer {2} MB', cc.toUpperCase() || 'BBR', status.profile?.active_qdisc || 'fq', rmemMB)
                : tr('当前尚未调优 · 建议立即加速', 'Not tuned yet · Acceleration recommended')}
            </span>
          )}
        </div>

        {nodes.length === 0 ? (
          <div className="p-4 rounded-xl m-subtle text-xs flex flex-wrap items-center justify-between gap-3">
            <span className="m-muted">{tr('当前还没有在线服务器，可一键启用本机节点或先接入一台 VPS。', 'No servers online. Enable the local node or connect a VPS first.')}</span>
            {onEnableLocal && (
              <button
                type="button"
                disabled={enablingLocal}
                onClick={onEnableLocal}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
              >
                {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                {enablingLocal ? tr('正在启用本机...', 'Enabling local node…') : tr('一键启用本机节点', 'Enable local node')}
              </button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
            {nodes.map((n) => {
              const active = selectedNode?.id === n.id
              return (
                <button
                  key={n.id}
                  type="button"
                  disabled={!n.online || isRunning}
                  onClick={() => onSelectNode(n.id)}
                  className={`p-3.5 rounded-2xl text-left transition border cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${
                    active ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile hover:opacity-90'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className="w-2 h-2 rounded-full shrink-0"
                        style={{ background: n.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                      />
                      <span className="text-xs font-bold truncate">{n.name}</span>
                    </div>
                    {active && <Check className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <div className="text-[11px] font-mono m-muted mt-1 truncate">
                    {n.public_ipv4 || n.public_host || (n.online ? tr('已在线', 'Online') : tr('离线', 'Offline'))}
                  </div>
                </button>
              )
            })}
          </div>
        )}
      </div>

      {/* Step 2: Pure Server Tuning Cards */}
      {serverTuningCard}
    </div>
  )
}
