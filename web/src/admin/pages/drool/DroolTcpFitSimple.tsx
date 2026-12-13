import React, { useEffect, useRef, useState } from 'react'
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

interface SimpleTask {
  task_id?: string
  mode?: string
  status: 'idle' | 'running' | 'done' | 'error' | 'canceled'
  stage?: string
  progress_pct?: number
  peer_label?: string
  error?: string
  summary?: string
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

export const DroolTcpFitSimple: React.FC<{
  nodes: NodeSummary[]
  selectedNodeId: number
  onSelectNode: (id: number) => void
  onOpenAdvanced: (node: NodeSummary) => void
  onOpenBrutalAdvanced?: (node: NodeSummary) => void
  onUpdated: () => void
  notify: ToastFn
  modal?: boolean
  fixedNode?: NodeSummary
  onClose?: () => void
}> = ({
  nodes,
  selectedNodeId,
  onSelectNode,
  onOpenAdvanced,
  onOpenBrutalAdvanced,
  onUpdated,
  notify,
  modal = false,
  fixedNode,
  onClose,
}) => {
  const confirm = useConfirm()
  const selectedNode = fixedNode || nodes.find((n) => n.id === selectedNodeId) || nodes.find((n) => n.online) || nodes[0] || null
  const [modalMode, setModalMode] = useState<'server' | 'brutal'>('server')
  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [status, setStatus] = useState<SimpleStatus | null>(null)
  const [task, setTask] = useState<SimpleTask | null>(null)
  const pollRef = useRef<number | null>(null)

  const sendCmd = async (nodeId: number, action: string, payload: any = {}) => {
    const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
      method: 'POST',
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || '执行失败')
    return parseOut(res?.output)
  }

  const refresh = async (nid: number) => {
    setLoading(true)
    try {
      const st = (await sendCmd(nid, 'detect_network', {})) as SimpleStatus
      setStatus(st)
      if (st?.active_task && st.active_task.status !== 'idle') {
        setTask(st.active_task)
      } else {
        setTask(null)
      }
    } catch {
      setStatus(null)
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    setModalMode('server')
  }, [fixedNode?.id])

  useEffect(() => {
    if (pollRef.current) {
      window.clearInterval(pollRef.current)
      pollRef.current = null
    }
    if (selectedNode && selectedNode.online) {
      refresh(selectedNode.id)
    } else {
      setStatus(null)
      setTask(null)
    }
    return () => {
      if (pollRef.current) window.clearInterval(pollRef.current)
    }
  }, [selectedNode?.id, selectedNode?.online])

  useEffect(() => {
    if (pollRef.current) {
      window.clearInterval(pollRef.current)
      pollRef.current = null
    }
    if (!selectedNode || !task || task.status !== 'running') return
    pollRef.current = window.setInterval(async () => {
      try {
        const next: SimpleTask = await sendCmd(selectedNode.id, 'tcpfit_task_status', {})
        setTask(next)
        if (next && next.status !== 'running') {
          if (pollRef.current) {
            window.clearInterval(pollRef.current)
            pollRef.current = null
          }
          if (next.status === 'done') {
            notify('全面深度调优已完成，服务器现已进入最佳加速状态！')
          } else if (next.status === 'error') {
            notify('全面调优未完成：' + (next.error || '请稍后重试'), 'err')
          } else if (next.status === 'canceled') {
            notify(next.stage || '任务已取消')
          }
          refresh(selectedNode.id)
          onUpdated()
        }
      } catch {
        // retry on next tick
      }
    }, 1200)
    return () => {
      if (pollRef.current) window.clearInterval(pollRef.current)
    }
  }, [selectedNode?.id, task?.status, task?.task_id])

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
      notify(`「${selectedNode.name}」已完成 3 秒极速基础调优（BBR + FQ + 智能缓冲 + 首屏加速）！`)
      onUpdated()
    } catch (err: any) {
      notify('基础调优失败：' + err.message, 'err')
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
      setTask(st)
      notify('已开始一键全面深度调优，正在自动优选公共测速节点并实测优化...')
    } catch (err: any) {
      notify('启动全面调优失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const cancelAutoTune = async () => {
    if (!selectedNode) return
    setBusy('cancel')
    try {
      const st: SimpleTask = await sendCmd(selectedNode.id, 'tcpfit_task_cancel', {})
      setTask(st)
      notify(st.stage || '已发送取消请求')
    } catch (err: any) {
      notify('取消失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const runRollback = async () => {
    if (!selectedNode) return
    const ok = await confirm({
      title: '一键还原出厂网络设置',
      message: `确定将「${selectedNode.name}」恢复到调优前的原始网络状态？`,
      confirmLabel: '确认还原',
      danger: true,
    })
    if (!ok) return
    setBusy('rollback')
    try {
      const out = await sendCmd(selectedNode.id, 'rollback_network', { purge_swap: false })
      if (out?.status) setStatus(out.status)
      else await refresh(selectedNode.id)
      notify(`「${selectedNode.name}」已无损还原至出厂设置`)
      onUpdated()
    } catch (err: any) {
      notify('还原失败：' + err.message, 'err')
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
            <span className="text-sm font-bold">第二步：挑一种最适合你的服务器调优方式（不用懂任何参数）</span>
          </div>
          {loading && (
            <span className="text-xs m-muted inline-flex items-center gap-1.5">
              <Loader2 className="w-3.5 h-3.5 animate-spin" /> 检测状态中...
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
              <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">约 3 秒 · 零等待</span>
            </div>
            <div>
              <div className="text-sm font-bold">极速基础调优（不想等选这个）</div>
              <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                立即开启 BBR 拥塞加速 + FQ 调度 + 按本机内存自动算安全大缓冲 + 首包提速，全程无需测速等待，零流量消耗，3 秒直接起飞。
              </p>
            </div>
            <div className="flex flex-wrap gap-1.5 text-[10px]">
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">开启 BBR + FQ</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">防卡顿智能缓冲</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">不消耗流量</span>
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
            {busy === 'base' ? '正在应用基础加速...' : isTuned ? '重新应用 3 秒基础调优' : '立即 3 秒基础调优'}
          </button>
        </div>

        {/* Option B: Full Auto Deep Tune */}
        <div className="p-5 rounded-2xl m-subtle border border-[var(--m-rose)] flex flex-col justify-between gap-4">
          <div className="space-y-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="w-10 h-10 rounded-2xl m-rose-pill flex items-center justify-center">
                <Gauge className="w-5 h-5" />
              </div>
              <span className="px-2.5 py-0.5 rounded-full text-[11px] m-rose-pill font-semibold">约 1~2 分钟 · 效果最好</span>
            </div>
            <div>
              <div className="text-sm font-bold">全面深度调优（实测带宽与防限速）</div>
              <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                自动挑选最近的全球公共测速节点（没装组件自动补装），现场实测真实口子并排查机房限速器，自动定制专属参数并测速验证效果。
              </p>
            </div>
            <div className="flex flex-wrap gap-1.5 text-[10px]">
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">自动选最近公共测速点</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">防机房限速暴跌</span>
              <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">调完自动测速复验</span>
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
              {busy === 'auto' ? '正在启动全面调优...' : '一键全面深度调优（推荐）'}
            </button>
          ) : (
            <button
              type="button"
              disabled={busy === 'cancel'}
              onClick={cancelAutoTune}
              className="w-full py-2.5 rounded-xl m-rose-pill text-xs font-bold inline-flex items-center justify-center gap-1.5 cursor-pointer"
            >
              <Square className="w-3.5 h-3.5" />
              取消调优，保留已应用的设置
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
              <span>{task.stage || '处理中...'}</span>
            </div>
            <span className="font-mono text-[11px] m-muted">
              {task.peer_label ? `测速点：${task.peer_label} · ` : ''}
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
                    <div className="text-[11px] m-muted">单线程看视频 / 下载实测</div>
                    <div className="text-base font-mono font-bold mt-0.5" style={{ color: 'var(--m-teal)' }}>
                      {task.verify_single.goodput_mbps.toFixed(1)} Mbps
                    </div>
                  </div>
                  <span className="px-2.5 py-0.5 rounded-full text-[11px] m-teal-pill font-semibold">
                    丢包 {task.verify_single.loss_pct.toFixed(2)}%
                  </span>
                </div>
              )}
              {task.verify_multi && (
                <div className="p-3 rounded-xl m-subtle flex items-center justify-between">
                  <div>
                    <div className="text-[11px] m-muted">多人并发极限带宽实测</div>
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
              ? '已安全备份出厂网络设置，不满意可随时一键还原。'
              : '首次调优将自动备份出厂设置，绝对不怕改坏机器。'}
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
            还原出厂设置
          </button>
          <button
            type="button"
            data-drool-open-pro-tcpfit="true"
            onClick={() => onOpenAdvanced(selectedNode)}
            className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
          >
            <Sliders className="w-3.5 h-3.5" />
            专业面板（高级）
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
                    ? `节点狂暴加速 · ${selectedNode?.name || '当前服务器'}`
                    : `一键服务器加速 · ${selectedNode?.name || '当前服务器'}`}
                </div>
                {modalMode === 'server' && status && (
                  <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${isTuned ? 'm-teal-pill' : 'm-amber-pill'}`}>
                    {isTuned
                      ? `已加速 · ${cc.toUpperCase() || 'BBR'} + ${status.profile?.active_qdisc || 'fq'} · ${rmemMB} MB`
                      : '尚未调优'}
                  </span>
                )}
                {modalMode === 'server' && loading && <Loader2 className="w-3.5 h-3.5 animate-spin m-muted" />}
              </div>
              <div className="text-xs m-muted">
                {modalMode === 'brutal'
                  ? '节点级优化：针对高丢包 / 晚高峰卡顿线路，为已选 TCP 代理节点套上单边狂暴发包加速（客户端零改动）。'
                  : '服务器级优化：不用懂任何内核参数，二选一优化整机 BBR / 队列 / 缓冲，随时可一键还原出厂设置。'}
              </div>

              {/* Clean Segmented Option Switcher separating Server Tuning vs Node Brutal Optimization */}
              <div className="inline-flex items-center p-1 mt-0.5 rounded-xl m-subtle border m-border gap-1">
                <button
                  type="button"
                  data-modal-opt-mode="server"
                  onClick={() => setModalMode('server')}
                  className={`px-3 py-1 rounded-lg text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer transition ${
                    modalMode === 'server' ? 'm-cocoa shadow-xs' : 'm-muted hover:opacity-90'
                  }`}
                >
                  <Gauge className="w-3.5 h-3.5" />
                  服务器调优 (BBR / TCPFit)
                </button>
                <button
                  type="button"
                  data-modal-opt-mode="brutal"
                  onClick={() => setModalMode('brutal')}
                  className={`px-3 py-1 rounded-lg text-xs font-semibold inline-flex items-center gap-1.5 cursor-pointer transition ${
                    modalMode === 'brutal' ? 'm-cocoa shadow-xs' : 'm-muted hover:opacity-90'
                  }`}
                >
                  <Flame className="w-3.5 h-3.5" />
                  节点狂暴加速 (TCP Brutal)
                </button>
              </div>
            </div>

            {onClose && (
              <button
                type="button"
                onClick={onClose}
                aria-label="关闭加速弹窗"
                className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer shrink-0"
              >
                <X className="w-4 h-4" />
              </button>
            )}
          </div>

          <div className="flex-1 min-h-0 overflow-y-auto pt-4 pr-0.5">
            {modalMode === 'server' ? (
              serverTuningCard
            ) : selectedNode ? (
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
            <span className="text-sm font-bold">第一步：点选要加速的服务器</span>
          </div>
          {selectedNode && status && (
            <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${isTuned ? 'm-teal-pill' : 'm-amber-pill'}`}>
              {isTuned
                ? `当前已加速 · ${cc.toUpperCase() || 'BBR'} + ${status.profile?.active_qdisc || 'fq'} · 缓冲 ${rmemMB} MB`
                : '当前尚未调优 · 建议立即加速'}
            </span>
          )}
        </div>

        {nodes.length === 0 ? (
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">当前还没有在线服务器，请先接入一台 VPS。</div>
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
                    {n.public_ipv4 || n.public_host || (n.online ? '已在线' : '离线')}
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
