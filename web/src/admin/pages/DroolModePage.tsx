import { tr } from '../../shared/language.ts'
import { useOwner } from '@admin/adminRole'
import { accountDrafts, type AccountMode, type LaunchPreset } from './drool/accountDrafts'
import { canExport, SubscriptionAvailability, usePlanImpact } from '@shared/SubscriptionAvailability'
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Cloud,
  Copy,
  Download,
  ExternalLink,
  Flame,
  Gauge,
  GitFork,
  Globe,
  Layers,
  Loader2,
  Play,
  Plus,
  QrCode,
  Radio,
  RefreshCw,
  RotateCcw,
  Server,
  Shield,
  ShieldCheck,
  Sparkles,
  Terminal,
  Users,
  Wand2,
  Zap,
} from 'lucide-react'
import { apiFetch, downloadBlob, formatBytes } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { makeUniqueName, wizardDistribution, wizardQuota, wizardRun } from './drool/wizardRun'
import { createWizardUsers } from './drool/wizardUsers'
import { saveWizardRecord, wizardTemplateID } from './drool/wizardRecords'
import { wizardInboundStep, type WizardInbound } from './drool/wizardInbounds'
import { NetworkButton, PortManagement } from './nodes/NetworkPanel'
import { checkNetwork, networkSummary } from './nodes/networkCheck'
import { sniMessage, useSniCheck } from './nodes/useSniCheck'
import { verifyWizardClash } from './drool/wizardVerify'
import { wizardChainEntries, wizardLanding } from './drool/wizardChains'
import { checkWizardPorts, transports, wizardEndpoints, wizardPorts, WizardRequest } from './drool/wizardPorts'
import { DroolCatIcon } from '@shared/CatArt'
import { CatgirlGuide, CatgirlMood } from '@shared/CatgirlGuide'
import { QrCodeBox } from '@shared/QrCodeBox'
import { subscriptionLinks, type ClientLinkKind } from '@shared/subscriptionLinks'
import { useCopyWithToast } from '@shared/useScopedCopy'
import { SkinSelect } from '@shared/SkinSelect'
import { clearSwrCache, fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { NodeSummary, SubTemplateModel, ToastFn } from '../types'
import { cachedExternalSources, createExternalSource, loadExternalSources } from './nodes/externalSources'
import { cachedChains, createWizardChains, loadChains } from './chainRoutes'
import { chainInputHint, parseExternalProxyURI } from './chainInput'
import { TcpFitWorkbenchModal, WorkbenchTab } from '../components/TcpFitWorkbenchModal'
import { BrutalWorkbenchModal } from '../components/BrutalWorkbenchModal'
import { DroolTcpFitSimple } from './drool/DroolTcpFitSimple'
import { DroolBrutalSimple } from './drool/DroolBrutalSimple'
import { enableLocalServer } from './servers/serverList'

import {
  BatchUserResult,
  CF_HTTPS_PORTS,
  CheckGateResult,
  DEFAULT_ANYTLS_PADDING,
  ExecStep,
  EXTRA_PROTOS,
  PreflightResp,
  PresetID,
  PRESETS,
  PRIMARY_PROTOS,
  ProtoKey,
  randomAlphaNum,
  WizardStage,
} from './drool/droolPresets'

async function readPreflight(nodeId: number, checkSni: boolean) {
  const result = await apiFetch<PreflightResp>('./api/wizard/preflight', {
    method: 'POST',
    body: JSON.stringify({ node_id: nodeId, check_sni: checkSni, port_count: 10 }),
  })
  if (result?.node?.id !== nodeId || !result.env || !result.suggested_port_map) {
    throw new Error(tr('体检回执与当前服务器不匹配，请重新体检', 'The check result is for a different server. Run the check again.'))
  }
  return result
}

export const DroolModePage: React.FC<{
  notify: ToastFn
  onExit: () => void
  onNavigate: (tab: string) => void
}> = ({ notify, onExit, onNavigate }) => {
  const owner = useOwner()
  const [stage, setStage] = useState<WizardStage>(0)
  const [preset, setPreset] = useState<LaunchPreset>('quick_vless')
  const quickLaunch = preset === 'quick_vless' || preset === 'anytls_modern' || preset === 'multi_share'
  const [hoveredPreset, setHoveredPreset] = useState<PresetID | null>(null)
  const [droolToolView, setDroolToolView] = useState<null | 'tcpfit' | 'brutal'>(null)
  const [simpleTcpFitModalNode, setSimpleTcpFitModalNode] = useState<NodeSummary | null>(null)
  const [tcpFitModalNode, setTcpFitModalNode] = useState<NodeSummary | null>(null)
  const [tcpFitModalTab, setTcpFitModalTab] = useState<WorkbenchTab>('auto')
  const [brutalModalNodeId, setBrutalModalNodeId] = useState<number | null>(null)

  // Always clear stale preset hover whenever leaving stage 0 so returning to stage 0 shows 'welcome' cleanly.
  useEffect(() => {
    if (stage !== 0) {
      setHoveredPreset(null)
      setDroolToolView(null)
    }
  }, [stage])

  // Live backend inventory (initialized synchronously from SWR cache for zero-flash switching)
  const cachedNodes = readSwrCache<NodeSummary[]>('./api/nodes') || []
  const [nodes, setNodes] = useState<NodeSummary[]>(() => cachedNodes)
  const [templates, setTemplates] = useState<SubTemplateModel[]>(() => readSwrCache<SubTemplateModel[]>('./api/templates') || [])
  const [existingPlanNames, setExistingPlanNames] = useState<string[]>(() => (readSwrCache<Array<{ Name?: string }>>('./api/plans') || []).map((p) => p.Name || '').filter(Boolean))
  const [existingChainNames, setExistingChainNames] = useState<string[]>(() => cachedChains().map(c => c.Name))
  const [existingExtSubNames, setExistingExtSubNames] = useState<string[]>(() => cachedExternalSources().map(e => e.Name))
  const [loadingInit, setLoadingInit] = useState<boolean>(() => !hasSwrCache('./api/nodes'))

  // Stage 1: Server & Preflight & Human-in-the-Loop Check Gates
  const [selectedNodeId, setSelectedNodeId] = useState<number>(() => {
    const onlineProxy = cachedNodes.find((n) => n.online && !n.monitor_only)
    const anyProxy = cachedNodes.find((n) => !n.monitor_only)
    const online = cachedNodes.find((n) => n.online)
    return onlineProxy?.id || anyProxy?.id || online?.id || cachedNodes[0]?.id || 0
  })
  // --- 端口复核只刷新环境，重新体检才更新推荐值和域名候选 ---
  const [recommendations, setRecommendations] = useState<PreflightResp | null>(null)
  const preflight = recommendations
  const [preflighting, setPreflighting] = useState(false)
  const [tuningBBR, setTuningBBR] = useState(false)
  const [showNewVpsBox, setShowNewVpsBox] = useState(false)
  const [newVpsName, setNewVpsName] = useState('')
  const [newVpsRegion, setNewVpsRegion] = useState('US')
  const [creatingVps, setCreatingVps] = useState(false)
  const [enablingLocal, setEnablingLocal] = useState(false)
  const [fetchingOfflineCmd, setFetchingOfflineCmd] = useState(false)
  const [pendingVps, setPendingVps] = useState<{ id: number; name: string; installCmd: string } | null>(null)
  const [vpsOnlineCheck, setVpsOnlineCheck] = useState<CheckGateResult | null>(null)
  const [checkingGate, setCheckingGate] = useState<string>('')
  const localTimerRef = useRef<number | null>(null)

  const [enableCFCDN, setEnableCFCDN] = useState(false)
  const [cfDomain, setCfDomain] = useState('')
  const [cfPath, setCfPath] = useState('/w-cdn')
  const [dnsCheck, setDnsCheck] = useState<CheckGateResult | null>(null)

  // Stage 2: Build (Protocols + Optional Enhancements)
  const [selectedProtos, setSelectedProtos] = useState<ProtoKey[]>(['vless'])
  const [showMoreProtos, setShowMoreProtos] = useState(false)
  const [portOverrides, setPortOverrides] = useState<Partial<Record<ProtoKey, string>>>({})
  const [sniOverride, setRealitySni] = useState<string>()
  const realitySni = sniOverride ?? (preflight?.recommended_sni || 'aws.amazon.com')
  const [hy2UseObfs, setHy2UseObfs] = useState(true)
  const [hy2ObfsPwd, setHy2ObfsPwd] = useState(() => randomAlphaNum(14))
  const [hy2PortHop, setHy2PortHop] = useState('')
  const [tlsOwnDomain, setTlsOwnDomain] = useState('')
  const [ssMethod, setSsMethod] = useState('2022-blake3-aes-128-gcm')
  const [nodeNamePrefix, setNodeNamePrefix] = useState('')

  // Optional Stage 2 Blocks
  const [enableDualStackOpt, setEnableDualStackOpt] = useState(false)
  const [entryIpMode, setEntryIpMode] = useState('dual_prefer_v4')
  const [exitIpMode, setExitIpMode] = useState('dual_prefer_v4')
  const [enableChain, setEnableChain] = useState(false)
  const [chainKind, setChainKind] = useState<'vps' | 'external_uri'>('external_uri')
  const [chainTargetNodeId, setChainTargetNodeId] = useState<number>(0)
  const [chainExtUri, setChainExtUri] = useState('')
  const [chainDisplayName, setChainDisplayName] = useState(tr('链式家宽专线', 'Residential chain'))
  const [enableNodeQuota, setEnableNodeQuota] = useState(false)
  const [nodeQuotaGB, setNodeQuotaGB] = useState('1000')
  const [nodeResetDay, setNodeResetDay] = useState('1')

  // Stage 3: Distribute (Users + Plan Limits + Rules + External Sub)
  const [userMode, setUserMode] = useState<AccountMode>('solo')
  const [accounts, setAccounts] = useState(() => accountDrafts('quick_vless'))
  const [batchCount, setBatchCount] = useState('5')
  const { planName, trafficGB, speedMbps, maxOnlineIPs, maxConnections, expireDays } = accounts[userMode]
  const soloUsername = accounts.solo.name
  const batchPrefix = accounts.batch.name
  const editAccount = (change: Partial<typeof accounts.solo>) => {
    setAccounts(prev => ({ ...prev, [userMode]: { ...prev[userMode], ...change } }))
  }
  const [ruleSource, setRuleSource] = useState<'metacubex_official' | 'blackmatrix7' | 'loyalsoldier'>('metacubex_official')
  const [enableExtSub, setEnableExtSub] = useState(false)
  const [extSubName, setExtSubName] = useState(tr('备用机场', 'Backup provider'))
  const [extSubUrl, setExtSubUrl] = useState('')

  // Stage 4: Execution & Delivery
  const [execSteps, setExecSteps] = useState<ExecStep[]>([])
  const [executing, setExecuting] = useState(false)
  const [execDone, setExecDone] = useState(false)
  const [execFailedStepId, setExecFailedStepId] = useState<string>('')
  const [deliveredUsers, setDeliveredUsers] = useState<BatchUserResult[]>([])
  const [deliveredProtos, setDeliveredProtos] = useState<ProtoKey[]>([])
  const [activeDeliveryIdx, setActiveDeliveryIdx] = useState<number>(0)
  const [qrKind, setQrKind] = useState<ClientLinkKind>('auto')
  const [postPortCheck, setPostPortCheck] = useState<CheckGateResult | null>(null)

  // --- 重试持有原任务的输入和进度，避免刷新列表后把后续步骤写到其他节点 ---
  const confirm = useConfirm()
  const resumeRef = useRef<(() => Promise<void>) | null>(null)

  const nodeRef = useRef(selectedNodeId)
  const lastPreflightNodeRef = useRef(0)
  const [tuningRequest] = useState(() => new WizardRequest())
  const [preflightRequest] = useState(() => new WizardRequest())
  const [gateRequest] = useState(() => new WizardRequest())
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (localTimerRef.current !== null) {
        window.clearTimeout(localTimerRef.current)
        localTimerRef.current = null
      }
    }
  }, [])

  const loadInventory = useCallback(async () => {
    try {
      const [ns, tpls, plans, chains, exts] = await Promise.all([
        fetchSwr<NodeSummary[]>('./api/nodes'),
        fetchSwr<SubTemplateModel[]>('./api/templates'),
        fetchSwr<Array<{ Name?: string }>>('./api/plans').catch(() => []),
        loadChains().catch(() => cachedChains()),
        loadExternalSources().catch(() => cachedExternalSources()),
      ])
      if (!mountedRef.current) return
      const list = ns || []
      setNodes(list)
      setTemplates(tpls || [])
      setExistingPlanNames((plans || []).map((p) => p.Name || '').filter(Boolean))
      setExistingChainNames(chains.map(c => c.Name))
      setExistingExtSubNames(exts.map(e => e.Name))
      setSelectedNodeId((prev) => {
        if (prev && list.some((n) => n.id === prev)) return prev
        const onlineProxy = list.find((n) => n.online && !n.monitor_only)
        const anyProxy = list.find((n) => !n.monitor_only)
        const online = list.find((n) => n.online)
        return onlineProxy?.id || anyProxy?.id || online?.id || list[0]?.id || 0
      })
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      if (mountedRef.current) {
        notify(err.message || tr('加载节点信息失败', 'Could not load node information'), 'err')
      }
    } finally {
      if (mountedRef.current) {
        setLoadingInit(false)
      }
    }
  }, [notify])

  useEffect(() => {
    loadInventory()
  }, [loadInventory])

  const runPreflight = useCallback(
    async (nodeId: number, checkSni = true) => {
      if (!nodeId || nodeId !== nodeRef.current || !mountedRef.current) return
      gateRequest.invalidate()
      setCheckingGate('')
      const current = preflightRequest.begin()
      setPreflighting(true)
      try {
        const res = await readPreflight(nodeId, checkSni)
        if (!current()) return
        setRecommendations(prev => !checkSni && prev?.node.id === nodeId
          ? { ...res, sni_candidates: prev.sni_candidates, recommended_sni: prev.recommended_sni }
          : res)
        lastPreflightNodeRef.current = nodeId
      } catch (err: any) {
        if (current()) notify(tr('环境体检失败: ', 'Environment check failed: ') + err.message, 'err')
      } finally {
        if (current()) setPreflighting(false)
      }
    },
    [notify, preflightRequest, gateRequest],
  )

  useEffect(() => {
    window.scrollTo({ top: 0, behavior: 'instant' as ScrollBehavior })
  }, [stage])

  // --- 节点切换立即隔离旧数据，包括 A 到 B 又切回 A 的情况 ---
  useLayoutEffect(() => {
    nodeRef.current = selectedNodeId
    lastPreflightNodeRef.current = 0
    setRecommendations(null)
    setPreflighting(false)
    setPortOverrides({})
    setRealitySni(undefined)
    setHy2PortHop('')
    setTuningBBR(false)
    setVpsOnlineCheck(null)
    setChainTargetNodeId(prev => prev === selectedNodeId ? 0 : prev)
    return () => {
      preflightRequest.invalidate()
      tuningRequest.invalidate()
    }
  }, [selectedNodeId, preflightRequest, tuningRequest])

  useEffect(() => {
    if (stage >= 1 && stage < 4 && selectedNodeId > 0 && lastPreflightNodeRef.current !== selectedNodeId) {
      runPreflight(selectedNodeId, true)
    }
  }, [stage, selectedNodeId, runPreflight])

  const selectedNode = useMemo(() => nodes.find((n) => n.id === selectedNodeId) || null, [nodes, selectedNodeId])
  const standaloneNode = useMemo(() => nodes.find((n) => n.is_standalone) || null, [nodes])
  const canEnableLocal = !standaloneNode || !standaloneNode.online
  const otherNodes = useMemo(
    () => nodes.filter((n) => n.id !== selectedNodeId && !n.monitor_only),
    [nodes, selectedNodeId],
  )

  const ports = useMemo(() => wizardPorts(
    selectedProtos, recommendations, portOverrides, enableCFCDN ? CF_HTTPS_PORTS : [],
  ), [selectedProtos, recommendations, portOverrides, enableCFCDN])
  const portKey = selectedProtos.map(p => p + '=' + ports[p]).join(',')
  useLayoutEffect(() => {
    setDnsCheck(null)
  }, [selectedNodeId, cfDomain, enableCFCDN, ports.vmess])
  useLayoutEffect(() => {
    setCheckingGate('')
    return () => gateRequest.invalidate()
  }, [gateRequest, selectedNodeId, portKey, hy2PortHop, cfDomain, enableCFCDN, pendingVps, stage])

  const activeFirewallLabel = useMemo(() => {
    const b = (preflight?.env?.firewall_backend || '').toLowerCase()
    if (b === 'firewalld' || preflight?.env?.firewalld_active) return 'firewalld'
    if (b === 'ufw' || preflight?.env?.ufw_active) return 'UFW'
    if (b === 'nftables') return 'nftables'
    if (b === 'iptables') return 'iptables'
    return b === 'none' ? tr('未检测到防火墙', 'No firewall detected') : tr('防火墙待检测', 'Firewall check pending')
  }, [preflight])

  const portStatus = useMemo(() => {
    if (!preflight?.env_checked) return tr('未收到目标节点的环境信息，端口占用情况尚未核实。', 'No environment details received from the node yet. Port availability is unverified.')
    try {
      const result = checkWizardPorts(preflight, selectedProtos, ports, hy2PortHop)
      return selectedNode?.auto_firewall ? tr('端口未被占用，启动后将核对放行结果。', 'Ports are available. Firewall rules will be checked after startup.') : result.message
    } catch (err) {
      return err instanceof Error ? err.message : tr('请核对端口设置', 'Check port settings')
    }
  }, [preflight, selectedProtos, ports, hy2PortHop, selectedNode?.auto_firewall])
  const candidate = preflight?.sni_candidates?.find(item => item.domain === realitySni.trim().toLowerCase())
  const typed = useSniCheck(selectedNodeId, realitySni, stage === 2 && selectedProtos.includes('vless') && !candidate)
  const targetStatus = candidate ? sniMessage(candidate) : typed.sniStatus

  const applyPreset = (id: LaunchPreset) => {
    resumeRef.current = null
    // --- 新场景不能带入上次的出口认证或外部订阅 ---
    setChainExtUri('')
    setChainDisplayName(tr('链式家宽专线', 'Residential chain'))
    setChainKind('external_uri')
    setChainTargetNodeId(0)
    setExtSubUrl('')
    setExtSubName(tr('备用机场', 'Backup provider'))
    preflightRequest.invalidate()
    lastPreflightNodeRef.current = 0
    setRecommendations(null)
    setPortOverrides({})
    setRealitySni(undefined)
    setHy2PortHop('')
    setHoveredPreset(null)
    setPreset(id)
    setDnsCheck(null)
    setExecDone(false)
    setExecSteps([])
    setExecFailedStepId('')
    setDeliveredUsers([])
    setNodeQuotaGB('1000')
    setNodeResetDay('1')
    setPostPortCheck(null)

    setUserMode(id === 'multi_share' ? 'batch' : 'solo')
    setAccounts(accountDrafts(id))
    setBatchCount('5')
    setEnableNodeQuota(false)
    setEnableDualStackOpt(false)
    setEnableExtSub(false)
    setRuleSource('metacubex_official')
    setShowMoreProtos(id === 'custom' || id === 'cf_cdn_rescue')
    setEnableCFCDN(id === 'cf_cdn_rescue')
    setEnableChain(id === 'chain_relay')

    switch (id) {
      case 'quick_vless':
        setSelectedProtos(['vless'])
        break
      case 'hy2_boost':
        setSelectedProtos(['hysteria2'])
        setHy2UseObfs(true)
        setHy2ObfsPwd(randomAlphaNum(14))
        break
      case 'anytls_modern':
        setSelectedProtos(['anytls'])
        break
      case 'chain_relay':
        setSelectedProtos(['vless'])
        if (otherNodes.length > 0) {
          setChainKind('vps')
          setChainTargetNodeId(otherNodes[0].id)
        }
        setChainDisplayName(tr('双跳专线落地', 'Two-hop exit'))
        break
      case 'cf_cdn_rescue':
        setSelectedProtos(['vmess'])
        setCfPath('/w-cdn')
        break
      case 'multi_share':
      case 'custom':
        setSelectedProtos(['vless', 'anytls'])
        break
    }
    setStage(1)
  }

  const editPort = (key: ProtoKey, value: string) => {
    setPortOverrides(prev => ({ ...prev, [key]: value }))
  }

  const toggleProto = (p: ProtoKey) => {
    setSelectedProtos(prev => prev.includes(p) ? prev.filter(x => x !== p) : [...prev, p])
  }

  // Trigger Agent TCPFit proxy-role BDP + BBR + initcwnd=32 tuning directly from Stage 1
  const runBBRTune = async () => {
    if (!selectedNodeId) return
    const current = tuningRequest.begin()
    setTuningBBR(true)
    try {
      const res = await apiFetch(`./api/nodes/${selectedNodeId}/cmd`, {
        method: 'POST',
        body: JSON.stringify({
          action: 'tune_network',
          payload: { role: 'proxy', rtt_ms: 150, enable_initcwnd: true },
        }),
      })
      if (!current()) return
      if (res?.ok) {
        notify(tr('已按 TCPFit 代理模型一键应用 31 项 BDP 内核调优（BBR + FQ + initcwnd=32）！', 'Applied 31 TCPFit BDP settings for proxy traffic (BBR + FQ + initcwnd=32).'))
        await runPreflight(selectedNodeId, false)
      } else {
        notify(res?.error || tr('TCPFit 调优需要 root 权限或受限内核，可忽略继续', 'TCPFit needs root access or kernel support. You can skip it and continue.'), 'err')
      }
    } catch (err: any) {
      if (current()) notify(tr('调优请求失败: ', 'Tuning request failed: ') + err.message, 'err')
    } finally {
      if (current()) setTuningBBR(false)
    }
  }

  // Enable or start Master's in-process local standalone Agent in one click
  const enableLocalNode = async () => {
    if (enablingLocal) return
    setEnablingLocal(true)
    try {
      const res = await enableLocalServer()
      if (!mountedRef.current) return
      setPendingVps(null)
      setVpsOnlineCheck(null)
      setShowNewVpsBox(false)
      await loadInventory()
      if (!mountedRef.current) return
      lastPreflightNodeRef.current = 0
      setSelectedNodeId(res.node.id)
      if (res.online) {
        notify(tr('已一键启用本机节点「{0}」并成功上线！', 'Local node “{0}” enabled and online.', res.node.name))
        if (stage >= 1 && stage < 4 && nodeRef.current === res.node.id) {
          void runPreflight(res.node.id, true)
        }
      } else {
        notify(tr('已启动本机节点「{0}」，正在建立本地连接...', 'Local node “{0}” started. Connecting…', res.node.name))
        if (localTimerRef.current !== null) window.clearTimeout(localTimerRef.current)
        localTimerRef.current = window.setTimeout(async () => {
          localTimerRef.current = null
          if (!mountedRef.current) return
          await loadInventory()
          if (mountedRef.current && stage >= 1 && stage < 4 && nodeRef.current === res.node.id) {
            void runPreflight(res.node.id, true)
          }
        }, 1600)
      }
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || tr('启用本机节点失败', 'Could not enable local node'), 'err')
    } finally {
      if (mountedRef.current) setEnablingLocal(false)
    }
  }

  const fetchOfflineVpsInstallCmd = async (node: NodeSummary) => {
    if (fetchingOfflineCmd) return
    setFetchingOfflineCmd(true)
    try {
      const res = await apiFetch(`./api/nodes/${node.id}/token`, { method: 'POST' })
      if (!mountedRef.current) return
      const cmd = typeof res?.install_command === 'string' ? res.install_command.trim() : ''
      if (!cmd) throw new Error(tr('未返回有效的安装命令，请稍后重试', 'No valid installation command received. Try again later.'))
      setShowNewVpsBox(true)
      setPendingVps({
        id: node.id,
        name: node.name,
        installCmd: cmd,
      })
      setVpsOnlineCheck(null)
      notify(tr('已生成「{0}」的新一键安装命令（已自动适配 root / sudo）', 'New install command generated for “{0}”. Supports root and sudo.', node.name))
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || tr('获取安装命令失败', 'Could not get installation command'), 'err')
    } finally {
      if (mountedRef.current) setFetchingOfflineCmd(false)
    }
  }

  // Onboard a brand-new remote VPS directly inside Stage 1
  const createNewVps = async () => {
    const nm = newVpsName.trim() || `vps-${nodes.length + 1}`
    setCreatingVps(true)
    try {
      const res = await apiFetch('./api/nodes', {
        method: 'POST',
        body: JSON.stringify({
          name: nm,
          region_code: newVpsRegion,
          group_name: 'Default',
        }),
      })
      const createdId = res?.node?.ID || res?.node?.id
      setPendingVps({
        id: createdId,
        name: nm,
        installCmd: res.install_command || '',
      })
      setVpsOnlineCheck(null)
      notify(tr('已生成新服务器一键安装命令，复制到目标 VPS 运行后点击检测上线！', 'Run the new install command on the target VPS, then check its status.'))
      await loadInventory()
    } catch (err: any) {
      notify(err.message || tr('创建服务器失败', 'Could not create server'), 'err')
    } finally {
      setCreatingVps(false)
    }
  }

  // --- 只有当前输入对应的请求能更新结果或结束忙碌状态 ---
  const runGate = async (kind: string, work: (current: () => boolean) => Promise<void>) => {
    if (checkingGate || preflighting) return
    const current = gateRequest.begin()
    setCheckingGate(kind)
    try {
      await work(current)
    } catch (err: any) {
      if (current()) notify(err.message || tr('检查失败，请重试', 'Check failed. Try again.'), 'err')
    } finally {
      if (current()) setCheckingGate('')
    }
  }

  const checkPendingVpsOnline = () => runGate('vps', async current => {
    if (!pendingVps) return
    setVpsOnlineCheck(null)
    const res = await apiFetch<CheckGateResult>('./api/wizard/check-task', {
      method: 'POST',
      body: JSON.stringify({ task: 'check_agent_online', node_id: pendingVps.id }),
    })
    if (!current()) return
    setVpsOnlineCheck(res)
    if (res.passed) {
      await loadInventory()
      if (!current()) return
      notify(tr('新 VPS 已上线！', 'New VPS online!'))
      setSelectedNodeId(pendingVps.id)
    }
  })

  const [dnsRetry, setDnsRetry] = useState(0)
  useEffect(() => {
    if (!enableCFCDN || !selectedNodeId || !cfDomain.trim() || stage !== 1) return
    if (!/^[a-z0-9.-]+\.[a-z0-9-]+$/i.test(cfDomain.trim())) {
      setDnsCheck({ passed: false, status: 'warn', message: tr('请填写完整域名，无需协议、路径或端口。', 'Enter a full domain without a protocol, path or port.') })
      return
    }
    const ctrl = new AbortController()
    const timer = window.setTimeout(async () => {
      try {
        const result = await apiFetch<CheckGateResult>('./api/wizard/check-task', {
          method: 'POST', signal: ctrl.signal,
          body: JSON.stringify({ task: 'check_dns', node_id: selectedNodeId, domain: cfDomain.trim(), expect_cloudflare: true, port: ports.vmess }),
        })
        if (!ctrl.signal.aborted) setDnsCheck(result)
      } catch {
        if (!ctrl.signal.aborted) setDnsCheck({ status: 'warn', passed: false, message: tr('DNS 未验证，请稍后重试。', 'DNS not verified. Try again later.') })
      }
    }, 650)
    return () => { window.clearTimeout(timer); ctrl.abort() }
  }, [enableCFCDN, selectedNodeId, cfDomain, stage, dnsRetry, ports.vmess])

  const activeUser = deliveredUsers[activeDeliveryIdx] || deliveredUsers[0] || null
  // --- 同批账号绑定同一个新套餐，按同一份线路清单交付 ---
  const impact = usePlanImpact(deliveredUsers[0]?.id)
  const availability = impact?.data?.availability
  const copyText = useCopyWithToast(activeUser?.sub_url, notify)

  // ---- Stage 4: Step-by-Step Orchestrator with Single-Step Retry ----
  const reviewQuota = () => {
    try {
      wizardEndpoints(selectedProtos, ports, hy2PortHop, preflight)
      wizardQuota(enableNodeQuota, nodeQuotaGB, nodeResetDay)
      setStage(3)
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const buildExecPlan = (): ExecStep[] => {
    const steps: ExecStep[] = []
    if (enableNodeQuota) {
      steps.push({ id: 'node_quota', label: tr('设置节点月流量限额 ({0} GB / 每月 {1} 日重置)', 'Set monthly node quota ({0} GB, resets on day {1})', nodeQuotaGB, nodeResetDay), status: 'pending' })
    }
    steps.push({
      id: 'create_inbounds',
      label: tr('部署 {0} 个代理协议节点 ({1})', 'Deploy {0} proxy nodes ({1})', selectedProtos.length, selectedProtos.map((p) => p.toUpperCase()).join(' + ')),
      status: 'pending',
    })
    if (enableChain) {
      steps.push({
        id: 'create_chain',
        label: tr('为 {0} 个入口绑定{1}', 'Connect {0} entries to {1}', selectedProtos.length, chainKind === 'vps' ? tr('落地服务器', 'Exit server') : tr('外部 SOCKS5/HTTP 出口', 'External SOCKS5/HTTP exit')),
        status: 'pending',
      })
    }
    if (enableExtSub) {
      steps.push({ id: 'create_ext_sub', label: tr('导入并混编外部机场源「{0}」', 'Import and merge the external subscription “{0}”', extSubName.trim() || tr('备用机场', 'Backup provider')), status: 'pending' })
    }
    steps.push({ id: 'create_plan', label: tr('配置 {0} 规则与流控套餐', 'Configure {0} rules and plan limits', ruleSource === 'metacubex_official' ? 'MetaCubeX' : ruleSource), status: 'pending' })
    steps.push({
      id: 'create_users',
      label: userMode === 'batch' ? tr('原子批量开通 {0} 位独立用户与订阅', 'Create {0} individual accounts and subscriptions in one transaction', batchCount) : tr('创建自用账号「{0}」并绑定套餐', 'Create personal account “{0}” and assign a plan', soloUsername.trim() || 'me'),
      status: 'pending',
    })
    steps.push({ id: 'verify_live', label: tr('检查首个账号的 Clash 订阅和全部入口', 'Check the first account\'s Clash subscription and all entries'), status: 'pending' })
    return steps
  }

  const buildInboundDetails = async (proto: ProtoKey) => {
    const srvName = (nodeNamePrefix.trim() || selectedNode?.name || 'W-UI').trim()
    const baseName = `${srvName}-${proto === 'ss2022' ? 'SS' : proto === 'hysteria2' ? 'Hy2' : proto.toUpperCase()}`

    const effEntry = enableDualStackOpt ? entryIpMode : 'dual_prefer_v4'
    const effExit = enableDualStackOpt ? exitIpMode : 'dual_prefer_v4'

    if (proto === 'vless') {
      const kp = await apiFetch<{ private_key: string; public_key: string; short_id: string }>('./api/tools/gen-reality-keys')
      const sniClean = (realitySni || preflight?.recommended_sni || 'aws.amazon.com').trim()
      const hostOnly = sniClean.split(':')[0]
      const settings = {
        flow: 'xtls-rprx-vision',
        fingerprint: 'chrome',
        privateKey: kp.private_key,
        publicKey: kp.public_key,
        shortId: kp.short_id,
        shortIds: [kp.short_id],
        streamSettings: {
          network: 'tcp',
          security: 'reality',
          realitySettings: {
            target: sniClean.includes(':') ? sniClean : `${sniClean}:443`,
            serverNames: [hostOnly],
            privateKey: kp.private_key,
            shortIds: [kp.short_id],
            limitFallbackUpload: { afterBytes: 1048576, bytesPerSec: 16384, burstBytesPerSec: 65536 },
            limitFallbackDownload: { afterBytes: 1048576, bytesPerSec: 16384, burstBytesPerSec: 65536 },
          },
        },
      }
      return {
        Name: baseName,
        TLSMode: 'reality',
        SNIOrDomain: hostOnly,
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    const resolveTlsCert = async (): Promise<{ sni: string; fields: Record<string, any> }> => {
      const dom = tlsOwnDomain.trim()
      if (dom && dom.toLowerCase() !== 'www.bing.com') {
        try {
          const res = await apiFetch<{ domain: string; cert_pem: string; key_pem: string; sha256: string }>(
            './api/certs/issue',
            { method: 'POST', body: JSON.stringify({ domain: dom }) }
          )
          return {
            sni: res.domain || dom,
            fields: {
              tlsCertSource: 'acme',
              autoTlsCert: false,
              tlsCertPem: res.cert_pem,
              tlsKeyPem: res.key_pem,
              certSha256: res.sha256,
            },
          }
        } catch (err: any) {
          notify(tr('域名 {0} ACME 申请失败（已自动回退自签 SHA-256 指纹模式）：{1}', 'ACME request for {0} failed. Switched to a self-signed certificate with a SHA-256 fingerprint: {1}', dom, err?.message || ''), 'err')
        }
      }
      return {
        sni: 'www.bing.com',
        fields: { tlsCertSource: 'self_signed', autoTlsCert: true },
      }
    }

    if (proto === 'anytls') {
      const tlsCfg = await resolveTlsCert()
      const settings = {
        alpn: ['h2', 'http/1.1'],
        paddingScheme: DEFAULT_ANYTLS_PADDING,
        fingerprint: 'chrome',
        ...tlsCfg.fields,
      }
      return {
        Name: baseName,
        TLSMode: 'tls',
        SNIOrDomain: tlsCfg.sni,
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    if (proto === 'hysteria2') {
      const tlsCfg = await resolveTlsCert()
      const settings: Record<string, any> = {
        version: 2,
        ...tlsCfg.fields,
        streamSettings: {
          network: 'hysteria',
          security: 'tls',
          hysteriaSettings: { version: 2 },
        },
      }
      if (hy2UseObfs && hy2ObfsPwd.trim()) {
        settings.obfsPassword = hy2ObfsPwd.trim()
      }
      return {
        Name: baseName,
        PortHopRange: hy2PortHop.trim(),
        TLSMode: 'tls',
        SNIOrDomain: tlsCfg.sni,
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    if (proto === 'trojan') {
      const tlsCfg = await resolveTlsCert()
      const settings = {
        fingerprint: 'chrome',
        ...tlsCfg.fields,
        streamSettings: { network: 'tcp', security: 'tls' },
      }
      return {
        Name: baseName,
        TLSMode: 'tls',
        SNIOrDomain: tlsCfg.sni,
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    if (proto === 'vmess') {
      const hostVal = enableCFCDN && cfDomain.trim() ? cfDomain.trim() : ''
      const sniVal = hostVal || 'www.bing.com'
      const pathVal = (cfPath || '/w-cdn').trim() || '/w-cdn'
      const settings = {
        fingerprint: 'chrome',
        ...(hostVal ? { host: hostVal } : {}),
        streamSettings: {
          network: 'ws',
          security: 'tls',
          wsSettings: {
            path: pathVal,
            ...(hostVal ? { host: hostVal } : {}),
          },
        },
      }
      return {
        Name: enableCFCDN ? `${srvName}-CF-CDN` : baseName,
        TLSMode: 'tls',
        SNIOrDomain: sniVal,
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    if (proto === 'ss2022') {
      const is2022 = ssMethod.startsWith('2022-')
      let serverKey = ''
      if (is2022) {
        const bits = ssMethod.includes('256') ? 256 : 128
        const r = await apiFetch<{ key: string }>(`./api/tools/gen-ss2022-key?bits=${bits}`)
        serverKey = r.key
      }
      const settings = {
        method: ssMethod,
        ...(is2022 ? { password: serverKey } : {}),
        network: 'tcp,udp',
      }
      return {
        Name: baseName,
        TLSMode: 'none',
        SNIOrDomain: '',
        EntryIPMode: effEntry,
        ExitIPMode: effExit,
        SettingsJSON: JSON.stringify(settings),
      }
    }

    // socks5 / http
    return {
      Name: baseName,
      TLSMode: 'none',
      SNIOrDomain: '',
      EntryIPMode: effEntry,
      ExitIPMode: effExit,
      SettingsJSON: JSON.stringify({ auth: 'password', udp: proto === 'socks5' }),
    }
  }

  const startPipeline = async () => {
    if (resumeRef.current || preflighting || checkingGate) return
    if (enableCFCDN && selectedProtos.includes('vmess') && ![443, ...CF_HTTPS_PORTS].includes(ports.vmess)) {
      notify(tr('请在协议配置中选择兼容的 HTTPS 端口', 'Choose a compatible HTTPS port in the protocol settings'), 'err')
      setStage(2)
      return
    }
    if (enableCFCDN && selectedProtos.includes('vmess') && !dnsCheck?.passed) {
      notify(tr('请先在服务器设置中确认 Cloudflare 域名解析', 'Verify the Cloudflare DNS records in server settings first'), 'err')
      setStage(1)
      return
    }
    if (!selectedNode || selectedNode.monitor_only) {
      notify(tr('请选择可部署代理的服务器，纯监控节点不能用于搭建', 'Select a proxy server. Monitoring-only nodes cannot host proxies.'), 'err')
      return
    }
    if (!selectedProtos.length) {
      notify(tr('请至少勾选一种节点协议', 'Choose at least one node protocol'), 'err')
      return
    }
    if (enableChain && chainKind === 'external_uri' && !parseExternalProxyURI(chainExtUri)) {
      notify(chainInputHint, 'err')
      return
    }
    if (enableChain && chainKind === 'vps' && !otherNodes.some(n => n.id === chainTargetNodeId)) {
      notify(tr('请选择与入口不同的可用落地服务器', 'Choose an available exit server different from the entry'), 'err')
      return
    }
    if (enableExtSub && !extSubUrl.trim()) {
      notify(tr('请填写备用订阅地址，或关闭混编选项', 'Enter a backup subscription URL or disable merging'), 'err')
      return
    }
    const prefix = (userMode === 'batch' ? batchPrefix : soloUsername).trim()
    if (!prefix) {
      notify(userMode === 'batch' ? tr('请填写批量账号前缀', 'Enter a username prefix for bulk creation') : tr('请填写自用账号名', 'Enter a personal account name'), 'err')
      return
    }

    let quota: ReturnType<typeof wizardQuota>
    let distribution: ReturnType<typeof wizardDistribution>
    try {
      wizardEndpoints(selectedProtos, ports, hy2PortHop, preflight)
      quota = wizardQuota(enableNodeQuota, nodeQuotaGB, nodeResetDay)
      distribution = wizardDistribution(trafficGB, speedMbps, userMode === 'batch', batchCount)
    } catch (err: any) {
      notify(err.message, 'err')
      return
    }

    const memo = {
      createdInbounds: [] as WizardInbound[],
      chainIDs: [] as number[],
      landing: null as Awaited<ReturnType<typeof wizardLanding>> | null,
      templateId: 0,
      planId: 0,
      planTag: `drool-${randomAlphaNum(16).toLowerCase()}`,
      usersCreated: [] as BatchUserResult[],
    }
    const createInbounds = wizardInboundStep(selectedNodeId, memo.planTag, selectedProtos.map(p => ({
      protocol: p === 'ss2022' && !ssMethod.startsWith('2022-') ? 'ss' : p,
      port: ports[p],
      build: () => buildInboundDetails(p),
    })), () => mountedRef.current)
    setStage(4)
    setExecDone(false)
    setDeliveredUsers([])
    setPostPortCheck(null)
    const resume = wizardRun(
      buildExecPlan(),
      async (st) => {
        if (!mountedRef.current) throw new Error(tr('已离开向导，停止后续操作', 'Setup closed. No further actions will run.'))
        if (st.id === 'node_quota') {
          if (!quota) throw new Error(tr('缺少已校验的节点配额', 'Missing validated node quota'))
          const result = await apiFetch<{ ok: boolean }>(`./api/nodes/${selectedNodeId}`, {
            method: 'PUT',
            body: JSON.stringify(quota),
          })
          if (result?.ok !== true) throw new Error(tr('未收到配额保存确认，请检查节点配置', 'Quota save not confirmed. Check node settings.'))
          clearSwrCache(['./api/nodes'])
          return tr('已设置 {0} GB 月流量配额', 'Monthly quota set to {0} GB', nodeQuotaGB)
        } else if (st.id === 'create_inbounds') {
          memo.createdInbounds = await createInbounds()
          const summary = memo.createdInbounds.map((i) => `${i.Name} (:${i.ListenPort})`).join('、')
          return tr('已保存 {0}', 'Saved {0}', summary)
        } else if (st.id === 'create_chain') {
          const transit = memo.createdInbounds[0]
          if (!transit || memo.createdInbounds.length !== selectedProtos.length) throw new Error(tr('缺少已确认的入口节点', 'No confirmed entry node'))
          const fallback = chainKind === 'external_uri' ? tr('{0}-家宽出口', '{0}-Residential exit', transit.Name) : tr('两机中转专线', 'Two-server relay')
          const entries = wizardChainEntries(memo.createdInbounds, chainDisplayName.trim() || fallback, existingChainNames)
          if (chainKind === 'external_uri') {
            const parsed = parseExternalProxyURI(chainExtUri)
            if (!parsed) throw new Error(chainInputHint)
            memo.chainIDs = await createWizardChains(selectedNodeId, entries, {
              ChainType: parsed.type, ExitHost: parsed.host, ExitPort: parsed.port,
              ExitUsername: parsed.username, ExitPassword: parsed.password,
            })
          } else {
            const node = otherNodes.find(n => n.id === chainTargetNodeId)
            if (!node) throw new Error(tr('请选择与入口不同的可用落地服务器', 'Choose an available exit server different from the entry'))
            memo.landing ??= await wizardLanding(node, memo.planTag, () => mountedRef.current)
            if (!mountedRef.current) throw new Error(tr('已离开向导，停止绑定链路', 'Setup closed. Route linking stopped.'))
            memo.chainIDs = await createWizardChains(selectedNodeId, entries, {
              ChainType: 'node_to_node', LandingNodeID: node.id, ...memo.landing,
            })
          }
          const names = entries.map(entry => entry.Name)
          setExistingChainNames(current => [...current, ...names])
          return tr('已保存 {0} 条链式路由（{1}），等待服务器同步', 'Saved {0} route chains ({1}). Waiting for server sync.', names.length, names.join('、'))
        } else if (st.id === 'create_ext_sub') {
          if (extSubUrl.trim()) {
            const raw = extSubUrl.trim()
            const isUrl = /^https?:\/\//i.test(raw)
            const uniqueExtName = makeUniqueName(extSubName.trim() || tr('备用机场', 'Backup provider'), existingExtSubNames)
            const count = await createExternalSource({
              name: uniqueExtName,
              source_type: isUrl ? 'sub_url' : 'manual_uri',
              url_or_uri: raw,
              tags: [memo.planTag, tr('外部', 'External')],
            }, { wizard: true })
            setExistingExtSubNames(names => [...names, uniqueExtName])
            return tr('已去噪混编 {0} 个外部节点', 'Filtered and merged {0} external nodes', count)
          } else {
            throw new Error(tr('缺少外部订阅地址', 'Missing external subscription URL'))
          }
        } else if (st.id === 'create_plan') {
          memo.templateId ||= wizardTemplateID(templates, ruleSource)
          if (!memo.templateId) {
            const tplLabel = ruleSource === 'blackmatrix7' ? tr('blackmatrix7 精细分流', 'blackmatrix7 detailed routing')
              : ruleSource === 'loyalsoldier' ? tr('Loyalsoldier 经典分流', 'Loyalsoldier classic routing') : tr('MetaCubeX 官方分流', 'MetaCubeX official routing')
            memo.templateId = await saveWizardRecord('templates', {
              Name: `${tplLabel} (${memo.planTag})`,
              ClientFamily: 'clash',
              RuleSource: ruleSource,
              CDNMirror: 'fastly_jsdelivr',
              UserVisible: true,
              GroupsSpecJSON: JSON.stringify([
                { name: '节点选择', type: 'select', include_all: true, proxies: ['自动选择', 'DIRECT'] },
                { name: '自动选择', type: 'url-test', include_all: true, url: 'https://cp.cloudflare.com/generate_204', interval: 300, tolerance: 50 },
              ]),
            })
          }
          if (!mountedRef.current) throw new Error(tr('已离开向导，停止创建套餐', 'Setup closed. Plan creation stopped.'))
          const createdPlanName = makeUniqueName(planName.trim() || tr('流口水向导套餐', 'Quick setup plan'), existingPlanNames)
          memo.planId = await saveWizardRecord('plans', {
            Name: createdPlanName,
            ForwardQuotaJSON: JSON.stringify({
              enabled: memo.chainIDs.length > 0, max_rules: memo.chainIDs.length, allowed_chain_ids: memo.chainIDs,
            }),
            Description: tr('由流口水模式自动生成 ({0})', 'Generated by Quick setup ({0})', selectedProtos.map((p) => p.toUpperCase()).join('/')),
            ...distribution.fields,
            ResetMode: 'fixed_day',
            ResetDay: 1,
            MaxConnections: maxConnections,
            MaxOnlineIPs: maxOnlineIPs,
            DefaultExpireDays: expireDays,
            DefaultTemplateID: memo.templateId,
            NodeTagsJSON: JSON.stringify([memo.planTag]),
          })
          setExistingPlanNames(names => [...names, createdPlanName])
          return tr('已建套餐「{0}」({1} · {2})', 'Created plan “{0}” ({1} · {2})', createdPlanName, distribution.fields.TrafficLimitBytes ? `${trafficGB}GB` : tr('不限流量', 'Unlimited traffic'), distribution.fields.SpeedLimitKbps ? `${speedMbps}Mbps` : tr('不限速', 'No speed limit'))
        } else if (st.id === 'create_users') {
          if (memo.usersCreated.length === 0) {
            memo.usersCreated = await createWizardUsers({
              plan_id: memo.planId,
              prefix,
              count: distribution.users,
              expire_days: expireDays,
              remark: userMode === 'solo' ? tr('快速开通 · 自用', 'Quick setup · Personal') : tr('快速开通 · 多人', 'Quick setup · Multiple users'),
              exact_single: userMode === 'solo',
            })
            if (!mountedRef.current) throw new Error(tr('已离开向导，请到用户管理核对开户结果', 'Setup closed. Check the new accounts in Users.'))
            setDeliveredUsers(memo.usersCreated)
            setDeliveredProtos([...selectedProtos])
            setActiveDeliveryIdx(0)
            setQrKind('auto')
          }
          return tr('已成功开通 {0} 个独立账号 ({1}{2})', 'Created {0} individual accounts ({1}{2})', memo.usersCreated.length, memo.usersCreated.map((u) => u.username).slice(0, 4).join('、'), memo.usersCreated.length > 4 ? tr(' 等', ' and others') : '')
        } else if (st.id === 'verify_live') {
          // --- 等待配置下发后再检查，失败仍可取回本次开户结果 ---
          await new Promise((r) => setTimeout(r, 900))
          if (!mountedRef.current) throw new Error(tr('已离开向导，停止校验', 'Setup closed. Verification stopped.'))
          const first = memo.usersCreated[0]
          if (!first) throw new Error(tr('未收到已开通的用户信息', 'No details received for the new account'))
          await verifyWizardClash(first.sub_token, memo.planTag, memo.createdInbounds)
          if (!mountedRef.current) throw new Error(tr('已离开向导，停止校验', 'Setup closed. Verification stopped.'))
          const check = await checkNetwork(selectedNodeId, undefined, memo.createdInbounds.map(inb => inb.ID))
            .then(result => networkSummary(result, memo.createdInbounds))
            .catch(() => ({ passed: false, status: 'warn' as const, message: tr('未收到网络诊断结果，请检查 Agent 版本和连接。', 'No network diagnostics received. Check the Agent version and connection.') }))
          if (!mountedRef.current) throw new Error(tr('已离开向导，停止校验', 'Setup closed. Verification stopped.'))
          setPostPortCheck(check)
          const summary = tr('首个账号的 Clash 订阅已包含本次 {0} 个入口', 'The first account\'s Clash subscription includes all {0} new entries', memo.createdInbounds.length)
          return check.passed ? summary : summary + tr('，入口网络状态仍需核对', '. Entry network status still needs verification.')
        }
        throw new Error(tr('无法识别的搭建步骤', 'Unknown setup step'))
      },
      setExecSteps,
    )

    resumeRef.current = async () => {
      setExecuting(true)
      setExecFailedStepId('')
      const failed = await resume()
      if (failed === undefined || !mountedRef.current) return
      setExecuting(false)
      if (failed) {
        setExecFailedStepId(failed.id)
        notify(tr('步骤「{0}」失败: {1}', 'Step “{0}” failed: {1}', failed.label, failed.error), 'err')
        return
      }
      resumeRef.current = null
      setExecDone(true)
      notify(tr('账号已创建，首个账号的 Clash 订阅入口已核对', 'Accounts created. Verified the first account\'s Clash subscription entries.'))
      await loadInventory()
    }
    await resumeRef.current()
  }

  // --- 离开失败步骤会丢失内存中的重试进度，但不会回滚已提交的资源 ---
  const leaveRun = async (next: () => void) => {
    if (executing) return
    if (execFailedStepId && !await confirm({
      title: tr('放弃本次重试进度？', 'Discard retry progress?'),
      message: tr('已创建的资源会保留。重新搭建可能产生重复资源，请先核对并保存已有账号信息。', 'Resources already created will remain. Starting over may create duplicates. Check and save existing account details first.'),
      confirmLabel: tr('放弃进度', 'Discard progress'),
      danger: true,
    })) return
    resumeRef.current = null
    setExecFailedStepId('')
    setExecSteps([])
    setExecDone(false)
    setDeliveredUsers([])
    next()
  }

  // ---- Dynamic Reactive Catgirl State Engine ----
  const catgirlState = useMemo((): {
    mood: CatgirlMood
    title: string
    message: string
    subtext?: string
  } => {
    if (stage === 0) {
      if (droolToolView === 'tcpfit') {
        return {
          mood: 'drool',
          title: tr('一键服务器网络加速！小白也能 1 分钟调出最佳速度～', 'Tune your server\'s network in a few clicks'),
          message: tr('选一台服务器，不想等就点「极速基础调优（3 秒）」，想实测口子并防机房限速就点「全面深度调优」，全程自动搞定！', 'Choose a server. For a quick start, select Basic tuning (3 seconds). To measure bandwidth and account for provider limits, select Full tuning.'),
          subtext: tr('首次加速会自动备份出厂状态，随时都能一键还原，放心点就好～', 'Original settings are backed up before the first run. You can restore them at any time.'),
        }
      }
      if (droolToolView === 'brutal') {
        return {
          mood: 'drool',
          title: tr('节点加速（S13 自适应 Brutal v2）！专治晚高峰丢包卡顿～', 'Node acceleration with S13 adaptive Brutal v2 for peak-hour packet loss'),
          message: tr('统一主力加速引擎，可选叠加「首包双发秒开」让网页打开更跟手！每台服务器首次填一下带宽（测过速可直接点采用），以后本机节点一键秒开，订阅不用改！', 'Use S13 with optional first-packet duplication for faster page loads. Enter each server\'s bandwidth once or use its measured speed. Enable acceleration per node without changing subscriptions.'),
          subtext: tr('多人一起用会自动公平分速，线路真堵死也会自动保护防断网～', 'Bandwidth is shared fairly, with automatic protection during severe congestion.'),
        }
      }
      if (hoveredPreset === 'tcpfit') {
        return {
          mood: 'drool',
          title: tr('想让服务器网速更稳更快？来一键调优服务器！', 'Want more consistent speeds? Try server tuning.'),
          message: tr('不用记任何命令和参数！支持「3 秒极速基础调优」和「全面深度调优（自动用全球公共节点实测带宽与限速拐点）」两种服务器级傻瓜模式！', 'No commands needed. Choose Basic tuning (3 seconds) or Full tuning, which uses public servers to measure bandwidth and find the rate limit threshold.'),
          subtext: tr('自动备份出厂状态，随时无损还原～', 'Original settings are saved automatically for rollback at any time.'),
        }
      }
      if (hoveredPreset === 'brutal') {
        return {
          mood: 'drool',
          title: tr('晚高峰 TCP 节点丢包卡顿？来给节点套 S13 加速！', 'TCP nodes slowing down at peak hours? Try S13 acceleration.'),
          message: tr('统一主力引擎 S13 自适应 TCP Brutal v2，可选开启内置「首包双发秒开」抢跑加速，无需纠结选哪套引擎，手机电脑订阅链接完全不用改！', 'S13 adaptive TCP Brutal v2 includes optional first-packet duplication. No need to change subscriptions on your phone or computer.'),
          subtext: tr('每台服务器填一次带宽就能一直用，多人共用也不互抢～', 'Set the bandwidth once per server. Multiple users can then share it fairly.'),
        }
      }
      if (hoveredPreset === 'custom') {
        return {
          mood: 'thinking',
          title: tr('想要自由排列组合？小喵陪你一步步定制！', 'Want more control? Let\'s customize your setup step by step.'),
          message: tr('进入 4 阶段自由积木向导后，可以任意组合多协议、双栈分流、链式落地、节点限额与多人发车套餐。', 'The four-step setup guide lets you combine protocols, IPv4 and IPv6 routing, chained exits, node quotas and shared plans.'),
          subtext: tr('每个阶段都会自动预填最优默认值，你只需修改想调整的地方即可。', 'Each step comes with recommended settings. Change only what you need.'),
        }
      }
      if (hoveredPreset) {
        const p = PRESETS.find((x) => x.id === hoveredPreset)
        if (p) {
          return {
            mood: 'drool',
            title: tr('哇！这个「{0}」超香的～', 'Great pick! “{0}” looks good.', p.title),
            message: p.catPitch,
            subtext: tr('已预选好默认积木：{0}', 'Preselected options: {0}', p.defaults.join(' · ')),
          }
        }
      }
      return {
        mood: 'welcome',
        title: tr('谁会用这份订阅？', 'Who will use this subscription?'),
        message: tr('自己用，一个账号就能在手机和电脑上导入。多人用，每个人都有单独的订阅、流量和到期时间。', 'For yourself, use one account on both phone and computer. For a group, each person gets their own subscription, data allowance and expiry date.'),
        subtext: tr('已有账号？可以在用户管理里查看订阅、续期或排查故障。', 'Already have an account? Go to Users to view subscriptions, renew or troubleshoot.'),
      }
    }

    if (stage === 1) {
      if (enablingLocal) {
        return {
          mood: 'working',
          title: tr('正在一键启用本机内置节点...', 'Enabling the built-in node…'),
          message: tr('主控正在本机同进程拉起内置 Agent 并建立本地连接，无需 SSH 执行命令，马上就绪！', 'The master is starting its built-in Agent and connecting locally. No SSH commands needed.'),
        }
      }
      if (preflighting || tuningBBR || checkingGate) {
        return {
          mood: 'working',
          title: tr('正在帮你的 VPS 做全身网络体检...', 'Checking your VPS network…'),
          message: tr('小喵正在检查双栈 IP、BBR 加速、空闲防冲突端口以及REALITY 域名兼容性，马上就好！', 'Checking IPv4 and IPv6, BBR, available ports and REALITY domain compatibility.'),
        }
      }
      if (pendingVps && vpsOnlineCheck && !vpsOnlineCheck.passed) {
        return {
          mood: 'error',
          title: tr('新服务器好像还没连上来哦，别慌！', 'The new server hasn\'t connected yet.'),
          message: vpsOnlineCheck.message,
          subtext: tr('确认在目标 VPS 执行了那行安装命令，并等待 5 秒后再点一次「检测新机器上线」。', 'Run the install command on the target VPS, wait 5 seconds, then select Check new server again.'),
        }
      }
      if ((nodes.length === 0 && !pendingVps) || (selectedNode && !selectedNode.online)) {
        if (selectedNode?.is_standalone && !selectedNode.online) {
          return {
            mood: 'alert',
            title: tr('本机节点「{0}」尚未启动哦～', 'Local node “{0}” has not started.', selectedNode.name),
            message: tr('点击下方「启动本机节点」，主控会在本机同进程直接拉起内置 Agent，无需 SSH 输命令！', 'Select Start local node below. The master runs the built-in Agent directly, without SSH.'),
            subtext: tr('启动后几秒内即可绿灯上线并自动完成环境体检。', 'It should come online in seconds and start the environment check.'),
          }
        }
        return {
          mood: 'error',
          title: selectedNode ? tr('服务器「{0}」当前离线啦！', 'Server “{0}” is offline.', selectedNode.name) : tr('还没有在线可用的服务器哦～', 'No servers are online yet.'),
          message: selectedNode
            ? tr('如果想直接在当前机器搭建，点右上角「一键启用本机节点」立刻上线；若要接入这台远程 VPS，请由主管理员重新获取安装命令后在服务器终端运行。', 'To use this machine, select Enable local node at the top right. To connect this remote VPS, ask the owner to generate a new install command and run it on the server.')
            : tr('如果要在当前安装面板的机器上直接搭节点，点一下「一键启用本机节点」免输命令立刻上线！也可以点「现场接入一台新 VPS」添加远程机器。', 'Select Enable local node to use this machine without any commands, or Add a new VPS to connect a remote server.'),
          subtext: tr('离线节点无法实时同步内核配置和拉起监听端口。', 'Offline nodes cannot sync core settings or start listening on ports.'),
        }
      }
      if (enableCFCDN && dnsCheck && !dnsCheck.passed) {
        return {
          mood: 'error',
          title: tr('Cloudflare 域名解析检查还没通过哦！', 'The Cloudflare DNS check hasn\'t passed yet.'),
          message: dnsCheck.message,
          subtext: tr('请核对域名 A/AAAA 记录与橙色小黄云代理状态，保存后等待 10–30 秒再点一次检查。', 'Check the A/AAAA records and orange cloud proxy status. Save, then wait 10–30 seconds before checking again.'),
        }
      }
      if (enableCFCDN && !dnsCheck) {
        return {
          mood: 'alert',
          title: tr('这里需要你去 Cloudflare 面板动一下小手！', 'This step needs a change in your Cloudflare dashboard.'),
          message: tr('请按下方说明添加解析并开启代理，填好域名后会自动检查。', 'Follow the instructions below to add a DNS record and enable proxying. The check starts when you enter the domain.'),
          subtext: tr('检测通过后我会帮你自动配上 Cloudflare 兼容端口与 WebSocket + TLS 路径。', 'Once verified, setup will choose a Cloudflare-compatible port and configure a WebSocket + TLS path.'),
        }
      }
      if (preflight?.env_checked && (!preflight.env.bbr_enabled || (preflight.env.rmem_max_bytes || 0) < 4 * 1024 * 1024)) {
        return {
          mood: 'alert',
          title: tr('检测到这台服务器还没做网络加速调优哦！', 'This server hasn\'t been tuned yet.'),
          message: tr('建议先一键调优一下：不想等待可以点体检卡里的「基础调优 (3秒)」，想深度优化带宽与防限速推荐点「全面调优」！', 'For a quick start, select Basic tuning (3 seconds) on the check panel. For detailed bandwidth and throttling checks, select Full tuning.'),
          subtext: tr('调优会自动备份出厂配置，随时可回滚；也可以跳过直接搭建节点。', 'The original settings are backed up automatically. You can roll back later or skip tuning and set up the node now.'),
        }
      }
      if (!preflight?.env_checked) {
        return {
          mood: 'thinking',
          title: tr('已选中「{0}」，点一下开始环境体检吧～', '“{0}” selected. Start the environment check.', selectedNode?.name || tr('本机', 'Local')),
          message: tr('体检会自动避开被占用的端口、识别双栈网络并测速挑出目标域名兼容性。', 'The check skips busy ports, detects IPv4 and IPv6, and tests target domain compatibility.'),
        }
      }
      return {
        mood: 'drool',
        title: tr('已收到「{0}」的环境信息', 'Environment details received from “{0}”', selectedNode?.name || tr('本机', 'Local')),
        message: tr('请核对推荐端口和手动设置的端口，提交前会再次检查配置是否冲突。', 'Review the suggested and custom ports. Setup checks for conflicts again before applying changes.'),
        subtext: tr('自用可直接开通，多人使用请先确认人数和额度。需要调整线路时可进入高级设置。', 'For personal use, start now. For groups, confirm the number of users and limits first. Open advanced settings to customize routes.'),
      }
    }

    if (stage === 2) {
      if (selectedProtos.length === 0) {
        return {
          mood: 'alert',
          title: tr('喵？至少要勾选 1 个协议才能搭建哦！', 'Select at least one protocol.'),
          message: tr('如果不确定选哪个，强烈推荐勾「VLESS-REALITY」或者「AnyTLS」（支持 Clash 和 Surge）。', 'If unsure, try VLESS-REALITY or AnyTLS (works with Clash and Surge).'),
        }
      }
      if (enableCFCDN && !cfDomain.trim()) {
        return {
          mood: 'alert',
          title: tr('套 Cloudflare CDN 还需要填你的域名哦！', 'Enter your domain to use Cloudflare CDN.'),
          message: tr('请填入已经解析到本机并开启橙云的域名，小喵会自动为你配置好 WebSocket + TLS。', 'Enter a domain pointing to this server with Cloudflare proxying enabled. Setup will configure WebSocket + TLS.'),
        }
      }
      if (enableChain && chainKind === 'external_uri' && (!chainExtUri.trim() || !parseExternalProxyURI(chainExtUri))) {
        return {
          mood: 'alert',
          title: chainExtUri.trim() ? tr('这条家宽代理链接格式有点怪怪的...', 'Check the format of the residential proxy URL.') : tr('请填入落地 SOCKS5 / HTTP 代理链接哦～', 'Enter a SOCKS5 or HTTP exit proxy URL.'),
          message: chainInputHint,
        }
      }
      if (enableChain && chainKind === 'vps' && !chainTargetNodeId) {
        return {
          mood: 'alert',
          title: tr('还没选择第 2 台落地 VPS 哦！', 'Select a second VPS as the exit.'),
          message: tr('请先在下方选定一台已纳管的落地服务器，或者切换到「外部家宽代理链接」模式。', 'Choose a managed exit server below, or switch to External residential proxy URL.'),
        }
      }
      return {
        mood: 'thinking',
        title: tr('已勾选 {0} 个协议，还要叠加什么增强积木吗？', '{0} protocols selected. Want any extras?', selectedProtos.length),
        message: tr('这里可以多选协议（比如 VLESS + Hysteria2 互补），也可以按需打开双栈分流、链式落地或节点月流量限额保护。', 'Combine protocols such as VLESS and Hysteria2, or add IPv4/IPv6 routing, an exit chain or a monthly data cap.'),
        subtext:
          selectedProtos.length === 1 && selectedProtos[0] === 'vless'
            ? tr('小喵小提示：如果你平时用 Surge 客户端，建议顺手多勾一个 AnyTLS 或 Trojan（因为 Surge 暂不支持 VLESS）。', 'Using Surge? Add AnyTLS or Trojan, as Surge doesn\'t currently support VLESS.')
            : tr('所有密钥、证书和防偷流量保护都会在后台全自动生成，不用自己填！', 'Keys, certificates and traffic protection are configured automatically.'),
      }
    }

    if (stage === 3) {
      if (userMode === 'solo' && !soloUsername.trim()) {
        return {
          mood: 'alert',
          title: tr('自用账号名还没填哦！', 'Choose a username for your account.'),
          message: tr('随便起个简短好记的英文或数字用户名（如 me、alice），填完就能立刻一键开跑。', 'Pick a short username with letters or numbers, such as me or alice. Then you\'re ready to start.'),
        }
      }
      if (userMode === 'batch' && (!batchPrefix.trim() || !Number.isInteger(Number(batchCount)) || Number(batchCount) < 1 || Number(batchCount) > 50)) {
        return {
          mood: 'alert',
          title: tr('批量账号前缀或人数还没设好哦！', 'Check the username prefix and number of users.'),
          message: tr('请填写账号前缀，人数应为 1 到 50 之间的整数。', 'Enter a username prefix and a whole number from 1 to 50.'),
        }
      }
      if (userMode === 'batch') {
        return {
          mood: 'thinking',
          title: tr('本次开通 {0} 个独立账号', 'Create {0} separate accounts', batchCount),
          message: tr('下面的流量、速度、连接数和有效期都按每人计算。开通后请把每个账号的二维码单独发给本人。', 'Data, speed, connection limits and validity apply to each person. Send each QR code only to its owner.'),
          subtext: tr('将自动生成 {0}01 ~ {1}{2}，遇到同名会自动顺延绝不冲突。', 'Usernames run from {0}01 to {1}{2}. Existing names are skipped.', batchPrefix || 'friend', batchPrefix || 'friend', String(batchCount).padStart(2, '0')),
        }
      }
      return {
        mood: 'drool',
        title: tr('最后一步啦！确认自用账号和分流规则就能起飞～', 'One last step! Confirm your account and routing rules.'),
        message: tr('请核对套餐和分流规则。流量与限速填 0 表示不限，留空无法开始搭建。', 'Review the plan and routing rules. Enter 0 for unlimited data or speed. Both fields are required.'),
      }
    }

    // Stage 4
    if (executing) {
      return {
        mood: 'working',
        title: tr('戴好护目镜全速施工中，请稍等几秒喵～', 'Setting things up. This may take a few seconds…'),
        message: tr('正在创建节点、绑定套餐和开通订阅，随后会核对首个账号的 Clash 订阅和入口网络状态。', 'Creating nodes, assigning plans and activating subscriptions, then checking the first account\'s Clash subscription and entry connection.'),
      }
    }
    if (execFailedStepId) {
      return {
        mood: 'error',
        title: tr('呜哇，施工遇到一点小卡顿，别慌！', 'Setup paused.'),
        message: tr('重试会跳过已确认的步骤。若请求中断，请先核对已创建的资源，避免重复操作。', 'Retry skips completed steps. If the request was interrupted, check what was created before trying again.'),
      }
    }
    if (execDone) {
      const onlyVless = deliveredProtos.length === 1 && deliveredProtos[0] === 'vless'
      if (postPortCheck && !postPortCheck.passed) {
        return {
          mood: 'alert',
          title: tr('订阅已生成，入口网络状态仍需核对', 'Subscription created. Check the entry connection.'),
          message: postPortCheck.message,
          subtext: tr('订阅内容校验通过不代表网络可用。请在节点管理中确认配置和运行状态。', 'A valid subscription doesn\'t guarantee connectivity. Check settings and status under Nodes.'),
        }
      }
      return {
        mood: 'celebrate',
        title: tr('大功告成喵！{0}！', 'All done! {0}!', deliveredUsers.length > 1 ? tr('全部 {0} 位成员的订阅都已出炉', 'Subscriptions ready for all {0} users', deliveredUsers.length) : tr('你的专属订阅和二维码已经就绪', 'Your subscription and QR code are ready')),
        message: tr('已核对首个账号的 Clash 订阅和入口网络状态。可扫码或选择客户端导入订阅。', 'Checked the first account\'s Clash subscription and entry connection. Scan the code or choose a client to import.'),
        subtext: onlyVless
          ? tr('本次仅创建了 VLESS 入口，面板的 Surge 订阅会跳过它。', 'Only VLESS entries were created. They will be omitted from Surge subscriptions.')
          : tr('随时可以点下方按钮跳去「用户管理 / 订阅界面」查看或续期，也能去「节点管理」随时微调。', 'Go to Users to view or renew subscriptions, or Nodes to adjust settings.'),
      }
    }
    return {
      mood: 'welcome',
      title: tr('准备就绪', 'Ready'),
      message: tr('点击开始即可自动编排全部步骤。', 'Select Start to run all steps automatically.'),
    }
  }, [
    stage,
    droolToolView,
    hoveredPreset,
    enablingLocal,
    preflighting,
    tuningBBR,
    checkingGate,
    nodes.length,
    pendingVps,
    vpsOnlineCheck,
    enableCFCDN,
    cfDomain,
    dnsCheck,
    preflight,
    selectedProtos,
    selectedNode,
    realitySni,
    enableChain,
    chainKind,
    chainTargetNodeId,
    chainExtUri,
    userMode,
    soloUsername,
    batchCount,
    batchPrefix,
    executing,
    execFailedStepId,
    execDone,
    deliveredProtos,
    deliveredUsers.length,
    postPortCheck,
  ])

  const deliveryLinks = useMemo(
    () => activeUser ? subscriptionLinks(activeUser, `W-UI-${activeUser.username}`) : null,
    [activeUser]
  )

  const shareLinks = (u: BatchUserResult) => [
    [tr('通用订阅（自动识别客户端）', 'Universal subscription (auto-detect client)'), 'auto', u.sub_url],
    ['Clash / Mihomo', 'clash', u.clash_url],
    ['Surge', 'surge', u.surge_url],
    ['sing-box', 'singbox', u.singbox_url],
    [tr('v2rayN / 小火箭 Base64', 'v2rayN / Shadowrocket Base64'), 'base64', u.base64_url],
  ] as const

  const formatShareMessage = (u: BatchUserResult) => {
    return [
      tr('【W-UI 专属节点订阅 · {0}】', '[W-UI node subscription · {0}]', u.username),
      ...shareLinks(u).filter(([, kind]) => canExport(availability, kind)).map(([label, , url]) => label + '　' + url),
      tr('自助查询门户：{0}  (账号: {1} / 初始密码: {2})', 'User portal: {0} (Username: {1} / Initial password: {2})', u.user_portal_url, u.username, u.password),
    ].join('\n')
  }

  const copyAllBatchTxt = () => {
    const txt = deliveredUsers.map((u, i) => `#${i + 1}\n${formatShareMessage(u)}`).join('\n\n')
    copyText(txt, tr('已复制全部 {0} 位成员的完整发车清单！', 'Copied account details for all {0} users!', deliveredUsers.length))
  }

  const exportBatchCSV = () => {
    const header = [tr('用户名', 'Username'), tr('初始密码', 'Initial password'), tr('通用订阅', 'Universal subscription'), tr('Clash订阅', 'Clash subscription'), tr('Surge订阅', 'Surge subscription'), tr('sing-box订阅', 'sing-box subscription'), tr('Base64订阅', 'Base64 subscription'), tr('亲友自助门户', 'User portal')]
    const esc = (v: string) => `"${String(v || '').replace(/"/g, '""')}"`
    const rows = deliveredUsers.map((u) =>
      [u.username, u.password, ...shareLinks(u).map(([, kind, url]) => canExport(availability, kind) ? url : ''), u.user_portal_url]
        .map(esc)
        .join(','),
    )
    const csv = '\uFEFF' + [header.map(esc).join(','), ...rows].join('\n')
    const ok = downloadBlob(csv, `w-ui-users-${new Date().toISOString().slice(0, 10)}.csv`, 'text/csv;charset=utf-8')
    if (!ok) return notify(tr('无法导出 CSV 清单，请重试', 'CSV export failed. Try again.'), 'err')
    notify(tr('已发起完整 CSV 清单下载', 'Full CSV download started'))
  }

  const presetButton = (p: typeof PRESETS[number]) => (
    <button
      key={p.id}
      type="button"
      onMouseEnter={() => setHoveredPreset(p.id)}
      onMouseLeave={() => setHoveredPreset(null)}
      onClick={() => applyPreset(p.id)}
      data-preset-card={p.id}
      className="m-card p-5 text-left flex flex-col justify-between gap-4 hover:border-[var(--m-rose)] transition group"
    >
      <div className="space-y-2.5">
        <div className="flex items-center justify-between gap-2">
          <div
            className="w-9 h-9 rounded-2xl flex items-center justify-center m-subtle"
            style={{ color: 'var(--m-rose)' }}
          >
            {p.icon}
          </div>
          <span className={`text-xs px-2.5 py-0.5 rounded-full font-semibold ${p.badgeClass}`}>
            {p.badge}
          </span>
        </div>
        <div>
          <div className="text-lg font-bold tracking-tight group-hover:underline">{p.title}</div>
          <p className="text-sm m-muted leading-relaxed mt-1 mb-0">{p.subtitle}</p>
        </div>
        <div className="flex flex-wrap gap-1.5 pt-1">
          {p.defaults.map((d) => (
            <span key={d} className="text-xs px-2 py-0.5 rounded-lg m-subtle m-muted">
              {d}
            </span>
          ))}
        </div>
      </div>
      <div
        className="inline-flex items-center justify-between pt-2 border-t m-border text-xs font-semibold"
        style={{ color: 'var(--m-cocoa)' }}
      >
        <span>{tr('选择服务器', 'Choose a server')}</span>
        <ArrowRight className="w-3.5 h-3.5 group-hover:translate-x-0.5 transition-transform" />
      </div>
    </button>
  )

  const stageSteps: Array<{ id: WizardStage; label: string }> = [
    { id: 0, label: tr('用途', 'Use case') },
    { id: 1, label: tr('服务器', 'Servers') },
    { id: 2, label: tr('线路选项', 'Route options') },
    { id: 3, label: userMode === 'batch' ? tr('人数和额度', 'Users and limits') : tr('账号设置', 'Account settings') },
    { id: 4, label: tr('获取订阅', 'Get subscription') },
  ]


  return (
    <div className="space-y-4">
      {/* Top Wizard Header & Stepper (dedicated header when inside Server Tuning or Node Brutal tool!) */}
      <div className="m-card px-4 py-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <DroolCatIcon size={24} />
          <div>
            <div className="text-sm font-bold tracking-tight flex items-center gap-2">
              {droolToolView === 'tcpfit'
                ? tr('流口水模式 · 一键服务器加速', 'Quick setup · Server tuning')
                : droolToolView === 'brutal'
                  ? tr('流口水模式 · 节点狂暴加速', 'Quick setup · Node acceleration')
                  : tr('流口水模式', 'Quick setup')}
              <span className="text-[10px] px-2 py-0.5 rounded-full m-rose-pill font-semibold">
                {droolToolView === 'tcpfit'
                  ? tr('服务器级调优', 'Server tuning')
                  : droolToolView === 'brutal'
                    ? tr('节点级优化', 'Node tuning')
                    : tr('快速开通', 'Quick setup')}
              </span>
            </div>
            <div className="text-[11px] m-muted">
              {droolToolView === 'tcpfit'
                ? tr('服务器内核网络调优 · 二选一自动提速 · 随时可还原出厂状态', 'Choose one of two server tuning options. Restore the original settings at any time.')
                : droolToolView === 'brutal'
                  ? tr('给 TCP 节点提速抗丢包 · 按服务器设一次带宽 · 手机电脑订阅零改动', 'Improve TCP performance on lossy links. Set bandwidth once per server. Existing subscriptions stay the same.')
                  : tr('先选用途，再选服务器。线路选项可以跳过。', 'Choose a use case, then a server. Route options are optional.')}
            </div>
          </div>
        </div>

        {droolToolView ? (
          <button
            type="button"
            data-drool-back-overview="true"
            onClick={() => {
              setDroolToolView(null)
              setStage(0)
            }}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-full m-cocoa text-xs font-semibold cursor-pointer hover:opacity-90"
          >
            <ArrowLeft className="w-3.5 h-3.5" />
            {tr('返回选场景总览', 'Back to use cases')}
          </button>
        ) : (
          <div className="flex items-center gap-1 overflow-x-auto no-scrollbar">
            {stageSteps.map((s) => {
              const active = stage === s.id
              const clickable = s.id <= stage && !executing
              return (
                <button
                  key={s.id}
                  type="button"
                  disabled={!clickable}
                  onClick={() => {
                    if (clickable && !active) void leaveRun(() => setStage(s.id))
                  }}
                  className={`px-2.5 py-1 rounded-full text-[11px] font-medium whitespace-nowrap transition-opacity cursor-pointer ${
                    active
                      ? 'm-cocoa shadow-sm'
                      : clickable
                        ? 'm-subtle hover:opacity-80'
                        : 'm-subtle m-muted opacity-55 cursor-not-allowed'
                  }`}
                >
                  {s.label}
                </button>
              )
            })}
          </div>
        )}

        <button
          type="button"
          disabled={executing}
          onClick={() => leaveRun(onExit)}
          className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-subtle text-xs font-medium hover:opacity-80 cursor-pointer"
        >
          <ArrowLeft className="w-3.5 h-3.5" />
          {tr('切回专业控制台', 'Back to the full panel')}
        </button>
      </div>

      {/* Reactive Catgirl Guide Mascot ("小喵导游") */}
      <CatgirlGuide
        mood={catgirlState.mood}
        title={catgirlState.title}
        message={catgirlState.message}
        subtext={catgirlState.subtext}
        action={
          droolToolView ? (
            <button
              type="button"
              onClick={() => {
                setDroolToolView(null)
                setStage(0)
              }}
              className="text-[11px] px-2.5 py-1 rounded-full m-card border m-border m-muted hover:opacity-80 cursor-pointer"
            >
              {tr('返回选场景总览', 'Back to use cases')}
            </button>
          ) : stage > 0 && !executing ? (
            <button
              type="button"
              onClick={() => leaveRun(() => setStage(0))}
              className="text-[11px] px-2.5 py-1 rounded-full m-card border m-border m-muted hover:opacity-80 cursor-pointer"
            >
              {tr('重新选场景', 'Change use case')}
            </button>
          ) : undefined
        }
      />

      {/* ============ STAGE 0B: PURE SERVER TUNING ACCELERATOR IN DROOL MODE ============ */}
      {stage === 0 && droolToolView === 'tcpfit' && (
        <DroolTcpFitSimple
          nodes={nodes}
          selectedNodeId={selectedNodeId}
          onSelectNode={setSelectedNodeId}
          onEnableLocal={canEnableLocal ? enableLocalNode : undefined}
          enablingLocal={enablingLocal}
          onOpenAdvanced={(n) => {
            setTcpFitModalTab('overview')
            setTcpFitModalNode(n)
          }}
          onUpdated={loadInventory}
          notify={notify}
        />
      )}

      {/* ============ STAGE 0C: DEDICATED NODE-LEVEL TCP BRUTAL OPTIMIZER IN DROOL MODE ============ */}
      {stage === 0 && droolToolView === 'brutal' && (
        <DroolBrutalSimple
          nodes={nodes}
          selectedNodeId={selectedNodeId}
          onSelectNode={setSelectedNodeId}
          onEnableLocal={canEnableLocal ? enableLocalNode : undefined}
          enablingLocal={enablingLocal}
          onOpenAdvanced={(n) => {
            setBrutalModalNodeId(n.id)
          }}
          onUpdated={loadInventory}
          notify={notify}
        />
      )}

      {/* ============ STAGE 0: 6 ONE-CLICK PRESETS + SERVER TUNING + NODE BRUTAL + CUSTOM BUILDER ============ */}
      {stage === 0 && !droolToolView && (
        <div className="space-y-4" onMouseLeave={() => setHoveredPreset(null)}>
          <div className="grid sm:grid-cols-2 gap-4">
            {PRESETS.filter(p => p.id === 'quick_vless' || p.id === 'multi_share').map(presetButton)}
          </div>
          <details className="m-card px-5 py-4">
            <summary className="cursor-pointer text-sm font-bold">{tr('更多开通方式 · Hysteria2、AnyTLS、中转、CDN', 'More setup options · Hysteria2, AnyTLS, relay, CDN')}</summary>
            <div className="grid md:grid-cols-2 xl:grid-cols-4 gap-3 pt-4">
              {PRESETS.filter(p => p.id !== 'quick_vless' && p.id !== 'multi_share').map(presetButton)}
            </div>
          </details>
          {owner && <a href="#settings/backup" className="inline-flex items-center gap-2 text-sm underline underline-offset-4">{tr('已有备份？从原主控迁入数据', 'Have a backup? Import data from another master')}</a>}

          {/* Dedicated Studios: Server Tuning (TCPFit) vs Node Optimization (TCP Brutal) vs Custom Builder */}
          <div className="grid grid-cols-1 lg:grid-cols-3 gap-4">
            <div
              data-preset-card="tcpfit"
              onMouseEnter={() => setHoveredPreset('tcpfit')}
              onMouseLeave={() => setHoveredPreset(null)}
              className="m-card p-5 flex flex-col justify-between gap-4"
            >
              <div className="flex items-start gap-3">
                <div className="w-10 h-10 rounded-2xl flex items-center justify-center shrink-0 m-teal-pill">
                  <Gauge className="w-5 h-5" />
                </div>
                <div className="min-w-0">
                  <div className="text-sm font-bold flex items-center gap-1.5 flex-wrap">
                    <span>{tr('一键服务器加速（TCPFit）', 'Server tuning (TCPFit)')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-semibold">{tr('服务器级调优', 'Server tuning')}</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    {tr('优化整机 BBR / FQ 队列与安全大缓冲，支持 3 秒基础调优或全自动实测防限速，随时无损还原。', 'Tune BBR, FQ and network buffers. Choose a 3-second basic setup or full automated testing for throttling. Restore the original settings at any time.')}
                  </div>
                </div>
              </div>
              <button
                type="button"
                data-drool-open-tcpfit="true"
                onClick={() => {
                  setHoveredPreset(null)
                  setDroolToolView('tcpfit')
                }}
                className="w-full px-4 py-2 rounded-xl m-cocoa text-xs font-semibold whitespace-nowrap inline-flex items-center justify-center gap-1.5 hover:opacity-90 cursor-pointer"
              >
                <Gauge className="w-3.5 h-3.5" />
                {tr('去服务器调优', 'Tune server')}
              </button>
            </div>

            <div
              data-preset-card="brutal"
              onMouseEnter={() => setHoveredPreset('brutal')}
              onMouseLeave={() => setHoveredPreset(null)}
              className="m-card p-5 flex flex-col justify-between gap-4"
            >
              <div className="flex items-start gap-3">
                <div className="w-10 h-10 rounded-2xl flex items-center justify-center shrink-0 m-rose-pill">
                  <Flame className="w-5 h-5" />
                </div>
                <div className="min-w-0">
                  <div className="text-sm font-bold flex items-center gap-1.5 flex-wrap">
                    <span>{tr('节点狂暴加速（S13 Brutal）', 'Node acceleration (S13 Brutal)')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-rose-pill font-semibold">{tr('融合首包秒开', 'Optional first-packet duplication')}</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    {tr('统一主力加速引擎！晚高峰抗丢包拉满网速，可选融合首包双发抢跑，每台机器填一次带宽即可长期共用。', 'Handle packet loss at peak hours and optionally duplicate initial packets. Configure shared bandwidth once per server.')}
                  </div>
                </div>
              </div>
              <button
                type="button"
                data-drool-open-brutal="true"
                onClick={() => {
                  setHoveredPreset(null)
                  setDroolToolView('brutal')
                }}
                className="w-full px-4 py-2 rounded-xl m-rose-pill text-xs font-bold whitespace-nowrap inline-flex items-center justify-center gap-1.5 hover:opacity-90 cursor-pointer"
              >
                <Flame className="w-3.5 h-3.5" />
                {tr('去节点狂暴加速', 'Set up node acceleration')}
              </button>
            </div>

            <div
              data-preset-card="custom"
              onMouseEnter={() => setHoveredPreset('custom')}
              onMouseLeave={() => setHoveredPreset(null)}
              className="m-card p-5 flex flex-col justify-between gap-4"
            >
              <div className="flex items-start gap-3">
                <div className="w-10 h-10 rounded-2xl flex items-center justify-center shrink-0 m-violet-pill">
                  <Wand2 className="w-5 h-5" />
                </div>
                <div className="min-w-0">
                  <div className="text-sm font-bold flex items-center gap-1.5 flex-wrap">
                    <span>{tr('4 阶段自由积木向导', 'Four-step setup wizard')}</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-violet-pill font-semibold">{tr('自由排列组合', 'Mix and match')}</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    {tr('选机器体检 → 多选协议 / 双栈 / 链式 / 限额 → 设多人发车 / 限流 / 分流 → 一键直出。', 'Check server → Pick protocols, IP versions, relay and limits → Set users, speed and routing → Create subscriptions.')}
                  </div>
                </div>
              </div>
              <button
                type="button"
                onClick={() => applyPreset('custom')}
                className="w-full px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold whitespace-nowrap inline-flex items-center justify-center gap-1.5 hover:opacity-90 cursor-pointer"
              >
                <Layers className="w-3.5 h-3.5" />
                {tr('自定义自由拼装', 'Custom setup')}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* ============ STAGE 1: PREP (SERVER + AUTO PREFLIGHT + HUMAN CHECK GATES) ============ */}
      {stage === 1 && (
        <div className="space-y-4">
          {/* 1A: Server Choice + Quick Onboard New VPS */}
          <div className="m-card p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Server className="w-4 h-4" style={{ color: 'var(--m-cocoa)' }} />
                <span className="text-sm font-bold">{userMode === 'solo' ? tr('选择自用服务器', 'Choose a personal server') : tr('选择多人共用的服务器', 'Choose a shared server')}</span>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {canEnableLocal && (
                  <button
                    type="button"
                    disabled={enablingLocal}
                    onClick={enableLocalNode}
                    data-drool-enable-local="true"
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-teal-pill text-xs font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                    {enablingLocal ? tr('正在启用本机...', 'Enabling local node…') : standaloneNode ? tr('启动本机节点', 'Start local node') : tr('一键启用本机节点', 'Enable local node')}
                  </button>
                )}
                <button
                  type="button"
                  onClick={() => setShowNewVpsBox((v) => !v)}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-80 cursor-pointer"
                >
                  <Plus className="w-3.5 h-3.5" />
                  {showNewVpsBox ? tr('收起接入新机器', 'Hide server setup') : tr('现场接入一台新 VPS', 'Add a new VPS')}
                </button>
              </div>
            </div>

            {loadingInit ? (
              <div className="text-xs m-muted py-4">{tr('正在读取可用服务器列表...', 'Loading available servers…')}</div>
            ) : nodes.length === 0 ? (
              <div className="p-5 rounded-xl m-subtle text-xs space-y-3">
                <div className="m-muted leading-relaxed">
                  {tr('当前面板还没有可用服务器。如果要在当前运行面板的这台机器上直接搭节点，点击下方按钮一键免命令启动本机节点即可；也可以接入远程 VPS。', 'No servers available. Enable the built-in node on this machine without running any commands, or connect a remote VPS.')}
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    disabled={enablingLocal}
                    onClick={enableLocalNode}
                    data-drool-empty-enable-local="true"
                    className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                  >
                    {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                    {enablingLocal ? tr('正在启用本机节点...', 'Enabling local node…') : tr('一键启用本机节点（推荐 · 免输命令）', 'Enable local node (recommended, no commands)')}
                  </button>
                  <button
                    type="button"
                    onClick={() => setShowNewVpsBox(true)}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl m-card border m-border font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    {tr('现场接入一台远程 VPS', 'Connect a remote VPS')}
                  </button>
                </div>
              </div>
            ) : (
              <div className="space-y-3">
                <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
                  {nodes.map((n) => {
                    const chosen = n.id === selectedNodeId
                    return (
                      <button
                        key={n.id}
                        type="button"
                        onClick={() => setSelectedNodeId(n.id)}
                        className={`p-3.5 rounded-2xl border text-left transition ${
                          chosen ? 'border-[var(--m-rose)] m-subtle' : 'm-border hover:opacity-90'
                        }`}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex items-center gap-2 font-semibold text-xs truncate">
                            <span
                              className={`w-2 h-2 rounded-full shrink-0 ${n.online ? 'bg-emerald-500' : 'bg-stone-400'}`}
                            />
                            <span className="truncate">{n.name}</span>
                            {n.is_standalone && (
                              <span className="text-[10px] px-1.5 py-0.5 rounded-md m-teal-pill">{tr('本机', 'Local')}</span>
                            )}
                          </div>
                          {chosen && <Check className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />}
                        </div>
                        <div className="mt-2 flex flex-wrap gap-1.5 text-[10px] m-muted font-mono">
                          <span>{n.public_ipv4 || n.public_host || tr('待上报 IP', 'Waiting for IP')}</span>
                          {n.has_ipv4 && <span className="px-1.5 py-0.2 rounded m-card border m-border">IPv4</span>}
                          {n.has_ipv6 && <span className="px-1.5 py-0.2 rounded m-teal-pill">{tr('IPv6 双栈', 'IPv6 dual stack')}</span>}
                        </div>
                      </button>
                    )
                  })}
                </div>
                {selectedNode && !selectedNode.online && (
                  <div className="p-3 rounded-xl m-subtle border m-border flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="m-muted">
                      {selectedNode.is_standalone
                        ? tr('本机节点「{0}」当前离线，点击右侧立即在本机同进程拉起。', 'Local node “{0}” is offline. Select the button on the right to start it on this machine.', selectedNode.name)
                        : tr('远程服务器「{0}」当前离线，{1}。', 'Remote server “{0}” is offline. {1}.', selectedNode.name, owner ? tr('可重新获取安装命令', 'Get a new install command') : tr('请联系主管理员重新获取安装命令', 'Ask the owner for a new install command'))}
                    </span>
                    {selectedNode.is_standalone ? (
                      <button
                        type="button"
                        disabled={enablingLocal}
                        onClick={enableLocalNode}
                        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                        {tr('启动本机节点', 'Start local node')}
                      </button>
                    ) : owner && (
                      <button
                        type="button"
                        disabled={fetchingOfflineCmd}
                        onClick={() => fetchOfflineVpsInstallCmd(selectedNode)}
                        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {fetchingOfflineCmd ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Terminal className="w-3.5 h-3.5" />}
                        {tr('获取「', 'Get install command for “')}{selectedNode.name}{tr('」安装命令', '”')}
                      </button>
                    )}
                  </div>
                )}
              </div>
            )}

            {/* Inline New VPS Onboarding + Online Check Gate */}
            {showNewVpsBox && (
              <div className="p-4 rounded-2xl border m-border m-subtle space-y-3 text-xs">
                <div className="font-semibold flex items-center gap-1.5">
                  <Sparkles className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
                  {tr('现场接入新 VPS（装完点一下检查，绿灯即连上）', 'Add a new VPS (check after installation. Green means connected.)')}
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                  <input
                    className="m-input"
                    placeholder={tr('给新机器起个名字 (如: 日本东京落地)', 'Name your new server (e.g. Tokyo exit)')}
                    value={newVpsName}
                    onChange={(e) => setNewVpsName(e.target.value)}
                  />
                  <SkinSelect
                    value={newVpsRegion}
                    onChange={setNewVpsRegion}
                    options={[
                      { value: 'US', label: tr('US 美国', 'US United States') },
                      { value: 'JP', label: tr('JP 日本', 'JP Japan') },
                      { value: 'SG', label: tr('SG 新加坡', 'SG Singapore') },
                      { value: 'HK', label: tr('HK 香港', 'HK Hong Kong') },
                      { value: 'GB', label: tr('GB 英国', 'GB United Kingdom') },
                      { value: 'DE', label: tr('DE 德国', 'DE Germany') },
                    ]}
                    className="w-full"
                    testId="drool-vps-region"
                  />
                  <button
                    type="button"
                    disabled={creatingVps}
                    onClick={createNewVps}
                    className="px-4 py-2 rounded-xl m-cocoa font-semibold hover:opacity-90 disabled:opacity-50"
                  >
                    {creatingVps ? tr('生成中...', 'Generating…') : tr('生成一键安装命令', 'Generate install command')}
                  </button>
                </div>

                {pendingVps && (
                  <div className="p-3 rounded-xl m-card border m-border space-y-2.5">
                    <div className="text-[11px] m-muted leading-relaxed">
                      {tr('1. 登录你的新 VPS 终端，直接粘贴运行这行安装命令（写入系统服务需管理员权限，命令已自动适配 root 与非 root 用户的 sudo 提权，无需手动加 sudo）：', '1. Paste this command into your new VPS terminal. Installing the system service requires administrator privileges. The command uses sudo automatically if needed.')}
                    </div>
                    <div className="flex items-center gap-2">
                      <code className="flex-1 text-[11px] font-mono p-2 rounded-lg m-subtle break-all">
                        {pendingVps.installCmd}
                      </code>
                      <button
                        type="button"
                        onClick={() => copyText(pendingVps.installCmd, tr('安装命令已复制', 'Install command copied'))}
                        className="px-3 py-2 rounded-lg m-subtle hover:opacity-80 shrink-0 inline-flex items-center gap-1"
                      >
                        <Copy className="w-3.5 h-3.5" /> {tr('复制', 'Copy')}
                      </button>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      <button
                        type="button"
                        disabled={!!checkingGate || preflighting || creatingVps}
                        onClick={checkPendingVpsOnline}
                        className="px-3.5 py-1.5 rounded-xl m-cocoa font-semibold inline-flex items-center gap-1.5"
                      >
                        {checkingGate === 'vps' ? (
                          <Loader2 className="w-3.5 h-3.5 animate-spin" />
                        ) : (
                          <RefreshCw className="w-3.5 h-3.5" />
                        )}
                        {tr('我装好了，点此检查上线', 'Installed. Check connection')}
                      </button>
                      {vpsOnlineCheck && (
                        <span
                          className={`text-[11px] font-medium ${
                            vpsOnlineCheck.passed ? 'text-emerald-600' : 'text-amber-600'
                          }`}
                        >
                          {vpsOnlineCheck.message}
                        </span>
                      )}
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>

          {/* 1B: Automatic Real Environment Preflight Card */}
          <div className="m-card p-5 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                <span className="text-sm font-bold">{tr('自动环境体检（真实探测，绝不瞎猜）', 'Automatic environment check')}</span>
              </div>
              <button
                type="button"
                disabled={!!checkingGate || preflighting || !selectedNodeId}
                onClick={() => runPreflight(selectedNodeId, true)}
                className="inline-flex items-center gap-1 px-3 py-1 rounded-full m-subtle text-[11px] font-medium hover:opacity-80"
              >
                <RefreshCw className={`w-3 h-3 ${preflighting ? 'animate-spin' : ''}`} />
                {tr('重新体检', 'Run check again')}
              </button>
            </div>

            {preflighting && !preflight ? (
              <div className="text-xs m-muted py-4 flex items-center gap-2">
                <Loader2 className="w-4 h-4 animate-spin" />
                {tr('正在检测双栈 IP、BBR 状态、空闲端口与目标域名兼容性...', 'Checking IP versions, BBR status, free ports and target domain compatibility…')}
              </div>
            ) : preflight ? (
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3 text-xs">
                {/* Network Stack */}
                <div className="p-3 rounded-xl m-subtle space-y-1">
                  <div className="text-[11px] m-muted">{tr('公网 IP 与双栈状态', 'Public IP and dual-stack status')}</div>
                  <div className="font-mono font-semibold truncate">
                    {preflight.node.public_ipv4 || preflight.node.public_host || tr('未检测到 IPv4', 'No IPv4 detected')}
                  </div>
                  <div className="text-[11px]" style={{ color: preflight.node.has_ipv6 ? 'var(--m-teal)' : 'var(--m-muted)' }}>
                    {preflight.node.has_ipv6 ? tr('IPv6 双栈已就绪 ({0})', 'IPv6 dual stack ready ({0})', preflight.node.public_ipv6) : tr('当前为纯 IPv4 机器', 'IPv4 only')}
                  </div>
                </div>

                {/* TCPFit Network Acceleration Card (suggests 3s Base Tune vs Full Auto Tune when untuned!) */}
                {(() => {
                  const rmemMB = Math.round((preflight.env.rmem_max_bytes || 0) / (1024 * 1024))
                  const isTuned = preflight.env.bbr_enabled && rmemMB >= 4
                  return (
                    <div className="p-3 rounded-xl m-subtle space-y-1.5">
                      <div className="text-[11px] m-muted">{tr('服务器网络加速 (TCPFit)', 'Server tuning (TCPFit)')}</div>
                      <div className="font-semibold flex items-center gap-1.5">
                        <span
                          className={`w-2 h-2 rounded-full ${isTuned ? 'bg-emerald-500' : 'bg-amber-500'}`}
                        />
                        {isTuned
                          ? tr('已加速 · BBR ({0}) · {1}MB', 'Tuned · BBR ({0}) · {1} MB', preflight.env.default_qdisc || 'fq', rmemMB)
                          : tr('尚未调优（建议一键加速）', 'Not tuned yet (tuning recommended)')}
                      </div>
                      {!isTuned ? (
                        <div className="space-y-1.5">
                          <div className="text-[10px] m-muted leading-snug">
                            {tr('不想等待选基础调优(3秒)，想深度优化选全面调优', 'Choose Basic for a quick 3-second tune-up or Full for deeper optimization.')}
                          </div>
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <button
                              type="button"
                              data-stage1-base-tune="true"
                              disabled={tuningBBR}
                              onClick={runBBRTune}
                              className="px-2 py-1 rounded-lg tcpfit-tab-btn text-[10px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                            >
                              {tuningBBR ? <Loader2 className="w-3 h-3 animate-spin" /> : <Zap className="w-3 h-3" />}
                              {tr('基础调优 (3秒)', 'Basic tuning (3 seconds)')}
                            </button>
                            {selectedNode && selectedNode.online && (
                              <button
                                type="button"
                                data-stage1-open-tcpfit="true"
                                onClick={() => setSimpleTcpFitModalNode(selectedNode)}
                                className="px-2 py-1 rounded-lg m-cocoa text-[10px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                              >
                                <Gauge className="w-3 h-3" />
                                {tr('全面调优 (推荐)', 'Full tuning (recommended)')}
                              </button>
                            )}
                          </div>
                        </div>
                      ) : (
                        <div className="flex items-center gap-1.5 flex-wrap">
                          {selectedNode && selectedNode.online && (
                            <button
                              type="button"
                              data-stage1-open-tcpfit="true"
                              onClick={() => setSimpleTcpFitModalNode(selectedNode)}
                              className="px-2.5 py-1 rounded-lg tcpfit-tab-btn text-[10px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                            >
                              <Gauge className="w-3 h-3" />
                              {tr('一键调优 / 测速', 'Tune / Speed test')}
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })()}

                {/* Free Ports + UFW Aware Status */}
                <div className="p-3 rounded-xl m-subtle space-y-1.5">
                  <div className="text-[11px] m-muted">{tr('当前选用的端口', 'Selected port')}</div>
                  <div className="font-mono font-semibold">
                    {selectedProtos.map((p) => `${p.toUpperCase()}:${ports[p] || tr('未填写', 'Not set')}`).join(' · ')}
                  </div>
                  <div className="text-xs m-muted" role="status">{portStatus}</div>
                </div>
                {selectedProtos.includes('vless') && (
                  <div className="p-3 rounded-xl m-subtle space-y-1">
                    <div className="text-xs m-muted">{tr('REALITY 目标域名', 'REALITY target domain')}</div>
                    <div className="font-mono font-semibold break-all">{realitySni}</div>
                    <div className="text-xs m-muted">{targetStatus}</div>
                  </div>
                )}
              </div>
            ) : null}
          </div>

          <div className="m-card p-5 space-y-3 text-sm">
            <div className="flex flex-wrap gap-2 items-center justify-between">
              <strong>{tr('网络与防火墙', 'Network and firewall')}</strong>
              {selectedNode && <NetworkButton node={selectedNode} reload={loadInventory} />}
            </div>
            {selectedNode && <PortManagement key={selectedNode.id} node={selectedNode} reload={loadInventory} />}
            <p className="m-muted text-xs">{activeFirewallLabel} · {selectedProtos.map(p => transports(p).join('/').toUpperCase() + ' ' + (ports[p] || tr('未填写', 'Not set'))).join('、')}</p>
            {selectedProtos.includes('hysteria2') && hy2PortHop.trim() && <p className="text-xs m-muted">{tr('云安全组还需核对 UDP 跳跃范围', 'Check that your cloud security group allows the UDP hopping range.')} {hy2PortHop}</p>}
            {preset !== 'cf_cdn_rescue' && (
              <button type="button" className="text-xs underline m-muted" onClick={() => {
                if (!enableCFCDN && !selectedProtos.includes('vmess')) setSelectedProtos(prev => [...prev, 'vmess'])
                setEnableCFCDN(!enableCFCDN)
              }}>{enableCFCDN ? tr('取消自有域名 CDN 配置', 'Remove custom CDN domain') : tr('使用自有域名的 Cloudflare CDN', 'Use my domain with Cloudflare CDN')}</button>
            )}
            {enableCFCDN && (
              <div
                className="p-4 rounded-2xl border space-y-3 text-xs"
                style={{ background: 'var(--m-violet-soft)', borderColor: 'var(--m-violet)' }}
              >
                <div className="font-bold flex items-center justify-between gap-2">
                  <span>{tr('自有域名 · Cloudflare 代理检查', 'Custom domain · Cloudflare proxy check')}</span>
                  {dnsCheck?.passed && (
                    <span className="px-2 py-0.5 rounded-full m-teal-pill text-[10px]">{tr('DNS 已命中 CF 橙云', 'DNS points to Cloudflare (proxied)')}</span>
                  )}
                </div>
                <ol className="list-decimal pl-5 space-y-1 leading-relaxed m-0">
                  <li>
                    {tr('登录 Cloudflare 面板 → 进入你的域名 →', 'Cloudflare dashboard → Choose your domain →')} <b>{tr('DNS 记录', 'DNS records')}</b> {tr('→ 添加一条', '→ Add an')} <code className="font-mono">A</code> {tr('记录指向当前 VPS IP：', 'record pointing to this VPS:')}
                    <code className="ml-1 px-1.5 py-0.5 rounded bg-black/10 font-mono font-bold">
                      {preflight?.node?.public_ipv4 || selectedNode?.public_ipv4 || tr('你的VPS公网IP', 'Your VPS public IP')}
                    </code>
                  </li>
                  <li>
                    {tr('确保该记录右侧的代理状态为', 'Set the record\'s proxy status to')} <b>{tr('橙色小黄云 (Proxied / 已代理)', 'Proxied (orange cloud)')}</b>{tr('，并在 SSL/TLS 页面设为', 'and set SSL/TLS mode to')} <b>{tr('Full（完全）', 'Full')}</b>。
                  </li>
                  <li>{tr('填写完整域名后自动核对解析和边缘证书。源站与云安全组需单独核对。', 'Enter the full domain to check DNS and the edge certificate. Check the origin and cloud security group separately.')}</li>
                </ol>
                <div className="grid grid-cols-1 sm:grid-cols-12 gap-2">
                  <input
                    className="m-input sm:col-span-6 font-mono"
                    placeholder={tr('填入你的 CF 域名，例如 cdn.example.com', 'Cloudflare domain, e.g. cdn.example.com')}
                    value={cfDomain}
                    onChange={(e) => {
                      setCfDomain(e.target.value)
                    }}
                    data-cf-domain-input="true"
                  />
                  <input
                    className="m-input sm:col-span-3 font-mono"
                    placeholder={tr('WS 路径，如 /w-cdn', 'WebSocket path, e.g. /w-cdn')}
                    value={cfPath}
                    onChange={(e) => setCfPath(e.target.value)}
                  />
                  <button
                    type="button"
                    disabled={!!checkingGate || preflighting || !selectedNodeId}
                    onClick={() => { setDnsCheck(null); setDnsRetry(v => v + 1) }}
                    data-check-gate="dns"
                    className="sm:col-span-3 px-3.5 py-2 rounded-xl m-cocoa font-semibold inline-flex items-center justify-center gap-1.5"
                  >
                    {!!cfDomain.trim() && !dnsCheck ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin" />
                    ) : (
                      <Globe className="w-3.5 h-3.5" />
                    )}
                    {tr('复查 DNS 与证书', 'Recheck DNS and certificate')}
                  </button>
                </div>
                {dnsCheck && (
                  <div
                    data-dns-check-status={dnsCheck.status}
                    className={`p-2.5 rounded-xl font-medium ${
                      dnsCheck.passed
                        ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                        : 'bg-amber-500/15 text-amber-800 dark:text-amber-200'
                    }`}
                  >
                    {dnsCheck.message}
                  </div>
                )}
              </div>
            )}
          </div>

          {userMode === 'solo' && quickLaunch && (
            <label className="m-card p-4 flex flex-wrap gap-3 items-center text-sm">
              <strong>{tr('自用账号名', 'Personal username')}</strong>
              <input className="m-input flex-1 min-w-0" value={soloUsername} onChange={e => editAccount({ name: e.target.value })} />
              <span className="m-muted">{tr('需要设置限速或到期日？请进入高级设置。', 'Need a speed limit or expiry date? Open advanced settings.')}</span>
            </label>
          )}
          {/* Stage 1 Bottom Action Bar */}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <button
              type="button"
              onClick={() => setStage(0)}
              className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium inline-flex items-center gap-1.5"
            >
              <ArrowLeft className="w-3.5 h-3.5" />
              {tr('返回选场景', 'Back to use cases')}
            </button>
            <div className="flex flex-wrap items-center gap-2.5">
              {quickLaunch && selectedNodeId > 0 && (
                <button
                  type="button"
                  disabled={preflighting || !!checkingGate || !selectedNode?.online || selectedNode.monitor_only}
                  onClick={userMode === 'batch' ? reviewQuota : startPipeline}
                  data-quick-launch="true"
                  className="skin-btn-rose px-5 py-2.5 rounded-xl text-xs font-bold shadow-sm inline-flex items-center gap-1.5 hover:opacity-90 cursor-pointer"
                >
                  <Play className="w-3.5 h-3.5" />
                  {userMode === 'batch' ? tr('下一步，设置人数和每人额度', 'Next: users and individual limits') : tr('开通自用订阅', 'Create personal subscription')}
                </button>
              )}
              <button
                type="button"
                disabled={!selectedNodeId}
                onClick={() => setStage(2)}
                data-next-stage="2"
                className="px-5 py-2.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 hover:opacity-90 disabled:opacity-50"
              >
                {tr('自选线路和高级设置', 'Customize routes and advanced settings')}
                <ArrowRight className="w-3.5 h-3.5" />
              </button>
            </div>
          </div>
        </div>
      )}

      {/* ============ STAGE 2: BUILD (PROTOCOLS + DUAL-STACK + CHAIN + NODE QUOTA) ============ */}
      {stage === 2 && (
        <div className="space-y-4">
          {/* 2A: Multi-Select Protocol Builder */}
          <div className="m-card p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-sm font-bold flex items-center gap-2">
                  <Radio className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                  {tr('第二步：勾选要部署的节点协议（可多选同时建）', 'Step 2: Select one or more node protocols')}
                </div>
                <div className="text-[11px] m-muted mt-0.5">
                  {tr('全部自动生成防碰撞端口、密钥和 5 年自签证书；你也可以直接微调端口号。', 'Setup generates available ports, keys and 5-year self-signed certificates. You can edit the ports.')}
                </div>
              </div>
              <input
                className="m-input w-48"
                placeholder={tr('节点名称前缀 (默认 {0})', 'Node name prefix (default: {0})', selectedNode?.name || 'W-UI')}
                value={nodeNamePrefix}
                onChange={(e) => setNodeNamePrefix(e.target.value)}
              />
            </div>

            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              {PRIMARY_PROTOS.map((p) => {
                const active = selectedProtos.includes(p.id)
                return (
                  <div
                    key={p.id}
                    className={`p-4 rounded-2xl border transition space-y-2.5 ${
                      active ? 'border-[var(--m-rose)] m-subtle' : 'm-border'
                    }`}
                  >
                    <label className="flex items-start justify-between gap-2 cursor-pointer">
                      <div className="space-y-1">
                        <div className="flex items-center gap-2">
                          <input
                            type="checkbox"
                            checked={active}
                            onChange={() => toggleProto(p.id)}
                            data-proto-toggle={p.id}
                          />
                          <span className="text-xs font-bold">{p.name}</span>
                          <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill">{p.tag}</span>
                        </div>
                        <div className="text-[11px] m-muted leading-relaxed">{p.desc}</div>
                      </div>
                    </label>

                    {active && (
                      <div className="pt-2 border-t m-border space-y-2 text-[11px]">
                        <div className="flex items-center justify-between gap-2">
                          <span className="m-muted">{p.id === 'hysteria2' ? tr('UDP 端口', 'UDP port') : tr('TCP 端口', 'TCP port')}</span>
                          <input
                            type="number"
                            className="m-input w-24 py-1 text-right font-mono"
                            min={1} max={65535}
                            value={portOverrides[p.id] ?? ports[p.id]}
                            onChange={(e) => editPort(p.id, e.target.value)}
                          />
                        </div>

                        {p.id === 'vless' && (
                          <div className="space-y-1.5">
                            <div className="flex items-center justify-between gap-2">
                              <span className="m-muted">{tr('REALITY 目标域名', 'REALITY target domain')}</span>
                              <input
                                className="m-input w-40 py-1 font-mono"
                                value={realitySni}
                                onChange={(e) => setRealitySni(e.target.value)}
                              />
                            </div>
                            <p role="status" className="m-muted text-xs">{targetStatus}</p>
                            {preflight?.sni_candidates && preflight.sni_candidates.length > 0 && (
                              <div className="flex flex-wrap gap-1">
                                {preflight.sni_candidates
                                  .filter((c) => !c.is_cloudflare && c.reachable && c.recommended)
                                  .slice(0, 3)
                                  .map((c) => (
                                    <button
                                      key={c.domain}
                                      type="button"
                                      onClick={() => setRealitySni(c.domain)}
                                      className={`px-2 py-0.5 rounded-full text-[10px] font-mono ${
                                        realitySni === c.domain ? 'm-cocoa' : 'm-card border m-border m-muted'
                                      }`}
                                    >
                                      {c.domain} ({c.rtt_ms}ms)
                                    </button>
                                  ))}
                              </div>
                            )}
                          </div>
                        )}

                        {(p.id === 'hysteria2' || p.id === 'anytls') && (
                          <div className="space-y-2">
                            <div>
                              <div className="flex items-center justify-between gap-1 mb-1">
                                <span className="m-muted">{tr('自有域名正规证书 (可选)', 'Certificate for your domain (optional)')}</span>
                                <span className="text-[10px] m-muted">{tr('留空=免域名自签SHA256', 'Leave blank for a self-signed SHA-256 certificate')}</span>
                              </div>
                              <input
                                className="m-input w-full py-1 font-mono"
                                disabled={!owner}
                                placeholder={owner ? tr('留空自动自签，填自有域名自动申请证书', 'Leave blank to self-sign or enter your domain to request a certificate automatically.') : tr('使用自签证书，自有域名请联系主管理员', 'Self-signed certificate. Contact the owner to use your domain.')}
                                value={tlsOwnDomain}
                                onChange={(e) => setTlsOwnDomain(e.target.value)}
                              />
                            </div>
                            {p.id === 'hysteria2' && (
                              <>
                                <label className="flex items-center justify-between cursor-pointer">
                                  <span className="m-muted">{tr('开启 Salamander 防识别混淆', 'Enable Salamander obfuscation')}</span>
                                  <input
                                    type="checkbox"
                                    checked={hy2UseObfs}
                                    onChange={(e) => setHy2UseObfs(e.target.checked)}
                                  />
                                </label>
                                <div className="flex items-center justify-between gap-2">
                                  <span className="m-muted">{tr('UDP 端口跳跃 (可选)', 'UDP port hopping (optional)')}</span>
                                  <input
                                    className="m-input w-32 py-1 font-mono"
                                    placeholder={tr('如 20000-20999', 'e.g. 20000-20999')}
                                    value={hy2PortHop}
                                    onChange={(e) => setHy2PortHop(e.target.value)}
                                  />
                                </div>
                              </>
                            )}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>

            {/* Collapsible More Protocols */}
            <div className="border-t m-border pt-3">
              <button
                type="button"
                onClick={() => setShowMoreProtos((v) => !v)}
                className="inline-flex items-center gap-1.5 text-xs font-medium m-muted hover:opacity-80"
              >
                {showMoreProtos ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
                {showMoreProtos ? tr('收起更多协议', 'Show fewer protocols') : tr('展开更多协议（Trojan / VMess / Shadowsocks / SOCKS5 / HTTP）', 'More protocols (Trojan / VMess / Shadowsocks / SOCKS5 / HTTP)')}
              </button>

              {showMoreProtos && (
                <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3 mt-3">
                  {EXTRA_PROTOS.map((p) => {
                    const active = selectedProtos.includes(p.id)
                    return (
                      <div
                        key={p.id}
                        className={`p-3.5 rounded-2xl border transition space-y-2 ${
                          active ? 'border-[var(--m-rose)] m-subtle' : 'm-border'
                        }`}
                      >
                        <label className="flex items-start gap-2 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={active}
                            onChange={() => toggleProto(p.id)}
                            data-proto-toggle={p.id}
                            className="mt-0.5"
                          />
                          <div>
                            <div className="flex items-center gap-1.5 text-xs font-bold">
                              <span>{p.name}</span>
                              <span className="text-[10px] px-1.5 py-0.2 rounded-full m-violet-pill font-medium">
                                {p.tag}
                              </span>
                            </div>
                            <div className="text-[11px] m-muted mt-0.5">{p.desc}</div>
                          </div>
                        </label>

                        {active && (
                          <div className="pt-2 border-t m-border space-y-1.5 text-[11px]">
                            <div className="flex items-center justify-between gap-2">
                              <span className="m-muted">{tr('监听端口', 'Listening port')}</span>
                              <input
                                type="number"
                                className="m-input w-24 py-1 text-right font-mono"
                                min={1} max={65535}
                                value={portOverrides[p.id] ?? ports[p.id]}
                                onChange={(e) => editPort(p.id, e.target.value)}
                              />
                            </div>
                            {p.id === 'ss2022' && (
                              <SkinSelect
                                value={ssMethod}
                                onChange={setSsMethod}
                                options={[
                                  { value: '2022-blake3-aes-128-gcm', label: tr('2022-blake3-aes-128-gcm (推荐)', '2022-blake3-aes-128-gcm (recommended)') },
                                  { value: '2022-blake3-aes-256-gcm', label: '2022-blake3-aes-256-gcm' },
                                  { value: 'aes-256-gcm', label: tr('aes-256-gcm (老旧客户端兼容)', 'aes-256-gcm (older clients)') },
                                  { value: 'chacha20-ietf-poly1305', label: 'chacha20-ietf-poly1305' },
                                ]}
                                size="sm"
                                className="w-full font-mono"
                                testId="drool-ss-method"
                              />
                            )}
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          </div>

          {/* 2B: Optional Enhancement Blocks (Dual-Stack / Chain Proxy / Node Monthly Quota) */}
          <div className="grid grid-cols-1 lg:grid-cols-3 gap-4 text-xs">
            {/* Dual-Stack Entry / Exit Split */}
            <div className="m-card p-4 space-y-3">
              <label className="flex items-center justify-between cursor-pointer">
                <div className="font-bold flex items-center gap-1.5">
                  <Globe className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                  {tr('双栈入/出口分流', 'Dual-stack entry and exit routing')}
                  {preflight?.node?.has_ipv6 && (
                    <span className="text-[10px] px-1.5 py-0.5 rounded-full m-teal-pill">{tr('已检出双栈', 'Dual stack detected')}</span>
                  )}
                </div>
                <input
                  type="checkbox"
                  checked={enableDualStackOpt}
                  onChange={(e) => setEnableDualStackOpt(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                {tr('典型玩法：入口走优化的 IPv4 线路，出口走干净的 IPv6 落地访问网站，自动容灾回退。', 'For example, use IPv4 on a faster entry route and IPv6 to reach websites, with automatic fallback.')}
              </p>
              {enableDualStackOpt && (
                <div className="space-y-2 pt-2 border-t m-border">
                  <div className="flex flex-wrap gap-1.5">
                    <button
                      type="button"
                      onClick={() => {
                        setEntryIpMode('dual_prefer_v4')
                        setExitIpMode('dual_prefer_v6')
                      }}
                      className="px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-medium"
                    >
                      {tr('V4 入口 + V6 干净出口', 'IPv4 entry + IPv6 exit')}
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setEntryIpMode('dual_prefer_v4')
                        setExitIpMode('dual_prefer_v4')
                      }}
                      className="px-2.5 py-1 rounded-lg m-subtle text-[11px]"
                    >
                      {tr('默认双栈优先 V4', 'Dual stack, prefer IPv4 by default')}
                    </button>
                  </div>
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <div className="text-[10px] m-muted mb-1">{tr('入口 IP 策略', 'Entry IP preference')}</div>
                      <SkinSelect
                        value={entryIpMode}
                        onChange={setEntryIpMode}
                        options={[
                          { value: 'dual_prefer_v4', label: tr('双栈优先 V4', 'Dual stack, prefer IPv4') },
                          { value: 'dual_prefer_v6', label: tr('双栈优先 V6', 'Dual stack, prefer IPv6') },
                          { value: 'ipv4_only', label: tr('仅 IPv4', 'IPv4 only') },
                          { value: 'ipv6_only', label: tr('仅 IPv6', 'IPv6 only') },
                        ]}
                        size="sm"
                        className="w-full"
                        testId="drool-entry-ip"
                      />
                    </div>
                    <div>
                      <div className="text-[10px] m-muted mb-1">{tr('出口 IP 策略', 'Exit IP preference')}</div>
                      <SkinSelect
                        value={exitIpMode}
                        onChange={setExitIpMode}
                        options={[
                          { value: 'dual_prefer_v4', label: tr('双栈优先 V4', 'Dual stack, prefer IPv4') },
                          { value: 'dual_prefer_v6', label: tr('双栈优先 V6', 'Dual stack, prefer IPv6') },
                          { value: 'ipv4_only', label: tr('仅 IPv4', 'IPv4 only') },
                          { value: 'ipv6_only', label: tr('仅 IPv6', 'IPv6 only') },
                        ]}
                        size="sm"
                        className="w-full"
                        testId="drool-exit-ip"
                      />
                    </div>
                  </div>
                </div>
              )}
            </div>

            {/* Chain Proxy / Residential SOCKS5-HTTP */}
            <div className="m-card p-4 space-y-3">
              <label className="flex items-center justify-between cursor-pointer">
                <div className="font-bold flex items-center gap-1.5">
                  <GitFork className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />
                  {tr('链式代理 / 接家宽 IP', 'Proxy chain / Residential IP')}
                </div>
                <input
                  type="checkbox"
                  checked={enableChain}
                  onChange={(e) => setEnableChain(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                {tr('每个选中的协议入口都会绑定同一个出口，可选另一台服务器或外部 SOCKS5 / HTTP 代理。混编的外部订阅保持原配置。', 'All selected protocols share one exit. Choose another server or an external SOCKS5 or HTTP proxy. External subscriptions keep their own settings.')}
              </p>
              {enableChain && (
                <div className="space-y-2 pt-2 border-t m-border">
                  <div className="flex gap-1.5">
                    <button
                      type="button"
                      onClick={() => setChainKind('external_uri')}
                      className={`flex-1 py-1 rounded-lg text-[11px] font-medium ${
                        chainKind === 'external_uri' ? 'm-cocoa' : 'm-subtle m-muted'
                      }`}
                    >
                      {tr('接 SOCKS5 / HTTP 家宽', 'SOCKS5 / HTTP residential proxy')}
                    </button>
                    <button
                      type="button"
                      onClick={() => setChainKind('vps')}
                      className={`flex-1 py-1 rounded-lg text-[11px] font-medium ${
                        chainKind === 'vps' ? 'm-cocoa' : 'm-subtle m-muted'
                      }`}
                    >
                      {tr('串第 2 台 VPS (', 'Chain a second VPS (')}{otherNodes.length})
                    </button>
                  </div>
                  <input
                    className="m-input w-full"
                    placeholder={selectedProtos.length > 1 ? tr('链路名称（自动附加协议名）', 'Chain name (protocol added automatically)') : tr('链路显示名称', 'Chain display name')}
                    value={chainDisplayName}
                    onChange={(e) => setChainDisplayName(e.target.value)}
                  />
                  {chainKind === 'external_uri' ? (
                    <input
                      className="m-input w-full font-mono"
                      placeholder={tr('粘贴 SOCKS5 或 HTTP 代理链接', 'Paste a SOCKS5 or HTTP proxy URL')}
                      type="password"
                      autoComplete="new-password"
                      value={chainExtUri}
                      onChange={(e) => setChainExtUri(e.target.value)}
                    />
                  ) : otherNodes.length > 0 ? (
                    <SkinSelect
                      value={chainTargetNodeId}
                      onChange={(v) => setChainTargetNodeId(Number(v))}
                      options={[
                        { value: 0, label: tr('请选择落地 VPS...', 'Choose an exit VPS…') },
                        ...otherNodes.map((n) => ({
                          value: n.id,
                          label: `${n.name} (${n.online ? tr('在线', 'Online') : tr('离线', 'Offline')})`,
                        })),
                      ]}
                      className="w-full"
                      testId="drool-chain-node"
                    />
                  ) : (
                    <div className="text-[11px] text-amber-600">
                      {tr('目前面板只有 1 台机器，可返回第一步点击「现场接入一台新 VPS」。', 'Only one server is available. Go back to step 1 and select Add a new VPS.')}
                    </div>
                  )}
                </div>
              )}
            </div>

            {/* Node Monthly Traffic Quota Protection */}
            <div className="m-card p-4 space-y-3">
              <label className="flex items-center justify-between cursor-pointer">
                <div className="font-bold flex items-center gap-1.5">
                  <Gauge className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
                  {tr('节点月流量配额保护', 'Monthly data allowance monitoring')}
                </div>
                <input
                  type="checkbox"
                  checked={enableNodeQuota}
                  onChange={(e) => setEnableNodeQuota(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                {tr('防止 VPS 跑超商家月流量包被停机或扣天价超额账单，设好上限与重置日自动监控。', 'Set the monthly allowance and reset day to track usage and avoid unexpected charges or suspension.')}
              </p>
              {enableNodeQuota && (
                <div className="space-y-2 pt-2 border-t m-border">
                  <div className="flex flex-wrap gap-1.5">
                    {[500, 1000, 2000, 4000].map((gb) => (
                      <button
                        key={gb}
                        type="button"
                        onClick={() => setNodeQuotaGB(String(gb))}
                        className={`px-2.5 py-1 rounded-lg text-[11px] font-medium ${
                          nodeQuotaGB === String(gb) ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {gb} GB
                      </button>
                    ))}
                  </div>
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <div className="text-[10px] m-muted mb-1">{tr('自定义月流量 (GB)', 'Custom monthly allowance (GB)')}</div>
                      <input
                        type="number"
                        min={0}
                        step="any"
                        className="m-input w-full font-mono"
                        value={nodeQuotaGB}
                        onChange={(e) => setNodeQuotaGB(e.target.value)}
                      />
                    </div>
                    <div>
                      <div className="text-[10px] m-muted mb-1">{tr('每月重置日 (1~28)', 'Monthly reset day (1–28)')}</div>
                      <input
                        type="number"
                        min={1}
                        max={28}
                        className="m-input w-full font-mono"
                        value={nodeResetDay}
                        onChange={(e) => setNodeResetDay(e.target.value)}
                      />
                    </div>
                  </div>
                </div>
              )}
            </div>
          </div>

          <div className="flex items-center justify-between gap-3">
            <button
              type="button"
              onClick={() => setStage(1)}
              className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium inline-flex items-center gap-1.5"
            >
              <ArrowLeft className="w-3.5 h-3.5" />
              {tr('上一步：机器与体检', 'Back: server and checks')}
            </button>
            <button
              type="button"
              disabled={!selectedProtos.length || preflighting || !!checkingGate}
              onClick={reviewQuota}
              data-next-stage="3"
              className="px-5 py-2.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 hover:opacity-90 disabled:opacity-50"
            >
              {tr('下一步：人数、限流与分流规则', 'Next: users, speed limits and routing')}
              <ArrowRight className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      )}

      {/* ============ STAGE 3: DISTRIBUTE (SOLO vs MULTI-USER + PLAN LIMITS + RULES) ============ */}
      {stage === 3 && (
        <div className="space-y-4">
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            {/* 3A: Solo vs Multi-User Batch */}
            <div className="lg:col-span-5 m-card p-5 space-y-4 text-xs">
              <div className="font-bold text-sm flex items-center gap-2">
                <Users className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                {tr('账号类型', 'Account type')}
              </div>

              <div className="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  onClick={() => setUserMode('solo')}
                  data-user-mode="solo"
                  className={`p-3 rounded-2xl border text-left transition ${
                    userMode === 'solo' ? 'border-[var(--m-rose)] m-subtle' : 'm-border'
                  }`}
                >
                  <div className="font-bold">{tr('单人自用', 'Personal use')}</div>
                  <div className="text-[11px] m-muted mt-0.5">{tr('开 1 个独立账号，最简单直接', 'One account for yourself')}</div>
                </button>
                <button
                  type="button"
                  onClick={() => setUserMode('batch')}
                  data-user-mode="batch"
                  className={`p-3 rounded-2xl border text-left transition ${
                    userMode === 'batch' ? 'border-[var(--m-rose)] m-subtle' : 'm-border'
                  }`}
                >
                  <div className="font-bold">{tr('多人使用', 'Group use')}</div>
                  <div className="text-[11px] m-muted mt-0.5">{tr('每人一个账号，分别计算用量', 'Separate accounts with individual usage tracking')}</div>
                </button>
              </div>

              {userMode === 'solo' ? (
                <div className="space-y-3">
                  <div>
                    <label className="block m-muted mb-1">{tr('自用账号名', 'Personal username')}</label>
                    <input
                      className="m-input w-full font-mono"
                      value={soloUsername}
                      onChange={(e) => editAccount({ name: e.target.value })}
                      placeholder={tr('例如 me 或 mynode', 'e.g. me or mynode')}
                    />
                  </div>
                </div>
              ) : (
                <div className="space-y-3">
                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <label className="m-muted">{tr('开户人数 N (1 ~ 50 人)', 'Number of users (1–50)')}</label>
                      <span className="font-bold font-mono" style={{ color: 'var(--m-rose)' }}>
                        {batchCount} {tr('人', 'users')}
                      </span>
                    </div>
                    <div className="flex items-center gap-2">
                      <input
                        type="range"
                        min={2}
                        max={20}
                        value={Math.min(20, Number(batchCount))}
                        onChange={(e) => setBatchCount(e.target.value)}
                        className="flex-1"
                      />
                      <input
                        type="number"
                        min={1}
                        max={50}
                        data-batch-count="true"
                        className="m-input w-20 text-center font-mono"
                        value={batchCount}
                        onChange={(e) => setBatchCount(e.target.value)}
                      />
                    </div>
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('批量账号前缀', 'Username prefix')}</label>
                    <input
                      className="m-input w-full font-mono"
                      value={batchPrefix}
                      onChange={(e) => editAccount({ name: e.target.value })}
                      placeholder={tr('如 friend', 'e.g. friend')}
                    />
                    <div className="text-[11px] m-muted mt-1">
                      {tr('将自动生成：', 'Generated usernames:')}<code className="font-mono">{batchPrefix || 'friend'}01</code> ~{' '}
                      <code className="font-mono">
                        {batchPrefix || 'friend'}
                        {String(batchCount).padStart(2, '0')}
                      </code>
                    </div>
                  </div>
                </div>
              )}

              <div>
                <label className="block m-muted mb-1">{tr('自动创建的套餐名称', 'New plan name')}</label>
                <input
                  className="m-input w-full"
                  value={planName}
                  onChange={(e) => editAccount({ planName: e.target.value })}
                />
              </div>
            </div>

            {/* 3B: Plan Limits Quick Chips */}
            <div className="lg:col-span-7 m-card p-5 space-y-4 text-xs">
              <div className="font-bold text-sm flex items-center gap-2">
                <Shield className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                {userMode === 'batch' ? tr('每个人的额度和使用期限', 'Limits and validity per user') : tr('我的使用额度', 'My limits')}
              </div>

              {/* Monthly Traffic */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">{tr('每人每月可用流量', 'Monthly data per user')}</span>
                  <span className="font-mono font-semibold">{Number(trafficGB) > 0 ? `${trafficGB} GB` : trafficGB && Number(trafficGB) === 0 ? tr('不限流量', 'Unlimited traffic') : tr('请检查额度', 'Check the allowance')}</span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  {[0, 50, 100, 200, 500].map((v) => (
                    <button
                      key={v}
                      type="button"
                      onClick={() => editAccount({ trafficGB: String(v) })}
                      className={`px-3 py-1 rounded-full font-medium ${
                        trafficGB === String(v) ? 'm-cocoa' : 'm-subtle m-muted hover:opacity-80'
                      }`}
                    >
                      {v === 0 ? tr('不限', 'Unlimited') : `${v} GB`}
                    </button>
                  ))}
                  <input
                    type="number"
                    min={0}
                    step="any"
                    className="m-input w-24 py-1 font-mono"
                    placeholder={tr('自定义 GB', 'Custom GB')}
                    value={trafficGB}
                    onChange={(e) => editAccount({ trafficGB: e.target.value })}
                  />
                </div>
              </div>

              {/* Speed Limit */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">{tr('每人平滑限速（防止单人跑满带宽）', 'Per-user speed limit (share bandwidth more evenly)')}</span>
                  <span className="font-mono font-semibold">{Number(speedMbps) > 0 ? `${speedMbps} Mbps` : speedMbps && Number(speedMbps) === 0 ? tr('不限速', 'No speed limit') : tr('请检查限速', 'Check the speed limit')}</span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  {[0, 50, 100, 200, 500].map((v) => (
                    <button
                      key={v}
                      type="button"
                      onClick={() => editAccount({ speedMbps: String(v) })}
                      className={`px-3 py-1 rounded-full font-medium ${
                        speedMbps === String(v) ? 'm-cocoa' : 'm-subtle m-muted hover:opacity-80'
                      }`}
                    >
                      {v === 0 ? tr('不限速', 'No speed limit') : `${v} Mbps`}
                    </button>
                  ))}
                  <input
                    type="number"
                    min={0}
                    step="any"
                    className="m-input w-24 py-1 font-mono"
                    placeholder={tr('自定义 M', 'Custom Mbps')}
                    value={speedMbps}
                    onChange={(e) => editAccount({ speedMbps: e.target.value })}
                  />
                </div>
              </div>

              {/* Online IP Limit & Max Connections */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="m-muted">{tr('同时在线 IP 上限 (60s)', 'Concurrent IP limit (60 s)')}</span>
                    <span className="font-mono font-semibold">{maxOnlineIPs > 0 ? tr('{0} 台', '{0} devices', maxOnlineIPs) : tr('不限', 'Unlimited')}</span>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {[0, 2, 3, 5].map((v) => (
                      <button
                        key={v}
                        type="button"
                        onClick={() => editAccount({ maxOnlineIPs: v })}
                        className={`px-2.5 py-1 rounded-full font-medium ${
                          maxOnlineIPs === v ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {v === 0 ? tr('不限', 'Unlimited') : tr('{0} 台', '{0} devices', v)}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="m-muted">{tr('最大并发连接数', 'Max concurrent connections')}</span>
                    <span className="font-mono font-semibold">{maxConnections > 0 ? `${maxConnections}` : tr('不限', 'Unlimited')}</span>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {[0, 100, 200, 500].map((v) => (
                      <button
                        key={v}
                        type="button"
                        onClick={() => editAccount({ maxConnections: v })}
                        className={`px-2.5 py-1 rounded-full font-medium ${
                          maxConnections === v ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {v === 0 ? tr('不限', 'Unlimited') : `${v}`}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

              {/* Expire Days */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">{tr('账号有效期', 'Account validity')}</span>
                  <span className="font-mono font-semibold">{expireDays > 0 ? tr('{0} 天', '{0} days', expireDays) : tr('永久有效', 'Never expires')}</span>
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {[
                    { v: 0, l: tr('永久', 'Permanent') },
                    { v: 30, l: tr('30 天', '30 days') },
                    { v: 90, l: tr('90 天', '90 days') },
                    { v: 365, l: tr('365 天', '365 days') },
                  ].map((o) => (
                    <button
                      key={o.v}
                      type="button"
                      onClick={() => editAccount({ expireDays: o.v })}
                      className={`px-3 py-1 rounded-full font-medium ${
                        expireDays === o.v ? 'm-cocoa' : 'm-subtle m-muted'
                      }`}
                    >
                      {o.l}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </div>

          {/* 3C: Upstream GitHub Rule-Set & Optional External Airport Mixing */}
          <div className="m-card p-5 space-y-3 text-xs">
            <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
              <div className="space-y-2">
                <div className="font-bold">{tr('高星开源自动更新分流规则（国内直连 / AI / 流媒体）', 'Auto-updating open-source rules (direct, AI, streaming)')}</div>
                <div className="flex flex-wrap gap-2">
                  {[
                    { id: 'metacubex_official', label: tr('MetaCubeX 官方二进制规则（推荐）', 'Official MetaCubeX binary rules (recommended)') },
                    { id: 'blackmatrix7', label: tr('blackmatrix7 精细分流（已归档）', 'blackmatrix7 detailed routing (archived)') },
                    { id: 'loyalsoldier', label: tr('Loyalsoldier 经典规则', 'Loyalsoldier classic rules') },
                  ].map((r) => (
                    <button
                      key={r.id}
                      type="button"
                      onClick={() => setRuleSource(r.id as any)}
                      className={`px-3 py-1.5 rounded-xl font-medium ${
                        ruleSource === r.id ? 'm-cocoa' : 'm-subtle m-muted'
                      }`}
                    >
                      {r.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="space-y-2">
                <label className="flex items-center justify-between cursor-pointer font-bold">
                  <span>{tr('顺便混编一条备用机场订阅（可选）', 'Include a backup subscription (optional)')}</span>
                  <input
                    type="checkbox"
                    checked={enableExtSub}
                    onChange={(e) => setEnableExtSub(e.target.checked)}
                  />
                </label>
                {enableExtSub && (
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                    <input
                      className="m-input"
                      placeholder={tr('机场备注名', 'Provider nickname')}
                      value={extSubName}
                      onChange={(e) => setExtSubName(e.target.value)}
                    />
                    <input
                      className="m-input sm:col-span-2 font-mono"
                      type="password"
                      autoComplete="new-password"
                      placeholder={tr('粘贴 https:// 订阅链接或单条节点链接', 'Paste an https:// subscription URL or a single node link')}
                      value={extSubUrl}
                      onChange={(e) => setExtSubUrl(e.target.value)}
                    />
                  </div>
                )}
              </div>
            </div>
          </div>

          {/* Stage 3 Bottom Action Bar */}
          <div className="flex items-center justify-between gap-3">
            <button
              type="button"
              onClick={() => setStage(2)}
              className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium inline-flex items-center gap-1.5"
            >
              <ArrowLeft className="w-3.5 h-3.5" />
              {tr('上一步：修改协议', 'Back: edit protocols')}
            </button>
            <button
              type="button"
              disabled={preflighting || !!checkingGate}
              onClick={startPipeline}
              data-start-build="true"
              className="skin-btn-rose px-6 py-2.5 rounded-xl text-xs font-bold shadow-md inline-flex items-center gap-2 hover:opacity-90 cursor-pointer"
            >
              <Play className="w-4 h-4" />
              {userMode === 'batch' ? tr('开通 {0} 个独立账号', 'Create {0} separate accounts', batchCount) : tr('开通自用订阅', 'Create personal subscription')}
            </button>
          </div>
        </div>
      )}

      {/* ============ STAGE 4: LIVE ORCHESTRATOR + OFFLINE QR & ALL-CLIENT DELIVERY ============ */}
      {stage === 4 && (
        <div className="space-y-4">
          {/* Step-by-Step Live Execution Timeline */}
          <div className="m-card p-5 space-y-3">
            <div className="flex items-center justify-between gap-2">
              <div className="text-sm font-bold flex items-center gap-2">
                {executing ? (
                  <Loader2 className="w-4 h-4 animate-spin" style={{ color: 'var(--m-teal)' }} />
                ) : execDone ? (
                  <CheckCircle2 className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                ) : (
                  <AlertTriangle className="w-4 h-4 text-red-500" />
                )}
                {tr('自动编排施工进度', 'Setup progress')}
              </div>
              {execFailedStepId && !executing && (
                <button
                  type="button"
                  onClick={() => resumeRef.current?.()}
                  className="px-3.5 py-1.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5"
                >
                  <RotateCcw className="w-3.5 h-3.5" />
                  {tr('重试失败步骤', 'Retry failed steps')}
                </button>
              )}
            </div>

            <div className="space-y-2 text-xs">
              {execSteps.map((st, idx) => (
                <div
                  key={st.id}
                  data-exec-step={st.id}
                  data-exec-status={st.status}
                  className="p-3 rounded-xl m-subtle flex items-start justify-between gap-3"
                >
                  <div className="flex items-start gap-2.5">
                    <span className="mt-0.5 shrink-0">
                      {st.status === 'done' && <CheckCircle2 className="w-4 h-4 text-emerald-600" />}
                      {st.status === 'running' && <Loader2 className="w-4 h-4 animate-spin text-amber-600" />}
                      {st.status === 'error' && <AlertTriangle className="w-4 h-4 text-red-600" />}
                      {st.status === 'pending' && (
                        <span className="inline-flex w-4 h-4 rounded-full border m-border items-center justify-center text-[10px] m-muted">
                          {idx + 1}
                        </span>
                      )}
                    </span>
                    <div>
                      <div className="font-semibold">{st.label}</div>
                      {st.detail && <div className="text-[11px] m-muted mt-0.5">{st.detail}</div>}
                      {st.error && <div className="text-[11px] text-red-600 font-medium mt-0.5">{st.error}</div>}
                    </div>
                  </div>
                  <span
                    className={`text-[10px] px-2 py-0.5 rounded-full shrink-0 font-medium ${
                      st.status === 'done'
                        ? 'm-teal-pill'
                        : st.status === 'running'
                          ? 'm-amber-pill'
                          : st.status === 'error'
                            ? 'bg-red-500/15 text-red-600'
                            : 'm-card m-muted'
                    }`}
                  >
                    {st.status === 'done'
                      ? tr('完成', 'complete')
                      : st.status === 'running'
                        ? tr('进行中', 'In progress')
                        : st.status === 'error'
                          ? tr('需处理', 'Action needed')
                          : tr('等待', 'Waiting')}
                  </span>
                </div>
              ))}
            </div>
          </div>

          {/* Delivery Dashboard (QR Code + Mainstream Client Links + Batch Export) */}
          {execFailedStepId === 'verify_live' && activeUser && (
            <div role="alert" className="m-card p-4 text-sm">
              {tr('账号已创建，订阅校验尚未通过。请先保存下方账号信息，重试仅重新校验。', 'Account created. Subscription verification hasn\'t passed yet. Save the account details below before retrying. Only verification will run again.')}
            </div>
          )}
          {(execDone || execFailedStepId === 'verify_live') && activeUser && deliveryLinks && (
            <div className="space-y-4" data-delivery-ready={execDone}>
              <SubscriptionAvailability data={availability} error={impact?.error} />
              {execDone && postPortCheck && (
                <div className="m-card p-4 flex flex-wrap items-center justify-between gap-2 text-sm">
                  <span role="status">{postPortCheck.message}</span>
                  {selectedNode && <NetworkButton node={selectedNode} reload={loadInventory} />}
                </div>
              )}
              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                {/* Left: Local Offline SVG QR Code Card */}
                <div className="lg:col-span-4 m-card p-5 flex flex-col items-center justify-between gap-3">
                  <div className="w-full flex items-center justify-between">
                    <div className="text-xs font-bold flex items-center gap-1.5">
                      <QrCode className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                      {tr('手机扫码导入', 'Scan on your phone to import')}
                    </div>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill">{tr('纯本地离线生成', 'Generated locally, offline')}</span>
                  </div>

                  <div className="flex flex-wrap justify-center gap-1">
                    {(
                      [
                        { id: 'auto', label: tr('通用', 'Universal') },
                        { id: 'clash', label: 'Clash' },
                        { id: 'surge', label: 'Surge' },
                        { id: 'singbox', label: 'sing-box' },
                        { id: 'base64', label: tr('小火箭', 'Shadowrocket') },
                      ] as Array<{ id: ClientLinkKind; label: string }>
                    ).map((k) => (
                      <button
                        key={k.id}
                        type="button"
                        disabled={!canExport(availability, k.id)}
                        onClick={() => setQrKind(k.id)}
                        className={`px-2 py-0.5 rounded-full text-[10px] font-medium ${
                          qrKind === k.id ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {k.label}
                      </button>
                    ))}
                  </div>

                  {canExport(availability, qrKind) && <QrCodeBox
                    value={deliveryLinks.qr[qrKind]}
                    label={tr('当前展示账号：{0} ({1})', 'Showing account: {0} ({1})', activeUser.username, qrKind.toUpperCase())}
                    downloadName={`w-ui-${activeUser.username}-${qrKind}`}
                  />}
                </div>

                {/* Right: Full Mainstream Client Subscription Links & One-Click Deep Links */}
                <div className="lg:col-span-8 m-card p-5 space-y-4 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div>
                      <div className="text-sm font-bold">
                        {tr('全端主流客户端订阅中心 ·', 'Client subscriptions ·')} <span className="font-mono">{activeUser.username}</span>
                      </div>
                      <div className="text-[11px] m-muted mt-0.5">
                        {tr('亲友门户初始密码：', 'Initial portal password:')}<code className="font-mono font-bold">{activeUser.password}</code> {tr('· 门户地址：', '· Portal URL:')}
                        <code className="font-mono ml-1">{activeUser.user_portal_url}</code>
                      </div>
                    </div>
                    <button
                      type="button"
                      disabled={!availability} onClick={() => copyText(formatShareMessage(activeUser), tr('已复制完整发给朋友文案！', 'Share message copied!'))}
                      className="px-3.5 py-1.5 rounded-xl m-rose-pill font-semibold inline-flex items-center gap-1.5"
                    >
                      <Copy className="w-3.5 h-3.5" />
                      {tr('一键复制完整分享文案', 'Copy full share message')}
                    </button>
                  </div>

                  {/* Primary Adaptive Universal Sub */}
                  {canExport(availability, 'auto') && <div className="p-3 rounded-xl m-subtle space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="font-semibold">{tr('通用自适应订阅链接（推荐 · 自动识别 Clash / Surge / sing-box / v2rayN）', 'Universal subscription (recommended, auto-detects Clash / Surge / sing-box / v2rayN)')}</span>
                      <button
                        type="button"
                        onClick={() => copyText(activeUser.sub_url, tr('已复制通用订阅链接', 'Universal subscription URL copied'))}
                        className="px-2.5 py-1 rounded-lg m-cocoa text-[11px] font-medium inline-flex items-center gap-1"
                      >
                        <Copy className="w-3 h-3" /> {tr('复制', 'Copy')}
                      </button>
                    </div>
                    <div className="font-mono text-[11px] break-all m-muted" data-sub-url="auto">
                      {activeUser.sub_url}
                    </div>
                  </div>}

                  {/* Dedicated Mainstream Clients Grid */}
                  {(() => {
                    const deep = deliveryLinks.deep
                    return (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                        {/* Clash / Mihomo */}
                        {canExport(availability, 'clash') && <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">Clash / Mihomo / FlClash / Stash</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-teal-pill">?t=clash</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.clash_url, tr('已复制 Clash 订阅链接', 'Clash subscription URL copied'))}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> {tr('复制链接', 'Copy link')}
                            </button>
                            <a
                              href={deep.clash}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> {tr('一键导入 Clash', 'Import into Clash')}
                            </a>
                          </div>
                        </div>}

                        {/* Surge */}
                        {canExport(availability, 'surge') && <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">{tr('Surge (iOS / macOS 原生托管)', 'Surge (iOS / macOS managed profile)')}</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-violet-pill">?t=surge</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.surge_url, tr('已复制 Surge 托管配置链接', 'Surge profile URL copied'))}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> {tr('复制托管链接', 'Copy profile URL')}
                            </button>
                            <a
                              href={deep.surge}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> {tr('一键导入 Surge', 'Import into Surge')}
                            </a>
                          </div>
                        </div>}

                        {/* sing-box */}
                        {canExport(availability, 'singbox') && <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">sing-box (SFA / SFI / SFM)</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-teal-pill">?t=singbox</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.singbox_url, tr('已复制 sing-box 订阅链接', 'sing-box subscription URL copied'))}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> {tr('复制链接', 'Copy link')}
                            </button>
                            <a
                              href={deep.singbox}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> {tr('一键导入 sing-box', 'Import into sing-box')}
                            </a>
                          </div>
                        </div>}

                        {/* Shadowrocket & v2rayN */}
                        {canExport(availability, 'base64') && <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">Shadowrocket / v2rayN / NekoBox</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-amber-pill">?t=base64</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.base64_url, tr('已复制 Base64 订阅链接', 'Base64 subscription URL copied'))}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> {tr('复制 Base64', 'Copy Base64')}
                            </button>
                            <a
                              href={deep.shadowrocket}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> {tr('唤起小火箭', 'Open Shadowrocket')}
                            </a>
                          </div>
                        </div>}
                      </div>
                    )
                  })()}
                </div>
              </div>

              {/* Multi-User Batch Delivery Table & Export */}
              {deliveredUsers.length > 1 && (
                <div className="m-card p-5 space-y-3 text-xs" data-batch-delivery-table="true">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="text-sm font-bold">
                      {tr('多人发车全员清单（共', 'Account list (')} {deliveredUsers.length} {tr('位独立账号）', 'accounts)')}
                    </div>
                    <div className="flex flex-wrap gap-2">
                      <button
                        type="button"
                        disabled={!availability} onClick={copyAllBatchTxt}
                        className="px-3.5 py-1.5 rounded-xl m-subtle font-semibold inline-flex items-center gap-1.5 hover:opacity-80"
                      >
                        <Copy className="w-3.5 h-3.5" />
                        {tr('一键复制全部发车文案 (TXT)', 'Copy all share messages (TXT)')}
                      </button>
                      <button
                        type="button"
                        disabled={!availability} onClick={exportBatchCSV}
                        className="px-3.5 py-1.5 rounded-xl m-cocoa font-semibold inline-flex items-center gap-1.5 hover:opacity-90"
                      >
                        <Download className="w-3.5 h-3.5" />
                        {tr('导出完整 CSV 表格', 'Export full CSV')}
                      </button>
                    </div>
                  </div>

                  <div className="overflow-x-auto">
                    <table className="w-full text-left border-collapse">
                      <thead>
                        <tr className="border-b m-border m-muted text-[11px]">
                          <th className="py-2 pr-3">#</th>
                          <th className="py-2 pr-3">{tr('账号', 'Account')}</th>
                          <th className="py-2 pr-3">{tr('初始密码', 'Initial password')}</th>
                          <th className="py-2 pr-3">{tr('通用订阅链接', 'Universal subscription URL')}</th>
                          <th className="py-2 text-right">{tr('快捷操作', 'Quick actions')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {deliveredUsers.map((u, idx) => {
                          const selectedRow = idx === activeDeliveryIdx
                          return (
                            <tr
                              key={u.id}
                              className={`border-b m-border last:border-b-0 ${selectedRow ? 'm-subtle' : ''}`}
                            >
                              <td className="py-2.5 pr-3 font-mono m-muted">{idx + 1}</td>
                              <td className="py-2.5 pr-3 font-mono font-bold">{u.username}</td>
                              <td className="py-2.5 pr-3 font-mono">{u.password}</td>
                              <td className="py-2.5 pr-3 font-mono text-[11px] max-w-xs truncate m-muted">
                                {u.sub_url}
                              </td>
                              <td className="py-2.5 text-right whitespace-nowrap space-x-1.5">
                                <button
                                  type="button"
                                  onClick={() => setActiveDeliveryIdx(idx)}
                                  className={`px-2.5 py-1 rounded-lg text-[11px] font-medium ${
                                    selectedRow ? 'm-cocoa' : 'm-subtle m-muted'
                                  }`}
                                >
                                  {selectedRow ? tr('当前扫码中', 'Showing QR code') : tr('显示二维码', 'Show QR code')}
                                </button>
                                <button
                                  type="button"
                                  disabled={!availability} onClick={() => copyText(formatShareMessage(u), tr('已复制 {0} 分享文案', 'Share message for {0} copied', u.username))}
                                  className="px-2.5 py-1 rounded-lg m-rose-pill text-[11px] font-medium"
                                >
                                  {tr('复制发朋友', 'Copy to share')}
                                </button>
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}

              {/* Bottom Handoff Navigation */}
              <div className="m-card p-4 flex flex-wrap items-center justify-between gap-3">
                <div className="text-xs m-muted">
                  {tr('节点与账号均已写入面板数据库，随时可以前往专业控制台查看实时流量或再次增删改。', 'Nodes and accounts are saved. Open the full panel to check live traffic or manage them.')}
                </div>
                <div className="flex flex-wrap gap-2">
                  <button
                    type="button"
                    onClick={() => leaveRun(() => onNavigate('users'))}
                    className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5"
                  >
                    <Users className="w-3.5 h-3.5" />
                    {tr('前往用户管理 / 订阅界面', 'Go to users and subscriptions')}
                  </button>
                  <button
                    type="button"
                    onClick={() => leaveRun(() => onNavigate('nodes'))}
                    className="px-4 py-2 rounded-xl m-subtle text-xs font-semibold inline-flex items-center gap-1.5"
                  >
                    <Radio className="w-3.5 h-3.5" />
                    {tr('查看已建节点', 'View created nodes')}
                  </button>
                  <button
                    type="button"
                    onClick={() => leaveRun(() => setStage(0))}
                    className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium"
                  >
                    {tr('再搭一组新方案', 'Start another setup')}
                  </button>
                </div>
              </div>
            </div>
          )}
        </div>
      )}

      {/* Stage 1 Simplified Beginner Modal (clean separated Server Tuning vs Node Brutal tabs) */}
      {simpleTcpFitModalNode && (
        <DroolTcpFitSimple
          modal
          fixedNode={simpleTcpFitModalNode}
          nodes={nodes}
          selectedNodeId={simpleTcpFitModalNode.id}
          onSelectNode={setSelectedNodeId}
          onClose={() => setSimpleTcpFitModalNode(null)}
          onOpenAdvanced={(n) => {
            setSimpleTcpFitModalNode(null)
            setTcpFitModalTab('overview')
            setTcpFitModalNode(n)
          }}
          onOpenBrutalAdvanced={(n) => {
            setSimpleTcpFitModalNode(null)
            setBrutalModalNodeId(n.id)
          }}
          onUpdated={() => {
            if (selectedNodeId) runPreflight(selectedNodeId, false)
            loadInventory()
          }}
          notify={notify}
        />
      )}

      {/* TCPFit Server Tuning Pro Workbench Modal (opened only if user clicks '专业面板（高级）') */}
      {tcpFitModalNode && (
        <TcpFitWorkbenchModal
          node={tcpFitModalNode}
          allNodes={nodes}
          notify={notify}
          initialTab={tcpFitModalTab}
          onClose={() => setTcpFitModalNode(null)}
          onUpdated={() => {
            if (selectedNodeId) runPreflight(selectedNodeId, false)
            loadInventory()
          }}
        />
      )}

      {/* Standalone Node-Level TCP Brutal Pro Workbench Modal */}
      {brutalModalNodeId !== null && (
        <BrutalWorkbenchModal
          nodes={nodes}
          initialNodeId={brutalModalNodeId}
          notify={notify}
          onClose={() => setBrutalModalNodeId(null)}
          onUpdated={() => {
            loadInventory()
          }}
        />
      )}
    </div>
  )
}

// Keep unused formatBytes reference clean if needed in future quota badges
void formatBytes
