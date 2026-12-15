import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Flame,
  Loader2,
  Network,
  Server,
  ShieldCheck,
  Sliders,
  Sparkles,
  Zap,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { RegionFlag } from '@shared/Flags'
import { BrutalHostStatus, BrutalInboundItem, BrutalInstallTask, NodeSummary, ToastFn } from '../../types'
import {
  buildBrutalOverrides,
  claimBrutalAutoApply,
  createLatestRequestGuard,
  isTCPProtocol,
  pollBrutalTask,
  type BrutalAutoApplyIntent,
} from './brutalTask'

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

export const DroolBrutalSimple: React.FC<{
  nodes: NodeSummary[]
  selectedNodeId: number
  onSelectNode: (id: number) => void
  onEnableLocal?: () => void
  enablingLocal?: boolean
  onOpenAdvanced: (node: NodeSummary) => void
  onUpdated: () => void
  notify: ToastFn
  embedded?: boolean
  fixedNode?: NodeSummary
}> = ({
  nodes,
  selectedNodeId,
  onSelectNode,
  onEnableLocal,
  enablingLocal = false,
  onOpenAdvanced,
  onUpdated,
  notify,
  embedded = false,
  fixedNode,
}) => {
  const proxyNodes = useMemo(() => {
    const list = nodes.filter((n) => !n.monitor_only)
    return list.length > 0 ? list : nodes
  }, [nodes])

  const selectedNode =
    fixedNode ||
    proxyNodes.find((n) => n.id === selectedNodeId) ||
    proxyNodes.find((n) => n.online) ||
    proxyNodes[0] ||
    null

  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [brutalStatus, setBrutalStatus] = useState<BrutalHostStatus | null>(null)
  const [brutalTask, setBrutalTask] = useState<BrutalInstallTask | null>(null)
  const [brutalExtreme, setBrutalExtreme] = useState(false)
  const [nodeInbounds, setNodeInbounds] = useState<BrutalInboundItem[]>([])
  const [inboundsLoaded, setInboundsLoaded] = useState(false)
  const [inboundsErr, setInboundsErr] = useState('')
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const refreshGuardRef = useRef(createLatestRequestGuard())
  const localIntentRef = useRef<BrutalAutoApplyIntent | null>(null)
  const activeNodeIdRef = useRef<number | null>(selectedNode?.id ?? null)
  const mountedRef = useRef(true)
  const statusRef = useRef<BrutalHostStatus | null>(null)
  activeNodeIdRef.current = selectedNode?.id ?? null
  statusRef.current = brutalStatus

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      refreshGuardRef.current.cancel()
    }
  }, [])

  const tcpInbounds = useMemo(() => nodeInbounds.filter((inb) => isTCPProtocol(inb.Protocol)), [nodeInbounds])
  const hy2Count = useMemo(() => nodeInbounds.length - tcpInbounds.length, [nodeInbounds, tcpInbounds])

  const activeBrutalIds = useMemo(
    () => tcpInbounds.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).map((inb) => inb.ID),
    [tcpInbounds],
  )

  const sendCmd = async (nodeId: number, action: string, payload: any = {}, signal?: AbortSignal) => {
    const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
      method: 'POST',
      signal,
      body: JSON.stringify({ action, payload }),
    })
    if (res?.ok === false) throw new Error(res.error || '执行失败')
    return parseOut(res?.output)
  }

  const refresh = async (nid: number) => {
    const { id: reqId, signal } = refreshGuardRef.current.begin()
    setLoading(true)
    setInboundsErr('')
    try {
      const [bstRes, inbRes] = await Promise.allSettled([
        sendCmd(nid, 'brutal_detect', {}, signal) as Promise<BrutalHostStatus | null>,
        apiFetch<BrutalInboundItem[]>(`./api/inbounds?view=brutal&node_id=${nid}`, { signal }),
      ])
      if (!mountedRef.current || !refreshGuardRef.current.isCurrent(reqId) || activeNodeIdRef.current !== nid) return

      const bst = bstRes.status === 'fulfilled' ? bstRes.value : null
      setBrutalStatus(bst)
      if (bst?.active_task && bst.active_task.status !== 'idle') {
        setBrutalTask(bst.active_task)
      } else {
        setBrutalTask(null)
      }
      setBrutalExtreme(bst?.brutal_profile === 'extreme')

      if (inbRes.status === 'fulfilled') {
        const mine = Array.isArray(inbRes.value) ? inbRes.value : []
        setNodeInbounds(mine)
        setInboundsLoaded(true)
        setInboundsErr('')
        const tcpMine = mine.filter((inb) => isTCPProtocol(inb.Protocol))
        const currentlyOn = tcpMine.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).map((inb) => inb.ID)
        // If user hasn't enabled any node yet, pre-check all TCP nodes for true 1-click beginner flow;
        // otherwise mirror the live enabled set so user clearly sees what is accelerated.
        setSelectedIds(currentlyOn.length > 0 ? currentlyOn : tcpMine.map((inb) => inb.ID))
      } else {
        // 读取失败不能伪装成空入站列表，避免后续提交误关加速。
        setInboundsLoaded(false)
        setInboundsErr((inbRes.reason as any)?.message || '读取节点入站列表失败，请点击重试')
      }
    } finally {
      if (mountedRef.current && refreshGuardRef.current.isCurrent(reqId) && activeNodeIdRef.current === nid) {
        setLoading(false)
      }
    }
  }

  useEffect(() => {
    localIntentRef.current = null
    setInboundsErr('')
    setInboundsLoaded(false)
    if (selectedNode && selectedNode.online) {
      setNodeInbounds([])
      setSelectedIds([])
      refresh(selectedNode.id)
    } else {
      refreshGuardRef.current.cancel()
      setBrutalStatus(null)
      setBrutalTask(null)
      setNodeInbounds([])
      setSelectedIds([])
    }
    return () => {
      refreshGuardRef.current.cancel()
    }
  }, [selectedNode?.id, selectedNode?.online])

  const applySelectionToBackend = async (
    nid: number,
    targetIds: number[],
    extreme: boolean,
    inboundsSnapshot: BrutalInboundItem[],
  ) => {
    const latestStatus = statusRef.current
    const rateMbps =
      latestStatus?.config?.total_rate_mbps && latestStatus.config.total_rate_mbps >= 20
        ? latestStatus.config.total_rate_mbps
        : latestStatus?.suggested_rate_mbps && latestStatus.suggested_rate_mbps >= 20
          ? latestStatus.suggested_rate_mbps
          : 200
    const tcpSnapshot = inboundsSnapshot.filter((inb) => isTCPProtocol(inb.Protocol))
    const inboundOverrides = buildBrutalOverrides(inboundsSnapshot, targetIds)
    await apiFetch(`./api/nodes/${nid}/brutal/config`, {
      method: 'POST',
      body: JSON.stringify({
        config: {
          ...(latestStatus?.config || {}),
          enabled: targetIds.length > 0 || (latestStatus?.config?.custom_ports?.length || 0) > 0,
          default_engine: latestStatus?.config?.default_engine || 'brutal',
          strategy: latestStatus?.config?.strategy === 'global_pool' ? 'global_pool' : 'smart_auto',
          auto_protect: latestStatus?.config?.auto_protect ?? true,
          total_rate_mbps: rateMbps,
          cwnd_gain: extreme ? 25 : 20,
          overbook_pct: latestStatus?.config?.overbook_pct || 112,
          kernel_profile: extreme ? 'extreme' : 'standard',
        },
        ...(tcpSnapshot.length > 0 ? { inbound_overrides: inboundOverrides } : {}),
      }),
    })
  }

  useEffect(() => {
    if (!selectedNode || !brutalTask || brutalTask.status !== 'running' || !brutalTask.task_id) return
    const targetNodeId = selectedNode.id
    const expectedTaskId = brutalTask.task_id
    let active = true
    const stop = pollBrutalTask(
      expectedTaskId,
      (signal) => sendCmd(targetNodeId, 'brutal_task_status', {}, signal),
      async ({ task: next, finished, replaced }) => {
        if (!active || !mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        setBrutalTask(next)
        if (replaced) {
          localIntentRef.current = null
          if (next.status !== 'running') {
            await refresh(targetNodeId)
            if (active && mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
          }
          return
        }
        if (!finished) return
        if (next.status === 'done') {
          const intent = claimBrutalAutoApply(localIntentRef.current, targetNodeId, next.task_id)
          if (intent) {
            localIntentRef.current = null
            try {
              await applySelectionToBackend(intent.nodeId, intent.targetIds, intent.extreme, intent.inbounds)
              if (mountedRef.current) {
                notify(
                  intent.targetIds.length > 0
                    ? `狂暴加速引擎已安装，已保存 ${intent.targetIds.length} 个 TCP 节点加速配置，等待节点同步`
                    : 'TCP Brutal 引擎已安装，配置已保存并等待节点同步',
                )
              }
            } catch (err: any) {
              if (mountedRef.current) {
                notify('狂暴引擎已安装，但保存节点加速配置失败：' + (err?.message || '请重试'), 'err')
              }
            }
          } else {
            notify('TCP Brutal 后台安装任务已完成')
          }
        } else if (next.status === 'error') {
          localIntentRef.current = null
          notify('狂暴加速安装未完成：' + (next.error || '请点击专业面板查看日志'), 'err')
        }
        if (!active || !mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        await refresh(targetNodeId)
        if (active && mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
      },
      1500,
    )
    return () => {
      active = false
      stop()
    }
  }, [selectedNode?.id, brutalTask?.status, brutalTask?.task_id])

  const toggleNodeSelection = (inbId: number) => {
    setSelectedIds((prev) => (prev.includes(inbId) ? prev.filter((id) => id !== inbId) : [...prev, inbId]))
  }

  const handleApply = async () => {
    if (!selectedNode) return
    if (!inboundsLoaded) {
      notify(inboundsErr || '节点入站列表尚未加载成功，请先刷新重试', 'err')
      return
    }
    const targetNodeId = selectedNode.id
    const targetIds = [...selectedIds]
    const extreme = brutalExtreme
    const inboundsSnapshot = [...nodeInbounds]
    setBusy('apply')
    try {
      const needInstall =
        !brutalStatus?.brutal_loaded ||
        (extreme && brutalStatus.brutal_profile !== 'extreme') ||
        (!extreme && brutalStatus.brutal_profile === 'extreme')

      if (needInstall) {
        const st: BrutalInstallTask = await sendCmd(targetNodeId, 'brutal_install', {
          profile: extreme ? 'extreme' : 'standard',
        })
        if (!mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        if (st.status === 'done') {
          await applySelectionToBackend(targetNodeId, targetIds, extreme, inboundsSnapshot)
          notify('狂暴加速配置已保存，等待节点同步')
          await refresh(targetNodeId)
          onUpdated()
          return
        }
        if (st.status === 'running' && st.task_id) {
          localIntentRef.current = {
            nodeId: targetNodeId,
            taskId: st.task_id,
            targetIds,
            extreme,
            inbounds: inboundsSnapshot,
            consumed: false,
          }
        } else {
          localIntentRef.current = null
        }
        setBrutalTask(st)
        notify('正在后台自动安装 TCP Brutal 引擎，完成后将自动保存已勾选节点的加速配置...')
        return
      }

      await applySelectionToBackend(targetNodeId, targetIds, extreme, inboundsSnapshot)
      notify(
        targetIds.length > 0
          ? `已保存「${selectedNode.name}」的 ${targetIds.length} 个 TCP 节点加速配置，等待节点同步`
          : `已保存关闭「${selectedNode.name}」全部 TCP 节点加速配置，等待节点同步`,
      )
      await refresh(targetNodeId)
      onUpdated()
    } catch (err: any) {
      localIntentRef.current = null
      notify('保存节点狂暴加速配置失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const handleDisableAll = async () => {
    if (!selectedNode) return
    setBusy('off')
    try {
      await apiFetch(`./api/nodes/${selectedNode.id}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify({
          config: {
            ...(brutalStatus?.config || {}),
            enabled: false,
            total_rate_mbps: brutalStatus?.config?.total_rate_mbps || 200,
            cwnd_gain: brutalStatus?.config?.cwnd_gain || 20,
          },
          toggle_all_tcp: false,
        }),
      })
      notify(`已保存关闭「${selectedNode.name}」全部节点的 TCP 狂暴接管，等待节点同步`)
      await refresh(selectedNode.id)
      onUpdated()
    } catch (err: any) {
      notify('关闭失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const engineLoaded = Boolean(brutalStatus?.brutal_loaded || brutalStatus?.skyline_active)
  const isInstalling = brutalTask?.status === 'running'
  const unsupported = brutalStatus?.brutal_supported === false && !brutalStatus?.skyline_active
  const needProfileSwitch =
    Boolean(brutalStatus?.brutal_loaded) &&
    ((brutalExtreme && brutalStatus?.brutal_profile !== 'extreme') ||
      (!brutalExtreme && brutalStatus?.brutal_profile === 'extreme'))

  const coreContent = selectedNode && selectedNode.online && (
    <div className={embedded ? 'space-y-4' : 'space-y-4'}>
      {/* Node Picker Card */}
      <div className={embedded ? 'p-4 rounded-2xl m-subtle border m-border space-y-3' : 'm-card p-5 space-y-3.5'}>
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <Network className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <span className="text-sm font-bold">
              {embedded ? `选择本机要加速的 TCP 节点（${selectedNode.name}）` : '第二步：勾选要加速的 TCP 节点（节点级优化）'}
            </span>
          </div>
          <div className="flex items-center gap-2 flex-wrap">
            {loading && (
              <span className="text-xs m-muted inline-flex items-center gap-1">
                <Loader2 className="w-3.5 h-3.5 animate-spin" /> 检测中...
              </span>
            )}
            {tcpInbounds.length > 0 && !unsupported && (
              <>
                <button
                  type="button"
                  disabled={isInstalling || !!busy}
                  onClick={() => setSelectedIds(tcpInbounds.map((i) => i.ID))}
                  className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-medium cursor-pointer"
                >
                  全选 ({tcpInbounds.length})
                </button>
                <button
                  type="button"
                  disabled={isInstalling || !!busy}
                  onClick={() => setSelectedIds([])}
                  className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-medium cursor-pointer"
                >
                  清空
                </button>
              </>
            )}
          </div>
        </div>

        {inboundsErr ? (
          <div className="p-3.5 rounded-xl m-rose-pill text-xs flex items-center justify-between gap-2">
            <span>{inboundsErr}</span>
            <button
              type="button"
              onClick={() => refresh(selectedNode.id)}
              className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold cursor-pointer shrink-0"
            >
              重试
            </button>
          </div>
        ) : tcpInbounds.length === 0 ? (
          <div className="p-3.5 rounded-xl m-card border m-border text-xs m-muted leading-relaxed">
            当前服务器暂无 TCP 代理节点（VLESS / AnyTLS / Trojan / VMess / SS 等）。你可以先在下方一键预装 Brutal 引擎，建好节点后在「节点管理」即可 1 秒开关。
          </div>
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
            {tcpInbounds.map((inb) => {
              const checked = !unsupported && selectedIds.includes(inb.ID)
              const liveOn = Boolean(inb.tcpBrutal?.enabled) && engineLoaded
              return (
                <button
                  key={inb.ID}
                  type="button"
                  data-drool-brutal-node={inb.ID}
                  disabled={isInstalling || !!busy || unsupported}
                  onClick={() => toggleNodeSelection(inb.ID)}
                  className={`p-3 rounded-xl text-left border transition cursor-pointer disabled:opacity-55 disabled:cursor-not-allowed ${
                    checked ? 'm-card border-[var(--m-rose)] shadow-xs' : 'tcpfit-metric-tile hover:opacity-90'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span
                        className={`w-4 h-4 rounded-md flex items-center justify-center shrink-0 border ${
                          checked ? 'm-cocoa border-transparent' : 'm-border m-subtle'
                        }`}
                      >
                        {checked && <Check className="w-3 h-3" />}
                      </span>
                      <span className="text-xs font-bold truncate">{inb.Name}</span>
                    </div>
                    {unsupported ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">
                        不可用
                      </span>
                    ) : liveOn ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-rose-pill font-semibold shrink-0">
                        加速中
                      </span>
                    ) : checked ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-teal-pill font-semibold shrink-0">
                        待开启
                      </span>
                    ) : (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">
                        未开启
                      </span>
                    )}
                  </div>
                  <div className="flex items-center justify-between gap-2 mt-1.5 text-[10.5px] m-muted font-mono">
                    <span className="uppercase">{inb.Protocol}</span>
                    <span>:{inb.ListenPort}</span>
                  </div>
                </button>
              )
            })}
          </div>
        )}

        {hy2Count > 0 && (
          <div className="text-[11px] m-muted">
            已自动跳过 {hy2Count} 个 Hysteria2 节点（其底层为 UDP QUIC 原生 Brutal，无需 TCP Brutal 接管）。
          </div>
        )}
      </div>

      {/* Unsupported Notice OR Strategy Cards + Apply */}
      {unsupported ? (
        <div className={embedded ? 'space-y-3' : 'm-card p-5 space-y-3'}>
          <div className="p-4 rounded-2xl m-rose-pill text-xs flex items-start gap-2.5">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <div className="space-y-1">
              <div className="font-bold">当前服务器环境暂不支持加载 TCP Brutal 内核模块</div>
              <div>{brutalStatus?.brutal_unsupported_reason || '需 KVM / 独立服务器且 Linux 内核 ≥ 5.10。'}</div>
            </div>
          </div>
          <div className="pt-2 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
            <span className="m-muted">可升级内核（如 Ubuntu HWE 5.15+ / Debian 12+）后自动解锁，或切至其他已支持服务器。</span>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              专业面板（查看诊断）
            </button>
          </div>
        </div>
      ) : (
        <div className={embedded ? 'space-y-3.5' : 'm-card p-5 space-y-4'}>
          {!embedded && (
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <Sparkles className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span className="text-sm font-bold">第三步：选择狂暴加速力度（不用懂任何参数）</span>
              </div>
              <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${engineLoaded ? 'm-teal-pill' : 'm-rose-pill'}`}>
                {engineLoaded
                  ? `内核引擎已就绪 (${brutalStatus?.brutal_profile === 'extreme' ? '极限版' : '标准版'})`
                  : '首次启用将自动编译安装 Brutal v2 内核引擎'}
              </span>
            </div>
          )}

          {/* Two Mode Cards */}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
            <button
              type="button"
              data-drool-brutal-mode="standard"
              disabled={isInstalling || !!busy}
              onClick={() => setBrutalExtreme(false)}
              className={`p-4 rounded-2xl text-left transition border cursor-pointer flex flex-col justify-between gap-3 ${
                !brutalExtreme ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile hover:opacity-90'
              }`}
            >
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="w-9 h-9 rounded-2xl m-teal-pill flex items-center justify-center">
                    <Zap className="w-4 h-4" />
                  </div>
                  <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-teal-pill font-semibold">
                    日常首选 · 防自崩
                  </span>
                </div>
                <div>
                  <div className="text-sm font-bold flex items-center gap-1.5">
                    <span>稳妥抢占（推荐）</span>
                    {!brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                    TCP Brutal v2 标准版（min_ack 80%）+ 内核队列感知自适应融合引擎，自动把保活/轻流闲置带宽让给高速连接，高丢包自动提增益并内置三触发防自崩护栏。
                  </p>
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5 text-[10px]">
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">队列弹性回收</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">三触发防自崩</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">客户端零改动</span>
              </div>
            </button>

            <button
              type="button"
              data-drool-brutal-mode="extreme"
              disabled={isInstalling || !!busy}
              onClick={() => setBrutalExtreme(true)}
              className={`p-4 rounded-2xl text-left transition border cursor-pointer flex flex-col justify-between gap-3 ${
                brutalExtreme ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile hover:opacity-90'
              }`}
            >
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="w-9 h-9 rounded-2xl m-rose-pill flex items-center justify-center">
                    <Flame className="w-4 h-4" />
                  </div>
                  <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-rose-pill font-semibold">
                    高丢包烂线专用
                  </span>
                </div>
                <div>
                  <div className="text-sm font-bold flex items-center gap-1.5">
                    <span>极端烂线极限版</span>
                    {brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                    放宽内核最低 ACK 阈值（55%，最高 1.82× 丢包补偿）并提升发包窗口增益至 2.5×，专治严重晚高峰丢包或超售线路。
                  </p>
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5 text-[10px]">
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">min_ack 55%</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">2.5× 窗口增益</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">仍保留防崩护栏</span>
              </div>
            </button>
          </div>

          {/* Live Install Task Progress */}
          {brutalTask && brutalTask.status === 'running' && (
            <div className="p-3.5 rounded-2xl tcpfit-metric-tile space-y-2">
              <div className="flex items-center justify-between text-xs">
                <span className="font-bold inline-flex items-center gap-2">
                  <Loader2 className="w-3.5 h-3.5 animate-spin" style={{ color: 'var(--m-rose)' }} />
                  {brutalTask.stage || '正在自动编译安装 TCP Brutal v2 内核引擎...'}
                </span>
                <span className="font-mono text-[11px] m-muted">{brutalTask.progress_pct || 0}%</span>
              </div>
              <div className="h-2 rounded-full overflow-hidden m-subtle">
                <div
                  className="h-full transition-all duration-300"
                  style={{ width: `${Math.max(5, brutalTask.progress_pct || 0)}%`, background: 'var(--m-rose)' }}
                />
              </div>
            </div>
          )}

          {/* Action Buttons */}
          <div className="flex items-center justify-end gap-2.5 flex-wrap pt-1">
            {activeBrutalIds.length > 0 && (
              <button
                type="button"
                disabled={!!busy || isInstalling}
                onClick={handleDisableAll}
                className="px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold cursor-pointer disabled:opacity-50"
              >
                {busy === 'off' ? '关闭中...' : '全部关闭狂暴加速'}
              </button>
            )}
            <button
              type="button"
              data-drool-brutal-apply="true"
              disabled={!!busy || isInstalling || !inboundsLoaded}
              onClick={handleApply}
              className="px-5 py-2 rounded-xl m-cocoa text-xs font-bold inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'apply' || isInstalling ? (
                <Loader2 className="w-3.5 h-3.5 animate-spin" />
              ) : (
                <Flame className="w-3.5 h-3.5" />
              )}
              {isInstalling
                ? `安装引擎中 (${brutalTask?.progress_pct || 0}%)...`
                : !engineLoaded
                  ? selectedIds.length > 0
                    ? `一键安装引擎并加速 ${selectedIds.length} 个节点`
                    : '一键预装 Brutal 引擎'
                  : needProfileSwitch
                    ? `重编切换为${brutalExtreme ? '极限版' : '标准版'}并应用`
                    : selectedIds.length > 0
                      ? `一键应用节点狂暴加速 (${selectedIds.length}/${tcpInbounds.length})`
                      : '保存并关闭已选节点加速'}
            </button>
          </div>

          {/* Safety Footer + Pro Workbench Link */}
          <div className="pt-3 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
            <div className="flex items-center gap-2 m-muted">
              <ShieldCheck className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <span>仅作用于已选 TCP 代理节点，手机/电脑订阅链接零改动，随时可单独关闭。</span>
            </div>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              专业面板（按端口细调）
            </button>
          </div>
        </div>
      )}
    </div>
  )

  if (embedded) {
    return (
      <div data-drool-brutal-simple="true">
        {!selectedNode || !selectedNode.online ? (
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">当前服务器离线，暂时无法配置节点狂暴加速。</div>
        ) : (
          coreContent
        )}
      </div>
    )
  }

  return (
    <div className="space-y-4" data-drool-brutal-simple="true">
      {/* Step 1: Pick Server Hosting the Nodes */}
      <div className="m-card p-5 space-y-3">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <Server className="w-4 h-4" style={{ color: 'var(--m-cocoa)' }} />
            <span className="text-sm font-bold">第一步：选择要优化节点所在的服务器</span>
          </div>
          {selectedNode && brutalStatus && (
            <span
              className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${
                engineLoaded && activeBrutalIds.length > 0
                  ? 'm-teal-pill'
                  : unsupported
                    ? 'm-subtle m-muted'
                    : 'm-rose-pill'
              }`}
            >
              {unsupported
                ? '环境暂不支持 Brutal'
                : engineLoaded
                  ? activeBrutalIds.length > 0
                    ? `加速中 · ${activeBrutalIds.length}/${tcpInbounds.length} 个 TCP 节点`
                    : `引擎已就绪 · 0/${tcpInbounds.length} 个节点开启`
                  : `引擎未安装 · 共 ${tcpInbounds.length} 个 TCP 节点`}
            </span>
          )}
        </div>

        {proxyNodes.length === 0 ? (
          <div className="p-4 rounded-xl m-subtle text-xs flex flex-wrap items-center justify-between gap-3">
            <span className="m-muted">当前还没有在线代理服务器，可一键启用本机节点或先接入一台 VPS。</span>
            {onEnableLocal && (
              <button
                type="button"
                disabled={enablingLocal}
                onClick={onEnableLocal}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
              >
                {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                {enablingLocal ? '正在启用本机...' : '一键启用本机节点'}
              </button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
            {proxyNodes.map((n) => {
              const active = selectedNode?.id === n.id
              return (
                <button
                  key={n.id}
                  type="button"
                  data-drool-brutal-server={n.id}
                  disabled={!n.online || isInstalling}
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
                      <RegionFlag code={n.region_code} />
                      <span className="text-xs font-bold truncate">{n.name}</span>
                    </div>
                    {active && <Check className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <div className="flex items-center justify-between gap-2 text-[11px] font-mono m-muted mt-1">
                    <span className="truncate">{n.public_ipv4 || n.public_host || (n.online ? '已在线' : '离线')}</span>
                    <span className="shrink-0">{n.inbound_count} 入站</span>
                  </div>
                </button>
              )
            })}
          </div>
        )}
      </div>

      {coreContent}
    </div>
  )
}
