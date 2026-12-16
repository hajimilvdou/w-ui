import { tr } from '../../../shared/language.ts'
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
    if (res?.ok === false) throw new Error(res.error || tr('执行失败', 'Action failed'))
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
        setDetectErr((bstRes.reason as any)?.message || tr('读取主机加速引擎状态失败，请点击重试', 'Couldn\'t read the server’s acceleration engine status. Retry.'))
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
        setInboundsErr((stateRes.reason as any)?.message || tr('读取节点加速状态与入站列表失败，请点击重试', 'Couldn\'t load acceleration status and inbound list. Retry.'))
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
      throw new Error(tr('主机配置尚未加载完成，请点击重试后再保存，避免覆盖已有设置', 'Server settings haven’t loaded. Retry before saving to avoid overwriting existing settings.'))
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
                    ? tr('S13 加速引擎已装好，已为 {0} 个 TCP 节点提交加速配置（正在同步）', 'S13 installed. Acceleration settings are syncing to {0} TCP nodes.', intent.targetIds.length)
                    : tr('S13 加速引擎已装好，本机配置已保存（建好 TCP 节点即可一键开启）', 'S13 installed and local settings saved. Create a TCP node to enable acceleration.'),
                )
              }
            } catch (err: any) {
              if (mountedRef.current) {
                notify(tr('加速引擎已装好，但保存配置失败：', 'Engine installed, but settings could not be saved:') + (err?.message || tr('请重试', 'Please retry')), 'err')
              }
            } finally {
              if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
                setBusy('')
              }
            }
          } else {
            notify(tr('加速引擎后台任务已完成', 'Acceleration task completed'))
          }
        } else if (next.status === 'error') {
          localIntentRef.current = null
          notify(tr('安装失败：', 'Installation failed:') + (next.error || tr('请查看下方日志', 'See the log below')), 'err')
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
      notify(inboundsErr || tr('节点列表还没加载完成，请先刷新重试', 'The node list is still loading. Refresh and try again.'), 'err')
      return
    }
    if (!brutalStatus) {
      notify(detectErr || tr('主机状态尚未检测成功，请先点击重试，避免覆盖已有配置', 'Server status unavailable. Retry before changing the configuration.'), 'err')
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
        notify(invalid + tr('，请在专业面板修改。', '. Edit it in the full panel.'), 'err')
        return
      }
      if (!rateState.configured || editingRate) {
        if (parsedRate === null) {
          notify(tr('请先填写这台服务器的共享 Brutal 目标带宽（{0}~20000 Mbps），或先在「服务器调优」测速后一键采用', 'Enter this server’s shared Brutal bandwidth target ({0}–20000 Mbps), or use the speed test result from Server tuning', MIN_BRUTAL_RATE_MBPS), 'err')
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
        notify(tr('已保存关闭「{0}」所有订阅 TCP 节点的加速，正在同步', 'Acceleration turned off for all subscription TCP nodes on “{0}”. Syncing…', selectedNode.name))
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
          notify(tr('加速配置已保存，正在同步到服务器', 'Acceleration settings saved. Syncing to server…'))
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
        notify(tr('正在后台安装 S13 自适应 TCP Brutal v2 引擎（约 15~45 秒），完成后会自动保存配置...', 'Installing S13 adaptive TCP Brutal v2 in the background (about 15–45 seconds). Settings will be saved automatically…'))
        return
      }

      await applySelectionToBackend(targetNodeId, targetIds, extreme, firstPkt, confirmedRate, inboundsSnapshot, frozenVersion)
      if (tcpInbounds.length === 0) {
        notify(tr('已保存「{0}」的本机加速设置，后续新建 TCP 节点即可直接开启', 'Settings saved for “{0}”. You can now enable acceleration for new TCP nodes.', selectedNode.name))
      } else if (targetIds.length > 0) {
        notify(
          tr('已保存「{0}」的 {1} 个 TCP 节点加速配置，正在同步到节点{2}', 'Acceleration settings saved for {1} TCP nodes on “{0}”. Syncing to nodes{2}', selectedNode.name, targetIds.length, firstPkt ? tr('（已勾选首包双发）', '(First-packet duplication selected)') : ''),
        )
      } else {
        notify(tr('已保存关闭「{0}」所有 TCP 节点的加速，正在同步', 'Acceleration turned off for all TCP nodes on “{0}”. Syncing…', selectedNode.name))
      }
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        await refresh(targetNodeId)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
      }
    } catch (err: any) {
      localIntentRef.current = null
      notify(tr('保存加速配置失败：', 'Couldn\'t save acceleration settings:') + err.message, 'err')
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
      notify(tr('已保存关闭「{0}」所有订阅节点的加速与内置首包双发，正在同步', 'Acceleration and built-in first-packet duplication turned off for all subscription nodes on “{0}”. Syncing…', selectedNode.name))
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        await refresh(targetNodeId)
        if (mountedRef.current && activeNodeIdRef.current === targetNodeId) onUpdated()
      }
    } catch (err: any) {
      notify(tr('关闭失败：', 'Could not disable:') + err.message, 'err')
    } finally {
      if (mountedRef.current && activeNodeIdRef.current === targetNodeId) {
        setBusy('')
      }
    }
  }

  const primaryActionLabel = useMemo(() => {
    if (isInstalling) return tr('安装引擎中 ({0}%)...', 'Installing engine ({0}%)…', brutalTask?.progress_pct || 0)
    if (!engineLoaded) {
      return selectedIds.length > 0
        ? tr('一键安装并加速 {0} 个节点', 'Install and accelerate {0} nodes', selectedIds.length)
        : tr('一键预装 S13 加速引擎', 'Preinstall S13')
    }
    if (needProfileSwitch) {
      return tcpInbounds.length === 0
        ? tr('切换为{0}并重装', 'Switch to {0} and reinstall', brutalExtreme ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard'))
        : tr('切换为{0}并应用', 'Switch to {0} and apply', brutalExtreme ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard'))
    }
    if (tcpInbounds.length === 0) {
      return !rateState.configured || editingRate || firstPktChanged ? tr('保存本机带宽与加速设置', 'Save server bandwidth and acceleration settings') : tr('保存本机默认加速配置', 'Save default acceleration settings')
    }
    if (selectedIds.length > 0) return tr('一键应用节点加速 ({0}/{1})', 'Apply acceleration ({0}/{1})', selectedIds.length, tcpInbounds.length)
    return activeBrutalIds.length > 0 ? tr('关闭本机全部节点加速', 'Turn off acceleration for all nodes on this server') : tr('请先勾选要加速的节点', 'Select the nodes to accelerate first')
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
              {embedded ? tr('选择本机要加速的 TCP 节点（{0}）', 'Select TCP nodes to accelerate on this server ({0})', selectedNode.name) : tr('第二步：勾选要加速的 TCP 节点', 'Step 2: Choose TCP nodes to accelerate')}
            </span>
          </div>
          <div className="flex items-center gap-2 flex-wrap">
            {loading && (
              <span className="text-xs m-muted inline-flex items-center gap-1">
                <Loader2 className="w-3.5 h-3.5 animate-spin" /> {tr('检测中...', 'Checking…')}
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
                  {tr('全选 (', 'Select all (')}{tcpInbounds.length})
                </button>
                <button
                  type="button"
                  disabled={isInstalling || !!busy}
                  onClick={() => setSelectedIds([])}
                  className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[11px] font-medium cursor-pointer"
                >
                  {tr('清空', 'Clear')}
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
              {tr('重试', 'Retry')}
            </button>
          </div>
        ) : tcpInbounds.length === 0 ? (
          <div className="p-3.5 rounded-xl m-card border m-border text-xs m-muted leading-relaxed">
            {tr('这台服务器目前还没有 TCP 节点（VLESS / AnyTLS / Trojan / VMess / SS 等）。你可以先在下方装好加速引擎、设好本机带宽，以后新建 TCP 节点时在「节点管理」点一下就能秒开。', 'No TCP nodes (VLESS, AnyTLS, Trojan, VMess, SS, etc.) on this server yet. Install the engine and set bandwidth below, then enable acceleration under Nodes when you add a TCP node.')}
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
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">{tr('节点已停用', 'Node disabled')}</span>
                    ) : unsupported ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">{tr('不可用', 'Unavailable')}</span>
                    ) : liveOn ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-rose-pill font-semibold shrink-0">{tr('加速中', 'Accelerating')}</span>
                    ) : checked ? (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-teal-pill font-semibold shrink-0">{tr('待开启', 'Not enabled yet')}</span>
                    ) : (
                      <span className="px-1.5 py-0.5 rounded-full text-[10px] m-subtle m-muted shrink-0">{tr('未开启', 'Off')}</span>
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
            {tr('已自动跳过', 'Automatically skipped')} {hy2Count} {tr('个 Hysteria2 节点（它本身就自带高速抗丢包协议，不用套 TCP 加速）。', 'Hysteria2 nodes. Their protocol handles packet loss without TCP acceleration.')}
          </div>
        )}
      </div>

      {/* Unsupported Notice OR Unified S13 Brutal + Rate + First-Packet Boost */}
      {unsupported ? (
        <div className={embedded ? 'space-y-3' : 'm-card p-5 space-y-3'}>
          <div className="p-4 rounded-2xl m-rose-pill text-xs flex items-start gap-2.5">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <div className="space-y-1">
              <div className="font-bold">{tr('这台服务器暂不支持安装内核加速', 'This server does not support kernel acceleration')}</div>
              <div>{brutalStatus?.brutal_unsupported_reason || tr('需要独立内核的 Linux VPS（非容器）且内核版本 ≥ 5.10。', 'Requires a Linux VPS with a dedicated kernel ≥ 5.10, outside a container.')}</div>
            </div>
          </div>
          <div className="pt-2 border-t m-border flex items-center justify-between gap-3 flex-wrap text-xs">
            <span className="m-muted">{tr('可先用「服务器调优 (BBR)」优化，或换用支持自定义内核的服务器。', 'Try Server tuning (BBR) first, or use a server with custom kernel support.')}</span>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              {tr('专业面板（查看详情）', 'Full panel (details)')}
            </button>
          </div>
        </div>
      ) : (
        <div className={embedded ? 'space-y-3.5' : 'm-card p-5 space-y-4'}>
          {!embedded && (
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <Sparkles className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span className="text-sm font-bold">{tr('第三步：确认本机带宽与加速力度（S13 自适应引擎）', 'Step 3: Confirm bandwidth and acceleration level (adaptive S13)')}</span>
              </div>
              <span className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${engineLoaded ? 'm-teal-pill' : 'm-rose-pill'}`}>
                {engineLoaded
                  ? tr('S13 Brutal 已就绪（{0}）', 'S13 Brutal ready ({0})', brutalStatus?.brutal_profile === 'extreme' ? tr('激进版', 'Aggressive') : tr('稳妥版', 'Standard'))
                  : tr('首次启用将自动安装 S13 Brutal 引擎', 'S13 Brutal installs automatically on first use')}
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
                {tr('重试', 'Retry')}
              </button>
            </div>
          )}

          {masterVersion > 0 && masterVersion > appliedVersion && (
            <div className="text-[11px] m-muted flex items-center gap-1.5">
              <Loader2 className="w-3 h-3 animate-spin" />
              <span>
                {appliedVersion > 0
                  ? tr('最新配置 v{0} 正在同步至节点（节点当前已应用 v{1}）', 'Syncing configuration v{0} to the node (currently on v{1})', masterVersion, appliedVersion)
                  : tr('最新配置 v{0} 正在同步至节点（等待节点首次回执）', 'Syncing configuration v{0} to the node (awaiting initial confirmation)', masterVersion)}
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
                    <span className="font-bold">{tr('共享 Brutal 目标带宽已设：', 'Shared Brutal bandwidth target:')} {rateState.configuredMbps} Mbps</span>
                    <span className="m-muted ml-2">{tr('本机共享 Brutal 节点自动共用，无需二次设置', 'All shared Brutal nodes on this server use this setting automatically')}</span>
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
                      {tr('改用测速值 (', 'Use speed test result (')}{rateState.suggestedMbps} Mbps)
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
                    {tr('修改', 'Edit')}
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
                        ? tr('修改「{0}」的共享 Brutal 目标带宽（Mbps）', 'Edit shared Brutal bandwidth target for “{0}” (Mbps)', selectedNode.name)
                        : rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                          ? tr('首次确认「{0}」共享 Brutal 目标带宽（已自动带出测速值）', 'Confirm the shared Brutal bandwidth target for “{0}” (filled from speed test)', selectedNode.name)
                          : tr('首次使用请填写「{0}」的共享 Brutal 目标带宽（Mbps）', 'Set the shared Brutal bandwidth target for “{0}” (Mbps)', selectedNode.name)}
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
                      {tr('取消修改', 'Cancel changes')}
                    </button>
                  )}
                </div>

                <p className="text-[11px] m-muted leading-relaxed m-0">
                  {tr('每台服务器的真实带宽都不一样（支持', 'Set bandwidth for this server (')} {MIN_BRUTAL_RATE_MBPS}{tr('~20000 Mbps）。填好一次后本机共享 Brutal 节点以后都自动共用，不用反复设置。', '–20000 Mbps). All shared Brutal nodes on this server use this value automatically.')}
                  {rateState.suggestedMbps >= MIN_BRUTAL_RATE_MBPS
                    ? tr(' 这台机器测过速，实测为 {0} Mbps，可直接采用或按需微调。', ' This server measured {0} Mbps. Use the result as is or adjust it.', rateState.suggestedMbps)
                    : tr(' 不确定这台机器有多大带宽？可先点「服务器调优」测一次速，测完这里会自动带出实测速度。', ' Unsure of this server’s bandwidth? Run a speed test in Server tuning to fill in the result here.')}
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
                      placeholder={tr('请输入带宽，如 500', 'Enter bandwidth, e.g. 500')}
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
                      {tr('采用测速值', 'Use measured speed')} {rateState.suggestedMbps} Mbps
                    </button>
                  )}
                </div>

                <div className="flex items-center gap-1.5 flex-wrap text-[11px]">
                  <span className="m-muted">{tr('常见带宽：', 'Common speeds:')}</span>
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
                  <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-teal-pill font-semibold">{tr('日常首选', 'Everyday use')}</span>
                </div>
                <div>
                  <div className="text-sm font-bold flex items-center gap-1.5">
                    <span>{tr('稳妥版（推荐）', 'Standard (recommended)')}</span>
                    {!brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                    {tr('晚高峰丢包也能稳住网速，看高清视频、下大文件都好用；多人共用自动分带宽，线路真堵死会自动收力防断网。', 'For HD video and large downloads during peak hours. Shares bandwidth among users and eases off during severe congestion.')}
                  </p>
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5 text-[10px]">
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('多人公平分流', 'Fair bandwidth sharing')}</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('堵死自动保护', 'Congestion protection')}</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('订阅零改动', 'No subscription changes')}</span>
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
                  <span className="px-2.5 py-0.5 rounded-full text-[10.5px] m-rose-pill font-semibold">{tr('专治烂线', 'Poor connections')}</span>
                </div>
                <div>
                  <div className="text-sm font-bold flex items-center gap-1.5">
                    <span>{tr('激进版（高丢包专用）', 'Aggressive (high loss only)')}</span>
                    {brutalExtreme && <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />}
                  </div>
                  <p className="text-xs m-muted leading-relaxed mt-1 mb-0">
                    {tr('发包更猛、更强硬地抢占通道，适合晚高峰丢包很严重的超售线路；普通线路选左侧「稳妥版」就够了。', 'Sends more aggressively on heavily oversubscribed links with severe peak-hour losses. Choose Standard for normal connections.')}
                  </p>
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5 text-[10px]">
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('高丢包强硬补发', 'More retransmissions under heavy loss')}</span>
                <span className="px-2 py-0.5 rounded-lg tcpfit-tab-btn">{tr('仍带防断网保护', 'Congestion protection included')}</span>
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
                <span className="text-xs font-bold">{tr('叠加「首包双发秒开」（可选 · 内置预算受控 TC eBPF）', 'Add first-packet duplication (optional, built-in TC eBPF with a traffic budget)')}</span>
                {isLegacyAgent ? (
                  <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-semibold">{tr('需升级节点 Agent 支持', 'Update the node Agent to use this feature')}</span>
                ) : brutalStatus?.first_packet_active ? (
                  <span className={`px-2 py-0.5 rounded-full text-[10px] font-semibold ${brutalStatus.first_packet_degraded ? 'm-amber-pill' : 'm-teal-pill'}`}>
                    {brutalStatus.first_packet_degraded ? tr('规则同步异常', 'Rule sync error') : tr('已挂载', 'Attached')} {tr('· 本次已双发', '· Duplicated so far')} {brutalStatus.first_packet_cloned_pkts || 0} {tr('包', 'packets')}
                  </span>
                ) : (
                  <span className="px-2 py-0.5 rounded-full text-[10px] m-subtle m-muted">{firstPacketBoost ? tr('已勾选，尚未挂载', 'Selected, not yet attached') : tr('默认关闭', 'Off by default')}</span>
                )}
              </div>
              <p className="text-[11px] m-muted leading-relaxed m-0">
                {tr('仅对已接管端口的握手与前 16 KiB 数据尝试双发，目标间隔 10 ms。节点按共享池与独立端口合计带宽的 5% 统一分配副本预算。拥堵保护时暂停数据副本，低丢包线路建议保持关闭。从 Skyline 升级时，请先确认外部双发已停用。', 'On managed ports, duplicates handshakes and up to the first 16 KiB at a target delay of 10 ms. The budget is 5% of shared and dedicated bandwidth combined. Data duplication pauses during congestion protection. Leave off on low-loss links. When upgrading from Skyline, turn off external duplication first.')}
              </p>
              {brutalRuntimeNotes(brutalStatus).map(note => (
                <div key={note} className="text-[11px]" style={{ color: 'var(--m-amber)' }}>{note}</div>
              ))}
              {brutalStatus?.first_packet_error && (
                <div className="text-[11px]" style={{ color: 'var(--m-rose)' }}>
                  {tr('首包双发提示（不影响 Brutal 正常运行）：', 'First-packet duplication notice (Brutal still works):')} {brutalStatus.first_packet_error}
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
                  {brutalTask.stage || tr('正在后台安装加速引擎...', 'Installing acceleration engine in the background…')}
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
                <span>{tr('上次安装未成功（系统已自动清理残留）', 'Previous installation failed. Leftover files were removed.')}</span>
              </div>
              <div className="text-[11px] break-all opacity-90">{brutalTask.error || tr('请打开专业面板查看完整日志', 'Open the full panel for complete logs')}</div>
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
                {busy === 'off' ? tr('关闭中...', 'Turning off…') : tr('全部关闭加速', 'Turn off all acceleration')}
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
              <span>{tr('只给勾选的 TCP 节点加速，手机/电脑订阅不用重新导入，随时可以关掉。', 'Only selected TCP nodes are accelerated. No need to reimport subscriptions on phones or computers. Turn it off at any time.')}</span>
            </div>
            <button
              type="button"
              data-drool-open-pro-brutal="true"
              onClick={() => onOpenAdvanced(selectedNode)}
              className="px-3 py-1.5 rounded-xl m-subtle m-muted hover:opacity-100 text-xs font-medium inline-flex items-center gap-1 cursor-pointer"
            >
              <Sliders className="w-3.5 h-3.5" />
              {tr('专业面板（详细设置）', 'Full panel (advanced settings)')}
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
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">{tr('当前服务器为纯监控探针节点，不支持代理节点加速。', 'This server is for monitoring only and cannot accelerate proxy nodes.')}</div>
        ) : !selectedNode || !selectedNode.online ? (
          <div className="p-4 rounded-xl m-subtle text-xs m-muted">{tr('这台服务器目前离线，暂时无法设置节点加速。', 'Server offline. Acceleration settings are unavailable.')}</div>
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
            <span className="text-sm font-bold">{tr('第一步：选择要加速的服务器', 'Step 1: Select a server to accelerate')}</span>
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
                ? tr('环境暂不支持', 'Unsupported environment')
                : engineLoaded
                  ? activeBrutalIds.length > 0
                    ? tr('加速中 · {0}/{1} 个已启用节点', 'Accelerating · {0}/{1} nodes enabled', activeBrutalIds.length, enabledTcpInbounds.length)
                    : tr('引擎已就绪 · 0/{0} 个已启用节点', 'Engine ready · 0/{0} nodes enabled', enabledTcpInbounds.length)
                  : tr('尚未安装引擎 · 共 {0} 个可用 TCP 节点', 'Engine not installed · {0} available TCP nodes', enabledTcpInbounds.length)}
            </span>
          )}
        </div>

        {proxyNodes.length === 0 ? (
          <div className="p-4 rounded-xl m-subtle text-xs flex flex-wrap items-center justify-between gap-3">
            <span className="m-muted">{tr('还没有在线服务器，可一键启用本机节点或先接入一台 VPS。', 'No servers online. Enable the local node or connect a VPS.')}</span>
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
                    <span className="truncate">{n.public_ipv4 || n.public_host || (n.online ? tr('已在线', 'Online') : tr('离线', 'Offline'))}</span>
                    <span className="shrink-0">{n.inbound_count} {tr('入站', 'Inbound')}</span>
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
