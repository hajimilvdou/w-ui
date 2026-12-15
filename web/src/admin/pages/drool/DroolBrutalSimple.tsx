import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Flame,
  Gauge,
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
  parseRateMbpsInput,
  pollBrutalTask,
  resolveServerRateState,
  type BrutalAutoApplyIntent,
} from './brutalTask'

const QUICK_RATE_PRESETS = [100, 200, 500, 1000, 2500]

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
  const [selectedEngine, setSelectedEngine] = useState<'brutal' | 'skyline'>('brutal')
  const [brutalExtreme, setBrutalExtreme] = useState(false)
  const [rateInput, setRateInput] = useState('')
  const [editingRate, setEditingRate] = useState(false)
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
  const rateState = useMemo(() => resolveServerRateState(brutalStatus), [brutalStatus])
  const parsedRate = useMemo(() => parseRateMbpsInput(rateInput), [rateInput])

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
      if (bst?.config?.default_engine === 'skyline' && (bst.skyline_supported || bst.skyline_active)) {
        setSelectedEngine('skyline')
      } else {
        setSelectedEngine('brutal')
      }
      const nextRate = resolveServerRateState(bst)
      setRateInput(nextRate.initialInput)
      setEditingRate(false)

      if (inbRes.status === 'fulfilled') {
        const mine = Array.isArray(inbRes.value) ? inbRes.value : []
        setNodeInbounds(mine)
        setInboundsLoaded(true)
        setInboundsErr('')
        const tcpMine = mine.filter((inb) => isTCPProtocol(inb.Protocol))
        const currentlyOn = tcpMine.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).map((inb) => inb.ID)
        setSelectedIds(currentlyOn.length > 0 ? currentlyOn : tcpMine.map((inb) => inb.ID))
      } else {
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
    setEditingRate(false)
    if (selectedNode && selectedNode.online) {
      setNodeInbounds([])
      setSelectedIds([])
      setRateInput('')
      refresh(selectedNode.id)
    } else {
      refreshGuardRef.current.cancel()
      setBrutalStatus(null)
      setBrutalTask(null)
      setNodeInbounds([])
      setSelectedIds([])
      setRateInput('')
    }
    return () => {
      refreshGuardRef.current.cancel()
    }
  }, [selectedNode?.id, selectedNode?.online])

  const applySelectionToBackend = async (
    nid: number,
    targetIds: number[],
    engine: 'brutal' | 'skyline',
    extreme: boolean,
    confirmedRateMbps: number | undefined,
    inboundsSnapshot: BrutalInboundItem[],
  ) => {
    const latestStatus = statusRef.current
    const latestRate = resolveServerRateState(latestStatus)
    const hasValidRate = typeof confirmedRateMbps === 'number' && confirmedRateMbps >= 10
    const nextRateConfigured = hasValidRate || latestRate.configured
    const nextRateMbps = hasValidRate
      ? confirmedRateMbps
      : latestRate.configured
        ? latestRate.configuredMbps
        : 0

    const tcpSnapshot = inboundsSnapshot.filter((inb) => isTCPProtocol(inb.Protocol))
    const inboundOverrides = buildBrutalOverrides(inboundsSnapshot, targetIds)
    await apiFetch(`./api/nodes/${nid}/brutal/config`, {
      method: 'POST',
      body: JSON.stringify({
        config: {
          ...(latestStatus?.config || {}),
          enabled: targetIds.length > 0 || (latestStatus?.config?.custom_ports?.length || 0) > 0,
          default_engine: engine,
          strategy: latestStatus?.config?.strategy === 'global_pool' ? 'global_pool' : 'smart_auto',
          auto_protect: latestStatus?.config?.auto_protect ?? true,
          rate_configured: nextRateConfigured,
          total_rate_mbps: nextRateConfigured ? nextRateMbps : 0,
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
              const eng = intent.engine || 'brutal'
              await applySelectionToBackend(
                intent.nodeId,
                intent.targetIds,
                eng,
                intent.extreme,
                intent.totalRateMbps,
                intent.inbounds,
              )
              if (mountedRef.current) {
                const engLabel = eng === 'skyline' ? 'Skyline Speeder' : 'TCP Brutal'
                notify(
                  intent.targetIds.length > 0
                    ? `${engLabel} 已装好，已为 ${intent.targetIds.length} 个 TCP 节点开启加速`
                    : `${engLabel} 已装好，本机配置已保存（建好 TCP 节点即可一键开启）`,
                )
              }
            } catch (err: any) {
              if (mountedRef.current) {
                notify('加速引擎已装好，但保存配置失败：' + (err?.message || '请重试'), 'err')
              }
            }
          } else {
            notify('加速引擎后台任务已完成')
          }
        } else if (next.status === 'error') {
          localIntentRef.current = null
          notify('安装失败（系统已自动清理残留）：' + (next.error || '请查看下方日志'), 'err')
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

  const skylineAvailable = Boolean(brutalStatus?.skyline_supported || brutalStatus?.skyline_active)
  const isArmHost = Boolean(brutalStatus?.arch && brutalStatus.arch !== 'amd64')
  const engineLoaded =
    selectedEngine === 'skyline' ? Boolean(brutalStatus?.skyline_active) : Boolean(brutalStatus?.brutal_loaded)
  const anyEngineLoaded = Boolean(brutalStatus?.brutal_loaded || brutalStatus?.skyline_active)
  const isInstalling = brutalTask?.status === 'running'
  const unsupported = brutalStatus?.brutal_supported === false && !skylineAvailable
  const needProfileSwitch =
    selectedEngine === 'brutal' &&
    Boolean(brutalStatus?.brutal_loaded) &&
    ((brutalExtreme && brutalStatus?.brutal_profile !== 'extreme') ||
      (!brutalExtreme && brutalStatus?.brutal_profile === 'extreme'))
  const needInstall = selectedEngine === 'skyline' ? !brutalStatus?.skyline_active : !brutalStatus?.brutal_loaded || needProfileSwitch

  const handleApply = async () => {
    if (!selectedNode) return
    if (!inboundsLoaded) {
      notify(inboundsErr || '节点列表还没加载完成，请先刷新重试', 'err')
      return
    }
    const targetNodeId = selectedNode.id
    const targetIds = [...selectedIds]
    const engine = selectedEngine
    const extreme = brutalExtreme
    const inboundsSnapshot = [...nodeInbounds]

    // TCP Brutal 首次开启/保存必须确认服务器带宽上限（设置过一次后无需二次设置）
    let confirmedRate: number | undefined
    if (engine === 'brutal') {
      const turningOffOnly = tcpInbounds.length > 0 && targetIds.length === 0 && !needInstall && !editingRate
      if (!turningOffOnly) {
        if (!rateState.configured || editingRate) {
          if (parsedRate === null) {
            notify('请先填写这台服务器的带宽上限（10~20000 Mbps），或先在「服务器调优」测速后一键采用', 'err')
            return
          }
          confirmedRate = parsedRate
        } else {
          confirmedRate = rateState.configuredMbps
        }
      }
    } else if (parsedRate !== null && (rateState.configured || editingRate)) {
      confirmedRate = parsedRate
    }

    setBusy('apply')
    try {
      if (needInstall) {
        const action = engine === 'skyline' ? 'skyline_install' : 'brutal_install'
        const payload =
          engine === 'skyline'
            ? {
                preset: brutalStatus?.config?.skyline_preset || 'aggressive',
                redundancy: brutalStatus?.config?.skyline_redundancy ?? true,
              }
            : { profile: extreme ? 'extreme' : 'standard' }
        const st: BrutalInstallTask = await sendCmd(targetNodeId, action, payload)
        if (!mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        if (st.status === 'done') {
          await applySelectionToBackend(targetNodeId, targetIds, engine, extreme, confirmedRate, inboundsSnapshot)
          notify('加速配置已保存，正在同步到服务器')
          await refresh(targetNodeId)
          onUpdated()
          return
        }
        if (st.status === 'running' && st.task_id) {
          localIntentRef.current = {
            nodeId: targetNodeId,
            taskId: st.task_id,
            targetIds,
            engine,
            extreme,
            totalRateMbps: confirmedRate,
            inbounds: inboundsSnapshot,
            consumed: false,
          }
        } else {
          localIntentRef.current = null
        }
        setBrutalTask(st)
        notify(
          engine === 'skyline'
            ? isArmHost
              ? '正在后台编译安装 Skyline Speeder（ARM 机器约需 3~8 分钟），完成后会自动保存配置...'
              : '正在后台安装 Skyline Speeder，完成后会自动保存配置...'
            : '正在后台安装 TCP Brutal 引擎（约 15~45 秒），完成后会自动保存配置...',
        )
        return
      }

      await applySelectionToBackend(targetNodeId, targetIds, engine, extreme, confirmedRate, inboundsSnapshot)
      if (tcpInbounds.length === 0) {
        notify(`已保存「${selectedNode.name}」的本机加速设置，后续新建 TCP 节点即可直接开启`)
      } else if (targetIds.length > 0) {
        notify(`已为「${selectedNode.name}」的 ${targetIds.length} 个 TCP 节点开启加速`)
      } else {
        notify(`已关闭「${selectedNode.name}」所有 TCP 节点的加速`)
      }
      await refresh(targetNodeId)
      onUpdated()
    } catch (err: any) {
      localIntentRef.current = null
      notify('保存加速配置失败：' + err.message, 'err')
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
            rate_configured: rateState.configured,
            total_rate_mbps: rateState.configured ? rateState.configuredMbps : 0,
            cwnd_gain: brutalStatus?.config?.cwnd_gain || 20,
          },
          toggle_all_tcp: false,
        }),
      })
      notify(`已关闭「${selectedNode.name}」所有节点的加速`)
      await refresh(selectedNode.id)
      onUpdated()
    } catch (err: any) {
      notify('关闭失败：' + err.message, 'err')
    } finally {
      setBusy('')
    }
  }

  const primaryActionLabel = useMemo(() => {
    if (isInstalling) return `安装引擎中 (${brutalTask?.progress_pct || 0}%)...`
    if (selectedEngine === 'skyline') {
      if (!brutalStatus?.skyline_active) {
        return selectedIds.length > 0
          ? `一键安装 Skyline 并加速 ${selectedIds.length} 个节点`
          : '一键安装 Skyline 引擎'
      }
      if (tcpInbounds.length === 0) return '保存本机默认使用 Skyline'
      if (selectedIds.length > 0) return `一键开启 Skyline 加速 (${selectedIds.length}/${tcpInbounds.length})`
      return activeBrutalIds.length > 0 ? '关闭本机全部节点加速' : '请先勾选要加速的节点'
    }
    if (!brutalStatus?.brutal_loaded) {
      return selectedIds.length > 0
        ? `一键安装并加速 ${selectedIds.length} 个节点`
        : '一键预装 TCP Brutal 引擎'
    }
    if (needProfileSwitch) {
      return tcpInbounds.length === 0
        ? `切换为${brutalExtreme ? '激进版' : '稳妥版'}并重装`
        : `切换为${brutalExtreme ? '激进版' : '稳妥版'}并应用`
    }
    if (tcpInbounds.length === 0) {
      return !rateState.configured || editingRate ? '保存本机带宽与加速设置' : '保存本机默认加速配置'
    }
    if (selectedIds.length > 0) return `一键开启节点加速 (${selectedIds.length}/${tcpInbounds.length})`
    return activeBrutalIds.length > 0 ? '关闭本机全部节点加速' : '请先勾选要加速的节点'
  }, [
    isInstalling,
    brutalTask?.progress_pct,
    selectedEngine,
    brutalStatus?.skyline_active,
    brutalStatus?.brutal_loaded,
    needProfileSwitch,
    brutalExtreme,
    tcpInbounds.length,
    selectedIds.length,
    activeBrutalIds.length,
    rateState.configured,
    editingRate,
  ])

  const noActionNeeded =
    !isInstalling &&
    !needInstall &&
    tcpInbounds.length > 0 &&
    selectedIds.length === 0 &&
    activeBrutalIds.length === 0 &&
    rateState.configured &&
    !editingRate

  const coreContent = selectedNode && selectedNode.online && (
    <div className="space-y-4">
      {/* Node Picker Card */}
      <div className={embedded ? 'p-4 rounded-2xl m-subtle border m-border space-y-3' : 'm-card p-5 space-y-3.5'}>
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <Network className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
            <span className="text-sm font-bold">
              {embedded ? `选择本机要加速的 TCP 节点（${selectedNode.name}）` : '第二步：勾选要加速的 TCP 节点'}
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
            这台服务器目前还没有 TCP 节点（VLESS / AnyTLS / Trojan / VMess / SS 等）。你可以先在下方装好加速引擎、设好本机带宽，以后新建 TCP 节点时在「节点管理」点一下就能秒开。
          </div>
        ) : (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
            {tcpInbounds.map((inb) => {
              const checked = !unsupported && selectedIds.includes(inb.ID)
              const liveOn = Boolean(inb.tcpBrutal?.enabled) && anyEngineLoaded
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
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">不可用</span>
                    ) : liveOn ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-rose-pill font-semibold shrink-0">加速中</span>
                    ) : checked ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-teal-pill font-semibold shrink-0">待开启</span>
                    ) : (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">未开启</span>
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
            已自动跳过 {hy2Count} 个 Hysteria2 节点（它本身就自带高速抗丢包协议，不用套 TCP 加速）。
          </div>
        )}
      </div>

      {/* Unsupported Notice OR Engine + Rate + Apply */}
      {unsupported ? (
        <div className={embedded ? 'space-y-3' : 'm-card p-5 space-y-3'}>
          <div className="p-4 rounded-2xl m-rose-pill text-xs flex items-start gap-2.5">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <div className="space-y-1">
              <div className="font-bold">这台服务器暂不支持安装内核加速</div>
              <div>{brutalStatus?.brutal_unsupported_reason || '需要独立内核的 Linux VPS（非容器）且内核版本 ≥ 5.10。'}</div>
            </div>
          </div>
          <div className="pt-2 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
            <span className="m-muted">可先用「服务器调优 (BBR)」优化，或换用支持自定义内核的服务器。</span>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              专业面板（查看详情）
            </button>
          </div>
        </div>
      ) : (
        <div className={embedded ? 'space-y-3.5' : 'm-card p-5 space-y-4'}>
          {!embedded && (
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <Sparkles className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span className="text-sm font-bold">第三步：选加速方式与本机带宽</span>
              </div>
              <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${engineLoaded ? 'm-teal-pill' : 'm-rose-pill'}`}>
                {selectedEngine === 'skyline'
                  ? brutalStatus?.skyline_active
                    ? 'Skyline 已就绪'
                    : '首次使用将自动安装 Skyline'
                  : brutalStatus?.brutal_loaded
                    ? `TCP Brutal 已就绪（${brutalStatus.brutal_profile === 'extreme' ? '激进版' : '稳妥版'}）`
                    : '首次使用将自动安装 TCP Brutal'}
              </span>
            </div>
          )}

          {/* Engine Choice when Skyline is unlocked */}
          {skylineAvailable && (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <button
                type="button"
                disabled={isInstalling || !!busy}
                onClick={() => setSelectedEngine('brutal')}
                className={`p-3.5 rounded-2xl text-left transition border cursor-pointer space-y-1.5 ${
                  selectedEngine === 'brutal' ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile hover:opacity-90'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-bold flex items-center gap-1.5">
                    <Flame className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
                    TCP Brutal（主力推荐 · 拉满网速）
                  </span>
                  <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${brutalStatus?.brutal_loaded ? 'm-teal-pill' : 'm-subtle m-muted'}`}>
                    {brutalStatus?.brutal_loaded ? '已装好' : '待安装'}
                  </span>
                </div>
                <p className="text-[11px] m-muted leading-relaxed m-0">
                  按你填的带宽上限稳稳发包，晚高峰丢包也不减速，看 4K / 大下载吞吐最狠，多人共用会自动分带宽。
                </p>
              </button>

              <button
                type="button"
                disabled={isInstalling || !!busy}
                onClick={() => setSelectedEngine('skyline')}
                className={`p-3.5 rounded-2xl text-left transition border cursor-pointer space-y-1.5 ${
                  selectedEngine === 'skyline' ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile hover:opacity-90'
                }`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-bold flex items-center gap-1.5">
                    <Sparkles className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                    Skyline Speeder（免填速率 · 秒开网页）
                  </span>
                  <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${brutalStatus?.skyline_active ? 'm-teal-pill' : 'm-subtle m-muted'}`}>
                    {brutalStatus?.skyline_active ? '已装好' : '高内核可用'}
                  </span>
                </div>
                <p className="text-[11px] m-muted leading-relaxed m-0">
                  不用填带宽自己探测线路，打开网页/视频开头会双发抢跑更跟手。
                  {isArmHost ? '（当前 ARM 机器首次需现场编译 3~8 分钟，失败会自动清理残留）' : ''}
                </p>
              </button>
            </div>
          )}

          {/* Brutal Rate Setup (First-time setup OR compact configured summary) */}
          {selectedEngine === 'brutal' && (
            <div
              className={`p-4 rounded-2xl border space-y-2.5 ${
                !rateState.configured ? 'm-subtle border-[var(--m-rose)]' : 'tcpfit-metric-tile m-border'
              }`}
            >
              {rateState.configured && !editingRate ? (
                <div className="flex items-center justify-between gap-3 flex-wrap">
                  <div className="flex items-center gap-2 min-w-0">
                    <Gauge className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
                    <div className="text-xs">
                      <span className="font-bold">本机带宽上限已设：{rateState.configuredMbps} Mbps</span>
                      <span className="m-muted ml-2">本机所有节点自动共用，无需二次设置</span>
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    {rateState.suggestedMbps >= 10 && rateState.suggestedMbps !== rateState.configuredMbps && (
                      <button
                        type="button"
                        disabled={isInstalling || !!busy}
                        onClick={() => {
                          setRateInput(String(rateState.suggestedMbps))
                          setEditingRate(true)
                        }}
                        className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-semibold cursor-pointer"
                      >
                        改用测速值 ({rateState.suggestedMbps} Mbps)
                      </button>
                    )}
                    <button
                      type="button"
                      disabled={isInstalling || !!busy}
                      onClick={() => {
                        setRateInput(String(rateState.configuredMbps))
                        setEditingRate(true)
                      }}
                      className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-medium cursor-pointer"
                    >
                      修改
                    </button>
                  </div>
                </div>
              ) : (
                <div className="space-y-2.5">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2">
                      <Gauge className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                      <span className="text-xs font-bold">
                        {rateState.configured
                          ? `修改「${selectedNode.name}」的带宽上限（Mbps）`
                          : rateState.suggestedMbps >= 10
                            ? `首次确认「${selectedNode.name}」带宽上限（已自动带出测速值）`
                            : `首次使用请填写「${selectedNode.name}」的带宽上限（Mbps）`}
                      </span>
                    </div>
                    {rateState.configured && (
                      <button
                        type="button"
                        onClick={() => {
                          setRateInput(String(rateState.configuredMbps))
                          setEditingRate(false)
                        }}
                        className="text-[11px] m-muted hover:underline cursor-pointer"
                      >
                        取消修改
                      </button>
                    )}
                  </div>

                  <p className="text-[11px] m-muted leading-relaxed m-0">
                    每台服务器的真实带宽都不一样。TCP Brutal 需要知道这台机器最多能跑多少（填好一次后本机节点以后自动共用，不用反复设置）。
                    {rateState.suggestedMbps >= 10
                      ? ` 这台机器测过速，实测为 ${rateState.suggestedMbps} Mbps，可直接采用或按需微调。`
                      : ' 不确定这台机器有多大带宽？可先点「服务器调优」测一次速，测完这里会自动带出实测速度。'}
                  </p>

                  <div className="flex items-center gap-2 flex-wrap">
                    <div className="relative flex-1 min-w-[160px] max-w-[240px]">
                      <input
                        type="number"
                        min={10}
                        max={20000}
                        step={10}
                        value={rateInput}
                        disabled={isInstalling || !!busy}
                        onChange={(e) => setRateInput(e.target.value)}
                        placeholder="请输入带宽，如 500"
                        className="w-full px-3 py-2 pr-14 rounded-xl text-xs font-mono m-input"
                      />
                      <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] m-muted">Mbps</span>
                    </div>

                    {rateState.suggestedMbps >= 10 && (
                      <button
                        type="button"
                        disabled={isInstalling || !!busy}
                        onClick={() => setRateInput(String(rateState.suggestedMbps))}
                        className="px-3 py-2 rounded-xl m-teal-pill text-[11px] font-bold cursor-pointer"
                      >
                        采用测速值 {rateState.suggestedMbps} Mbps
                      </button>
                    )}
                  </div>

                  <div className="flex items-center gap-1.5 flex-wrap text-[11px]">
                    <span className="m-muted">常见带宽：</span>
                    {QUICK_RATE_PRESETS.map((preset) => (
                      <button
                        key={preset}
                        type="button"
                        disabled={isInstalling || !!busy}
                        onClick={() => setRateInput(String(preset))}
                        className={`px-2 py-0.5 rounded-lg border text-[11px] font-mono cursor-pointer transition ${
                          parsedRate === preset ? 'm-cocoa border-transparent font-bold' : 'tcpfit-tab-btn m-border'
                        }`}
                      >
                        {preset >= 1000 ? `${preset / 1000}G` : `${preset}M`}
                      </button>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}

          {/* Brutal Strength Cards OR Skyline Plain Note */}
          {selectedEngine === 'brutal' ? (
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
                    <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-teal-pill font-semibold">日常首选</span>
                  </div>
                  <div>
                    <div className="text-sm font-bold flex items-center gap-1.5">
                      <span>稳妥版（推荐）</span>
                      {!brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                    </div>
                    <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                      晚高峰丢包也能稳住网速，看高清视频、下大文件都好用；多人共用自动分带宽，线路真堵死会自动收力防断网。
                    </p>
                  </div>
                </div>
                <div className="flex flex-wrap gap-1.5 text-[10px]">
                  <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">多人公平分流</span>
                  <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">堵死自动保护</span>
                  <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">订阅零改动</span>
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
                    <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-rose-pill font-semibold">专治烂线</span>
                  </div>
                  <div>
                    <div className="text-sm font-bold flex items-center gap-1.5">
                      <span>激进版（高丢包专用）</span>
                      {brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                    </div>
                    <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                      发包更猛、更强硬地抢占通道，适合晚高峰丢包很严重的超售线路；普通线路选左侧「稳妥版」就够了。
                    </p>
                  </div>
                </div>
                <div className="flex flex-wrap gap-1.5 text-[10px]">
                  <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">高丢包强硬补发</span>
                  <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">仍带防断网保护</span>
                </div>
              </button>
            </div>
          ) : (
            <div className="p-4 rounded-2xl tcpfit-metric-tile border m-border text-xs leading-relaxed space-y-1.5">
              <div className="font-bold">Skyline Speeder 怎么工作的？（大白话）</div>
              <p className="m-muted m-0">
                它不用你手填服务器带宽，会自动探测当前线路能跑多快；而且每次点开网页或刷视频开头时，会自动连发两份首包抢跑，打开速度更跟手。
                {isArmHost
                  ? ' 注意：这台服务器是 ARM 芯片，官方暂无现成安装包，首次安装会在本机编译源码（约 3~8 分钟）；如果中途失败会自动清理残留。'
                  : ''}
              </p>
            </div>
          )}

          {/* Live Install Task Progress */}
          {brutalTask && brutalTask.status === 'running' && (
            <div className="p-3.5 rounded-2xl tcpfit-metric-tile space-y-2">
              <div className="flex items-center justify-between text-xs">
                <span className="font-bold inline-flex items-center gap-2">
                  <Loader2 className="w-3.5 h-3.5 animate-spin" style={{ color: 'var(--m-rose)' }} />
                  {brutalTask.stage || '正在后台安装加速引擎...'}
                </span>
                <span className="font-mono text-[11px] m-muted">{brutalTask.progress_pct || 0}%</span>
              </div>
              <div className="h-2 rounded-full overflow-hidden m-subtle">
                <div
                  className="h-full transition-all duration-300"
                  style={{ width: `${Math.max(5, brutalTask.progress_pct || 0)}%`, background: 'var(--m-rose)' }}
                />
              </div>
              {brutalTask.logs && brutalTask.logs.length > 0 && (
                <div className="text-[10.5px] font-mono m-muted truncate">
                  {brutalTask.logs[brutalTask.logs.length - 1]}
                </div>
              )}
            </div>
          )}

          {/* Last Install Error Box */}
          {brutalTask && brutalTask.status === 'error' && (
            <div className="p-3.5 rounded-2xl m-rose-pill text-xs space-y-1.5">
              <div className="font-bold flex items-center gap-1.5">
                <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
                <span>上次安装未成功（系统已自动清理残留）</span>
              </div>
              <div className="text-[11px] break-all opacity-90">{brutalTask.error || '请打开专业面板查看完整日志'}</div>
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
                {busy === 'off' ? '关闭中...' : '全部关闭加速'}
              </button>
            )}
            <button
              type="button"
              data-drool-brutal-apply="true"
              disabled={!!busy || isInstalling || !inboundsLoaded || noActionNeeded}
              onClick={handleApply}
              className="px-5 py-2 rounded-xl m-cocoa text-xs font-bold inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
            >
              {busy === 'apply' || isInstalling ? (
                <Loader2 className="w-3.5 h-3.5 animate-spin" />
              ) : (
                <Flame className="w-3.5 h-3.5" />
              )}
              {primaryActionLabel}
            </button>
          </div>

          {/* Safety Footer + Pro Workbench Link */}
          <div className="pt-3 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
            <div className="flex items-center gap-2 m-muted">
              <ShieldCheck className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <span>只给勾选的 TCP 节点加速，手机/电脑订阅不用重新导入，随时可以关掉。</span>
            </div>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              专业面板（详细设置）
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
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">这台服务器目前离线，暂时无法设置节点加速。</div>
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
            <span className="text-sm font-bold">第一步：选择要加速的服务器</span>
          </div>
          {selectedNode && brutalStatus && (
            <span
              className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${
                anyEngineLoaded && activeBrutalIds.length > 0
                  ? 'm-teal-pill'
                  : unsupported
                    ? 'm-subtle m-muted'
                    : 'm-rose-pill'
              }`}
            >
              {unsupported
                ? '环境暂不支持'
                : anyEngineLoaded
                  ? activeBrutalIds.length > 0
                    ? `加速中 · ${activeBrutalIds.length}/${tcpInbounds.length} 个节点`
                    : `引擎已就绪 · 0/${tcpInbounds.length} 个节点开启`
                  : `尚未安装引擎 · 共 ${tcpInbounds.length} 个 TCP 节点`}
            </span>
          )}
        </div>

        {proxyNodes.length === 0 ? (
          <div className="p-4 rounded-xl m-subtle text-xs flex flex-wrap items-center justify-between gap-3">
            <span className="m-muted">还没有在线服务器，可一键启用本机节点或先接入一台 VPS。</span>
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
