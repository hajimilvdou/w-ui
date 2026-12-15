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
import {
  BrutalHostStatus,
  BrutalInboundItem,
  BrutalInstallTask,
  NodeBrutalConfig,
  NodeSummary,
  ToastFn,
} from '../../types'
import {
  brutalRuntimeNotes,
  invalidPortRateMessage,
  buildBrutalOverrides,
  claimBrutalAutoApply,
  createLatestRequestGuard,
  filterBrutalEligibleNodes,
  isTCPProtocol,
  MIN_BRUTAL_RATE_MBPS,
  parseMasterBrutalConfig,
  parseRateMbpsInput,
  pollBrutalTask,
  resolveServerRateState,
  type BrutalAtomicStateResponse,
  type BrutalAutoApplyIntent,
} from './brutalTask'

const QUICK_RATE_PRESETS = [50, 100, 200, 500, 1000]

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
  // M04/C06: 纯监控节点不具备代理转发能力，绝不回退纳入加速列表（含 fixedNode 入口）
  const proxyNodes = useMemo(() => filterBrutalEligibleNodes(nodes), [nodes])
  const eligibleFixedNode = fixedNode && !fixedNode.monitor_only ? fixedNode : null

  const selectedNode =
    eligibleFixedNode ||
    (fixedNode ? null : proxyNodes.find((n) => n.id === selectedNodeId) || proxyNodes.find((n) => n.online) || proxyNodes[0] || null)

  const [loading, setLoading] = useState(false)
  const [busy, setBusy] = useState('')
  const [brutalStatus, setBrutalStatus] = useState<BrutalHostStatus | null>(null)
  const [detectErr, setDetectErr] = useState('')
  const [masterCfg, setMasterCfg] = useState<NodeBrutalConfig | null>(() =>
    parseMasterBrutalConfig(selectedNode?.brutal_config_json),
  )
  const [masterVersion, setMasterVersion] = useState<number>(selectedNode?.config_version || 0)
  const [appliedVersion, setAppliedVersion] = useState<number>(selectedNode?.applied_config_version || 0)
  const [brutalTask, setBrutalTask] = useState<BrutalInstallTask | null>(null)
  const [brutalExtreme, setBrutalExtreme] = useState(false)
  const [firstPacketBoost, setFirstPacketBoost] = useState(false)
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
  const masterCfgRef = useRef<NodeBrutalConfig | null>(masterCfg)
  const masterVersionRef = useRef<number>(masterVersion)
  activeNodeIdRef.current = selectedNode?.id ?? null
  statusRef.current = brutalStatus
  masterCfgRef.current = masterCfg
  masterVersionRef.current = masterVersion

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      refreshGuardRef.current.cancel()
    }
  }, [])

  const tcpInbounds = useMemo(() => nodeInbounds.filter((inb) => isTCPProtocol(inb.Protocol)), [nodeInbounds])
  const enabledTcpInbounds = useMemo(() => tcpInbounds.filter((inb) => inb.Enabled), [tcpInbounds])
  const hy2Count = useMemo(() => nodeInbounds.length - tcpInbounds.length, [nodeInbounds, tcpInbounds])
  const rateState = useMemo(() => resolveServerRateState(brutalStatus, masterCfg), [brutalStatus, masterCfg])
  const parsedRate = useMemo(() => parseRateMbpsInput(rateInput), [rateInput])

  // C06: 仅将已启用 (Enabled) 且勾选加速的 TCP 入站计为有效“加速中”
  const activeBrutalIds = useMemo(
    () => enabledTcpInbounds.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).map((inb) => inb.ID),
    [enabledTcpInbounds],
  )
  const markedBrutalCount = useMemo(
    () => tcpInbounds.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).length,
    [tcpInbounds],
  )
  const effectiveDesiredCfg = masterCfg || brutalStatus?.config || null
  const isLegacyAgent = Boolean(brutalStatus && typeof brutalStatus.first_packet_supported !== 'boolean')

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
    setDetectErr('')
    try {
      // B08: 单读事务拉取配置、版本与入站快照，杜绝跨请求拼装旧入站 + 新版本
      const [bstRes, stateRes] = await Promise.allSettled([
        sendCmd(nid, 'brutal_detect', {}, signal) as Promise<BrutalHostStatus | null>,
        apiFetch<BrutalAtomicStateResponse>(`./api/nodes/${nid}/brutal/state`, { signal }),
      ])
      if (!mountedRef.current || !refreshGuardRef.current.isCurrent(reqId) || activeNodeIdRef.current !== nid) return

      const atomicState = stateRes.status === 'fulfilled' ? stateRes.value : null
      const nextMasterCfg = atomicState
        ? parseMasterBrutalConfig(atomicState.brutal_config_json) || atomicState.config || null
        : parseMasterBrutalConfig(selectedNode?.brutal_config_json)
      const nextMasterVer = atomicState ? Number(atomicState.config_version || 0) : Number(selectedNode?.config_version || 0)
      const nextAppliedVer = atomicState
        ? Number(atomicState.applied_config_version || 0)
        : Number(selectedNode?.applied_config_version || 0)
      setMasterCfg(nextMasterCfg)
      setMasterVersion(nextMasterVer)
      setAppliedVersion(nextAppliedVer)

      const bst = bstRes.status === 'fulfilled' ? bstRes.value : null
      setBrutalStatus(bst)
      if (bstRes.status === 'rejected') {
        setDetectErr((bstRes.reason as any)?.message || '读取主机加速引擎状态失败，请点击重试')
      } else {
        setDetectErr('')
      }
      if (bst?.active_task && bst.active_task.status !== 'idle') {
        setBrutalTask(bst.active_task)
      } else {
        setBrutalTask(null)
      }
      const desiredCfg = nextMasterCfg || bst?.config || null
      setBrutalExtreme(bst ? bst.brutal_profile === 'extreme' : desiredCfg?.kernel_profile === 'extreme')
      setFirstPacketBoost(Boolean(desiredCfg?.first_packet_redundancy))
      const nextRate = resolveServerRateState(bst, nextMasterCfg)
      setRateInput(nextRate.initialInput)
      setEditingRate(false)

      if (stateRes.status === 'fulfilled') {
        const mine = Array.isArray(atomicState?.inbounds) ? atomicState!.inbounds : []
        setNodeInbounds(mine)
        setInboundsLoaded(true)
        setInboundsErr('')
        const tcpMine = mine.filter((inb) => isTCPProtocol(inb.Protocol))
        const enabledMine = tcpMine.filter((inb) => inb.Enabled)
        const currentlyOn = tcpMine.filter((inb) => Boolean(inb.tcpBrutal?.enabled)).map((inb) => inb.ID)
        setSelectedIds(currentlyOn.length > 0 ? currentlyOn : enabledMine.map((inb) => inb.ID))
      } else {
        setInboundsLoaded(false)
        setInboundsErr((stateRes.reason as any)?.message || '读取节点加速状态与入站列表失败，请点击重试')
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
    setDetectErr('')
    setInboundsLoaded(false)
    setEditingRate(false)
    setMasterCfg(parseMasterBrutalConfig(selectedNode?.brutal_config_json))
    setMasterVersion(selectedNode?.config_version || 0)
    setAppliedVersion(selectedNode?.applied_config_version || 0)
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
    extreme: boolean,
    firstPktRedundancy: boolean,
    confirmedRateMbps: number | undefined,
    inboundsSnapshot: BrutalInboundItem[],
    expectedVersion?: number,
  ) => {
    const latestStatus = statusRef.current
    const latestMaster = masterCfgRef.current
    // C01: 主机状态与主控配置都缺失时严禁整份覆盖，避免清空已有 custom_ports 或单人限速
    if (!latestStatus && !latestMaster) {
      throw new Error('主机配置尚未加载完成，请点击重试后再保存，避免覆盖已有设置')
    }
    const baseCfg = latestMaster || latestStatus?.config || ({} as Partial<NodeBrutalConfig>)
    const latestRate = resolveServerRateState(latestStatus, latestMaster)
    const hasValidRate = typeof confirmedRateMbps === 'number' && confirmedRateMbps >= MIN_BRUTAL_RATE_MBPS
    const nextRateConfigured = hasValidRate || latestRate.configured
    const nextRateMbps = hasValidRate
      ? confirmedRateMbps
      : latestRate.configured
        ? latestRate.configuredMbps
        : 0

    // C01: 保留原有自定义增益，仅在切换稳妥/激进档位或尚未配置增益时采用档位推荐值
    const prevExtreme = (latestStatus?.brutal_profile || baseCfg.kernel_profile) === 'extreme'
    const nextCwndGain =
      extreme !== prevExtreme || !baseCfg.cwnd_gain
        ? (extreme ? 25 : 20)
        : baseCfg.cwnd_gain

    const tcpSnapshot = inboundsSnapshot.filter((inb) => isTCPProtocol(inb.Protocol))
    const inboundOverrides = buildBrutalOverrides(inboundsSnapshot, targetIds)
    const frozenVersion = expectedVersion ?? (masterVersionRef.current || undefined)
    const resp = await apiFetch(`./api/nodes/${nid}/brutal/config`, {
      method: 'POST',
      body: JSON.stringify({
        expected_config_version: frozenVersion,
        config: {
          ...baseCfg,
          enabled: targetIds.length > 0 || (baseCfg.custom_ports?.length || 0) > 0,
          default_engine: 'brutal',
          strategy: baseCfg.strategy === 'global_pool' ? 'global_pool' : 'smart_auto',
          auto_protect: baseCfg.auto_protect ?? true,
          rate_configured: nextRateConfigured,
          total_rate_mbps: nextRateConfigured ? nextRateMbps : 0,
          cwnd_gain: nextCwndGain,
          overbook_pct: baseCfg.overbook_pct || 112,
          kernel_profile: extreme ? 'extreme' : 'standard',
          first_packet_redundancy: firstPktRedundancy,
          custom_ports: Array.isArray(baseCfg.custom_ports) ? baseCfg.custom_ports : [],
        },
        ...(tcpSnapshot.length > 0 ? { inbound_overrides: inboundOverrides } : {}),
      }),
    })
    if (mountedRef.current && activeNodeIdRef.current === nid) {
      if (resp?.config) setMasterCfg(resp.config)
      if (typeof resp?.config_version === 'number') setMasterVersion(resp.config_version)
    }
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
            if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
              await refresh(targetNodeId)
              if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
            }
          }
          return
        }
        if (!finished) return
        // C05: setBrutalTask(done/error) 会立刻触发本 effect 清理并把 active 置为 false，
        // 后续异步收尾必须以 mountedRef + activeNodeIdRef 为准，避免跳过自动保存与刷新。
        if (next.status === 'done') {
          const intent = claimBrutalAutoApply(localIntentRef.current, targetNodeId, next.task_id)
          if (intent) {
            localIntentRef.current = null
            setBusy('apply')
            try {
              await applySelectionToBackend(
                intent.nodeId,
                intent.targetIds,
                intent.extreme,
                Boolean(intent.firstPacketRedundancy),
                intent.totalRateMbps,
                intent.inbounds,
                intent.expectedConfigVersion,
              )
              if (mountedRef.current) {
                notify(
                  intent.targetIds.length > 0
                    ? `S13 加速引擎已装好，已为 ${intent.targetIds.length} 个 TCP 节点提交加速配置（正在同步）`
                    : 'S13 加速引擎已装好，本机配置已保存（建好 TCP 节点即可一键开启）',
                )
              }
            } catch (err: any) {
              if (mountedRef.current) {
                notify('加速引擎已装好，但保存配置失败：' + (err?.message || '请重试'), 'err')
              }
            } finally {
              if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
                setBusy('')
              }
            }
          } else {
            notify('加速引擎后台任务已完成')
          }
        } else if (next.status === 'error') {
          localIntentRef.current = null
          notify('安装失败：' + (next.error || '请查看下方日志'), 'err')
        }
        if (!mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        await refresh(targetNodeId)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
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

  const engineLoaded = Boolean(brutalStatus?.brutal_loaded && brutalStatus?.brutal_v2 !== false)
  const isInstalling = brutalTask?.status === 'running'
  const unsupported = brutalStatus?.brutal_supported === false
  const needProfileSwitch =
    engineLoaded &&
    ((brutalExtreme && brutalStatus?.brutal_profile !== 'extreme') ||
      (!brutalExtreme && brutalStatus?.brutal_profile === 'extreme'))
  const needInstall = !engineLoaded || needProfileSwitch
  const firstPktChanged = firstPacketBoost !== Boolean(effectiveDesiredCfg?.first_packet_redundancy)

  const handleApply = async () => {
    if (!selectedNode) return
    if (!inboundsLoaded) {
      notify(inboundsErr || '节点列表还没加载完成，请先刷新重试', 'err')
      return
    }
    if (!brutalStatus) {
      notify(detectErr || '主机状态尚未检测成功，请先点击重试，避免覆盖已有配置', 'err')
      return
    }
    const targetNodeId = selectedNode.id
    const targetIds = [...selectedIds]
    const extreme = brutalExtreme
    const firstPkt = !isLegacyAgent && brutalStatus.first_packet_supported !== false ? firstPacketBoost : Boolean(effectiveDesiredCfg?.first_packet_redundancy)
    const inboundsSnapshot = [...nodeInbounds]

    // 首次开启/保存必须确认服务器带宽上限（设置过一次后无需二次设置）
    let confirmedRate: number | undefined
    const turningOffOnly = tcpInbounds.length > 0 && targetIds.length === 0 && !needInstall && !editingRate && !firstPktChanged
    if (!turningOffOnly) {
      const invalid = invalidPortRateMessage(effectiveDesiredCfg, buildBrutalOverrides(inboundsSnapshot, targetIds))
      if (invalid) {
        notify(invalid + '，请在专业面板修改。', 'err')
        return
      }
      if (!rateState.configured || editingRate) {
        if (parsedRate === null) {
          notify(`请先填写这台服务器的共享 Brutal 目标带宽（${MIN_BRUTAL_RATE_MBPS}~20000 Mbps），或先在「服务器调优」测速后一键采用`, 'err')
          return
        }
        confirmedRate = parsedRate
      } else {
        confirmedRate = rateState.configuredMbps
      }
    }

    const frozenVersion = masterVersionRef.current || undefined
    setBusy('apply')
    try {
      // B08: 手动取消全部勾选后点击主按钮，仅发轻量补丁 toggle_all_tcp=false，绝不覆盖默认引擎或自定义端口
      if (turningOffOnly) {
        const resp = await apiFetch(`./api/nodes/${targetNodeId}/brutal/config`, {
          method: 'POST',
          body: JSON.stringify({
            expected_config_version: frozenVersion,
            toggle_all_tcp: false,
          }),
        })
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
          if (resp?.config) setMasterCfg(resp.config)
          if (typeof resp?.config_version === 'number') setMasterVersion(resp.config_version)
        }
        notify(`已保存关闭「${selectedNode.name}」所有订阅 TCP 节点的加速，正在同步`)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
          await refresh(targetNodeId)
          if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
        }
        return
      }

      if (needInstall) {
        const st: BrutalInstallTask = await sendCmd(targetNodeId, 'brutal_install', {
          profile: extreme ? 'extreme' : 'standard',
        })
        if (!mountedRef.current || activeNodeIdRef.current !== targetNodeId) return
        if (st.status === 'done') {
          await applySelectionToBackend(targetNodeId, targetIds, extreme, firstPkt, confirmedRate, inboundsSnapshot, frozenVersion)
          notify('加速配置已保存，正在同步到服务器')
          if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
            await refresh(targetNodeId)
            if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
          }
          return
        }
        if (st.status === 'running' && st.task_id) {
          localIntentRef.current = {
            nodeId: targetNodeId,
            taskId: st.task_id,
            expectedConfigVersion: frozenVersion,
            targetIds,
            engine: 'brutal',
            extreme,
            firstPacketRedundancy: firstPkt,
            totalRateMbps: confirmedRate,
            inbounds: inboundsSnapshot,
            consumed: false,
          }
        } else {
          localIntentRef.current = null
        }
        setBrutalTask(st)
        notify('正在后台安装 S13 自适应 TCP Brutal v2 引擎（约 15~45 秒），完成后会自动保存配置...')
        return
      }

      await applySelectionToBackend(targetNodeId, targetIds, extreme, firstPkt, confirmedRate, inboundsSnapshot, frozenVersion)
      if (tcpInbounds.length === 0) {
        notify(`已保存「${selectedNode.name}」的本机加速设置，后续新建 TCP 节点即可直接开启`)
      } else if (targetIds.length > 0) {
        notify(
          `已保存「${selectedNode.name}」的 ${targetIds.length} 个 TCP 节点加速配置，正在同步到节点${firstPkt ? '（已勾选首包双发）' : ''}`,
        )
      } else {
        notify(`已保存关闭「${selectedNode.name}」所有 TCP 节点的加速，正在同步`)
      }
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        await refresh(targetNodeId)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
      }
    } catch (err: any) {
      localIntentRef.current = null
      notify('保存加速配置失败：' + err.message, 'err')
    } finally {
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        setBusy('')
      }
    }
  }

  // C01: 全部关闭仅提交轻量补丁（toggle_all_tcp=false + first_packet_redundancy=false），
  // 绝不发送整份 config，确保即使主机检测失败也不会误删 custom_ports 或已有速率/引擎设置！
  const handleDisableAll = async () => {
    if (!selectedNode) return
    const targetNodeId = selectedNode.id
    setBusy('off')
    try {
      const resp = await apiFetch(`./api/nodes/${targetNodeId}/brutal/config`, {
        method: 'POST',
        body: JSON.stringify({
          expected_config_version: masterVersionRef.current || undefined,
          toggle_all_tcp: false,
          first_packet_redundancy: false,
        }),
      })
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        if (resp?.config) setMasterCfg(resp.config)
        if (typeof resp?.config_version === 'number') setMasterVersion(resp.config_version)
      }
      notify(`已保存关闭「${selectedNode.name}」所有订阅节点的加速与内置首包双发，正在同步`)
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        await refresh(targetNodeId)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
      }
    } catch (err: any) {
      notify('关闭失败：' + err.message, 'err')
    } finally {
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        setBusy('')
      }
    }
  }

  const primaryActionLabel = useMemo(() => {
    if (isInstalling) return `安装引擎中 (${brutalTask?.progress_pct || 0}%)...`
    if (!engineLoaded) {
      return selectedIds.length > 0
        ? `一键安装并加速 ${selectedIds.length} 个节点`
        : '一键预装 S13 加速引擎'
    }
    if (needProfileSwitch) {
      return tcpInbounds.length === 0
        ? `切换为${brutalExtreme ? '激进版' : '稳妥版'}并重装`
        : `切换为${brutalExtreme ? '激进版' : '稳妥版'}并应用`
    }
    if (tcpInbounds.length === 0) {
      return !rateState.configured || editingRate || firstPktChanged ? '保存本机带宽与加速设置' : '保存本机默认加速配置'
    }
    if (selectedIds.length > 0) return `一键应用节点加速 (${selectedIds.length}/${tcpInbounds.length})`
    return activeBrutalIds.length > 0 ? '关闭本机全部节点加速' : '请先勾选要加速的节点'
  }, [
    isInstalling,
    brutalTask?.progress_pct,
    engineLoaded,
    needProfileSwitch,
    brutalExtreme,
    tcpInbounds.length,
    selectedIds.length,
    activeBrutalIds.length,
    rateState.configured,
    editingRate,
    firstPktChanged,
  ])

  const noActionNeeded =
    !isInstalling &&
    !needInstall &&
    tcpInbounds.length > 0 &&
    selectedIds.length === 0 &&
    activeBrutalIds.length === 0 &&
    rateState.configured &&
    !editingRate &&
    !firstPktChanged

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
              const liveOn = Boolean(inb.Enabled && inb.tcpBrutal?.enabled) && engineLoaded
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
                    {!inb.Enabled ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">节点已停用</span>
                    ) : unsupported ? (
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

      {/* Unsupported Notice OR Unified S13 Brutal + Rate + First-Packet Boost */}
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
                <span className="text-sm font-bold">第三步：确认本机带宽与加速力度（S13 自适应引擎）</span>
              </div>
              <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${engineLoaded ? 'm-teal-pill' : 'm-rose-pill'}`}>
                {engineLoaded
                  ? `S13 Brutal 已就绪（${brutalStatus?.brutal_profile === 'extreme' ? '激进版' : '稳妥版'}）`
                  : '首次启用将自动安装 S13 Brutal 引擎'}
              </span>
            </div>
          )}

          {detectErr && (
            <div className="p-3.5 rounded-xl m-rose-pill text-xs flex items-center justify-between gap-2">
              <span>{detectErr}</span>
              <button
                type="button"
                onClick={() => refresh(selectedNode.id)}
                className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-semibold cursor-pointer shrink-0"
              >
                重试
              </button>
            </div>
          )}

          {masterVersion > 0 && masterVersion > appliedVersion && (
            <div className="text-[11px] m-muted flex items-center gap-1.5">
              <Loader2 className="w-3 h-3 animate-spin" />
              <span>
                {appliedVersion > 0
                  ? `最新配置 v${masterVersion} 正在同步至节点（节点当前已应用 v${appliedVersion}）`
                  : `最新配置 v${masterVersion} 正在同步至节点（等待节点首次回执）`}
              </span>
            </div>
          )}

          {/* Server Rate Setup (First-time setup OR compact configured summary) */}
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
                    <span className="font-bold">共享 Brutal 目标带宽已设：{rateState.configuredMbps} Mbps</span>
                    <span className="m-muted ml-2">本机共享 Brutal 节点自动共用，无需二次设置</span>
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && rateState.suggestedMbps !== rateState.configuredMbps && (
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
                        ? `修改「${selectedNode.name}」的共享 Brutal 目标带宽（Mbps）`
                        : rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                          ? `首次确认「${selectedNode.name}」共享 Brutal 目标带宽（已自动带出测速值）`
                          : `首次使用请填写「${selectedNode.name}」的共享 Brutal 目标带宽（Mbps）`}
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
                  每台服务器的真实带宽都不一样（支持 {MIN_BRUTAL_RATE_MBPS}~20000 Mbps）。填好一次后本机共享 Brutal 节点以后都自动共用，不用反复设置。
                  {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                    ? ` 这台机器测过速，实测为 ${rateState.suggestedMbps} Mbps，可直接采用或按需微调。`
                    : ' 不确定这台机器有多大带宽？可先点「服务器调优」测一次速，测完这里会自动带出实测速度。'}
                </p>

                <div className="flex items-center gap-2 flex-wrap">
                  <div className="relative flex-1 min-w-[160px] max-w-[240px]">
                    <input
                      type="number"
                      min={MIN_BRUTAL_RATE_MBPS}
                      max={20000}
                      step={5}
                      value={rateInput}
                      disabled={isInstalling || !!busy}
                      onChange={(e) => setRateInput(e.target.value)}
                      placeholder="请输入带宽，如 500"
                      className="w-full px-3 py-2 pr-14 rounded-xl text-xs font-mono m-input"
                    />
                    <span className="absolute right-3 top-1/2 -translate-y-1/2 text-[11px] m-muted">Mbps</span>
                  </div>

                  {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS && (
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

          {/* Two Strength Cards */}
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

          {/* Built-in First-Packet Dual-Send Boost (TC eBPF, Linux >= 5.10, zero compile) */}
          <label className="p-3.5 rounded-2xl tcpfit-metric-tile border m-border flex items-start gap-3 cursor-pointer">
            <input
              type="checkbox"
              className="mt-1 shrink-0"
              disabled={isInstalling || !!busy || isLegacyAgent || brutalStatus?.first_packet_supported === false || (brutalStatus?.external_skyline_detected && !firstPacketBoost)}
              checked={firstPacketBoost}
              onChange={(e) => setFirstPacketBoost(e.target.checked)}
            />
            <div className="space-y-1 min-w-0 flex-1">
              <div className="flex items-center gap-2 flex-wrap">
                <span className="text-xs font-bold">叠加「首包双发秒开」（可选 · 内置预算受控 TC eBPF）</span>
                {isLegacyAgent ? (
                  <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-semibold">需升级节点 Agent 支持</span>
                ) : brutalStatus?.first_packet_active ? (
                  <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${brutalStatus.first_packet_degraded ? 'm-amber-pill' : 'm-teal-pill'}`}>
                    {brutalStatus.first_packet_degraded ? '规则同步异常' : '已挂载'} · 本次已双发 {brutalStatus.first_packet_cloned_pkts || 0} 包
                  </span>
                ) : (
                  <span className="px-2 py-0.5 rounded-full text-[10px] m-subtle m-muted">{firstPacketBoost ? '已勾选，尚未挂载' : '默认关闭'}</span>
                )}
              </div>
              <p className="text-[11px] m-muted leading-relaxed m-0">
                仅对已接管端口的握手与前 16 KiB 数据尝试双发，目标间隔 10 ms。节点按共享池与独立端口合计带宽的 5% 统一分配副本预算。拥堵保护时暂停数据副本，低丢包线路建议保持关闭。从 Skyline 升级时，请先确认外部双发已停用。
              </p>
              {brutalRuntimeNotes(brutalStatus).map(note => (
                <div key={note} className="text-[11px]" style={{ color: 'var(--m-amber)' }}>{note}</div>
              ))}
              {brutalStatus?.first_packet_error && (
                <div className="text-[11px]" style={{ color: 'var(--m-rose)' }}>
                  首包双发提示（不影响 Brutal 正常运行）：{brutalStatus.first_packet_error}
                </div>
              )}
            </div>
          </label>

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
            {markedBrutalCount > 0 && (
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
              disabled={!!busy || isInstalling || !inboundsLoaded || !brutalStatus || noActionNeeded}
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
        {fixedNode?.monitor_only ? (
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">当前服务器为纯监控探针节点，不支持代理节点加速。</div>
        ) : !selectedNode || !selectedNode.online ? (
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
                engineLoaded && activeBrutalIds.length > 0
                  ? 'm-teal-pill'
                  : unsupported
                    ? 'm-subtle m-muted'
                    : 'm-rose-pill'
              }`}
            >
              {unsupported
                ? '环境暂不支持'
                : engineLoaded
                  ? activeBrutalIds.length > 0
                    ? `加速中 · ${activeBrutalIds.length}/${enabledTcpInbounds.length} 个已启用节点`
                    : `引擎已就绪 · 0/${enabledTcpInbounds.length} 个已启用节点`
                  : `尚未安装引擎 · 共 ${enabledTcpInbounds.length} 个可用 TCP 节点`}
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
                  disabled={!n.online || isInstalling || !!busy}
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
