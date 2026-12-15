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
import { verifyWizardClash, wizardPortResult } from './drool/wizardVerify'
import { wizardChainEntries, wizardLanding } from './drool/wizardChains'
import { checkWizardPorts, portAllowed, transports, wizardEndpoints, wizardPorts, WizardRequest } from './drool/wizardPorts'
import { DroolCatIcon } from '@shared/CatArt'
import { CatgirlGuide, CatgirlMood } from '@shared/CatgirlGuide'
import { QrCodeBox } from '@shared/QrCodeBox'
import { subscriptionLinks, type ClientLinkKind } from '@shared/subscriptionLinks'
import { useScopedCopy } from '@shared/useScopedCopy'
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
    throw new Error('体检回执与当前服务器不匹配，请重新体检')
  }
  return result
}

export const DroolModePage: React.FC<{
  notify: ToastFn
  onExit: () => void
  onNavigate: (tab: string) => void
}> = ({ notify, onExit, onNavigate }) => {
  const [stage, setStage] = useState<WizardStage>(0)
  const [preset, setPreset] = useState<PresetID>('quick_vless')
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
  const [portSnapshot, setPortSnapshot] = useState<PreflightResp | null>(null)
  const preflight = useMemo(() => {
    if (!portSnapshot || !recommendations) return portSnapshot ?? recommendations
    return {
      ...portSnapshot,
      sni_candidates: recommendations.sni_candidates,
      recommended_sni: recommendations.recommended_sni,
    }
  }, [portSnapshot, recommendations])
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

  // External check gates (Firewall + CF DNS)
  const [enableFirewallGate, setEnableFirewallGate] = useState(false)
  const [firewallCheck, setFirewallCheck] = useState<CheckGateResult | null>(null)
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
  const [chainDisplayName, setChainDisplayName] = useState('链式家宽专线')
  const [enableNodeQuota, setEnableNodeQuota] = useState(false)
  const [nodeQuotaGB, setNodeQuotaGB] = useState('1000')
  const [nodeResetDay, setNodeResetDay] = useState('1')

  // Stage 3: Distribute (Users + Plan Limits + Rules + External Sub)
  const [userMode, setUserMode] = useState<'solo' | 'batch'>('solo')
  const [soloUsername, setSoloUsername] = useState('me')
  const [batchPrefix, setBatchPrefix] = useState('friend')
  const [batchCount, setBatchCount] = useState('5')
  const [planName, setPlanName] = useState('流口水极速套餐')
  const [trafficGB, setTrafficGB] = useState('0') // 0 = unlimited
  const [speedMbps, setSpeedMbps] = useState('0') // 0 = unlimited
  const [maxOnlineIPs, setMaxOnlineIPs] = useState<number>(0) // 0 = unlimited
  const [maxConnections, setMaxConnections] = useState<number>(0) // 0 = unlimited
  const [expireDays, setExpireDays] = useState<number>(0) // 0 = permanent
  const [ruleSource, setRuleSource] = useState<'metacubex_official' | 'blackmatrix7' | 'loyalsoldier'>('metacubex_official')
  const [enableExtSub, setEnableExtSub] = useState(false)
  const [extSubName, setExtSubName] = useState('备用机场')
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
        notify(err.message || '加载节点信息失败', 'err')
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
      setFirewallCheck(null)
      try {
        const res = await readPreflight(nodeId, checkSni)
        if (!current()) return
        setPortSnapshot(null)
        setRecommendations(prev => !checkSni && prev?.node.id === nodeId
          ? { ...res, sni_candidates: prev.sni_candidates, recommended_sni: prev.recommended_sni }
          : res)
        lastPreflightNodeRef.current = nodeId
      } catch (err: any) {
        if (current()) notify('环境体检失败: ' + err.message, 'err')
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
    setPortSnapshot(null)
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
    setFirewallCheck(null)
  }, [selectedNodeId, portKey, hy2PortHop, enableFirewallGate])
  useLayoutEffect(() => {
    setDnsCheck(null)
  }, [selectedNodeId, cfDomain, enableCFCDN])
  useLayoutEffect(() => {
    setCheckingGate('')
    return () => gateRequest.invalidate()
  }, [gateRequest, selectedNodeId, portKey, hy2PortHop, cfDomain, enableCFCDN, enableFirewallGate, pendingVps, stage])

  const activeFirewallLabel = useMemo(() => {
    const b = (preflight?.env?.firewall_backend || '').toLowerCase()
    if (b === 'firewalld' || preflight?.env?.firewalld_active) return 'firewalld'
    if (b === 'ufw' || preflight?.env?.ufw_active) return 'UFW'
    if (b === 'nftables') return 'nftables'
    if (b === 'iptables') return 'iptables'
    return '本机防火墙'
  }, [preflight])

  const isFirewallActive = Boolean(
    preflight?.env?.firewall_active || preflight?.env?.ufw_active || preflight?.env?.firewalld_active,
  )

  // --- 一键操作只处理原有主端口，双协议的附加 UDP 端口另行提示 ---
  const blockedPrimary = selectedProtos.filter(p => preflight?.env_checked &&
    !portAllowed(preflight.env, ports[p], transports(p)[0]))
  const canOpenPrimary = !!preflight?.env.is_root && !!(preflight.env.ufw_active || preflight.env.firewalld_active)

  const applyPreset = (id: PresetID) => {
    resumeRef.current = null
    // --- 新场景不能带入上次的出口认证或外部订阅 ---
    setChainExtUri('')
    setChainDisplayName('链式家宽专线')
    setChainKind('external_uri')
    setChainTargetNodeId(0)
    setExtSubUrl('')
    setExtSubName('备用机场')
    preflightRequest.invalidate()
    lastPreflightNodeRef.current = 0
    setPortSnapshot(null)
    setRecommendations(null)
    setPortOverrides({})
    setRealitySni(undefined)
    setHy2PortHop('')
    setHoveredPreset(null)
    setPreset(id)
    setFirewallCheck(null)
    setDnsCheck(null)
    setExecDone(false)
    setExecSteps([])
    setExecFailedStepId('')
    setDeliveredUsers([])
    setNodeQuotaGB('1000')
    setNodeResetDay('1')
    setPostPortCheck(null)

    switch (id) {
      case 'quick_vless':
        setSelectedProtos(['vless'])
        setShowMoreProtos(false)
        setEnableFirewallGate(false)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setUserMode('solo')
        setSoloUsername('me')
        setPlanName('流口水极速自用包')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'hy2_boost':
        setSelectedProtos(['hysteria2'])
        setShowMoreProtos(false)
        setHy2UseObfs(true)
        setHy2ObfsPwd(randomAlphaNum(14))
        setHy2PortHop('')
        setEnableFirewallGate(true)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setUserMode('solo')
        setSoloUsername('hy2user')
        setPlanName('Hysteria2 弱网加速包')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'anytls_modern':
        setSelectedProtos(['anytls'])
        setShowMoreProtos(false)
        setEnableFirewallGate(false)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setUserMode('solo')
        setSoloUsername('anyuser')
        setPlanName('AnyTLS 抗检测尊享包')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'multi_share':
        setSelectedProtos(['vless', 'anytls'])
        setShowMoreProtos(false)
        setEnableFirewallGate(false)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setUserMode('batch')
        setBatchPrefix('friend')
        setBatchCount('5')
        setPlanName('亲友合租发车包')
        setTrafficGB('100')
        setSpeedMbps('100')
        setMaxOnlineIPs(2)
        setMaxConnections(200)
        setExpireDays(30)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'chain_relay':
        setSelectedProtos(['vless'])
        setShowMoreProtos(false)
        setEnableFirewallGate(false)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(true)
        setChainKind(otherNodes.length > 0 ? 'vps' : 'external_uri')
        if (otherNodes.length > 0) setChainTargetNodeId(otherNodes[0].id)
        setChainDisplayName('双跳专线落地')
        setEnableNodeQuota(false)
        setUserMode('solo')
        setSoloUsername('relay')
        setPlanName('链式落地解锁包')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'cf_cdn_rescue':
        setSelectedProtos(['vmess'])
        setShowMoreProtos(true)
        setEnableFirewallGate(false)
        setEnableCFCDN(true)
        setCfPath('/w-cdn')
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setUserMode('solo')
        setSoloUsername('cfuser')
        setPlanName('Cloudflare CDN 救活包')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        setEnableExtSub(false)
        break

      case 'custom':
        setSelectedProtos(['vless', 'anytls'])
        setShowMoreProtos(true)
        setEnableFirewallGate(false)
        setEnableCFCDN(false)
        setEnableDualStackOpt(false)
        setEnableChain(false)
        setEnableNodeQuota(false)
        setEnableExtSub(false)
        setUserMode('solo')
        setSoloUsername('me')
        setPlanName('自定义组合套餐')
        setTrafficGB('0')
        setSpeedMbps('0')
        setMaxOnlineIPs(0)
        setMaxConnections(0)
        setExpireDays(0)
        setRuleSource('metacubex_official')
        break
    }

    setStage(1)
  }

  const editPort = (key: ProtoKey, value: string) => {
    setPortOverrides(prev => ({ ...prev, [key]: value }))
  }

  const toggleProto = (p: ProtoKey) => {
    setSelectedProtos((prev) => {
      const next = prev.includes(p) ? prev.filter((x) => x !== p) : [...prev, p]
      if (next.includes('hysteria2')) {
        setEnableFirewallGate(true)
      }
      return next
    })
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
        notify('已按 TCPFit 代理模型一键应用 31 项 BDP 内核调优（BBR + FQ + initcwnd=32）！')
        await runPreflight(selectedNodeId, false)
      } else {
        notify(res?.error || 'TCPFit 调优需要 root 权限或受限内核，可忽略继续', 'err')
      }
    } catch (err: any) {
      if (current()) notify('调优请求失败: ' + err.message, 'err')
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
        notify(`已一键启用本机节点「${res.node.name}」并成功上线！`)
        if (stage >= 1 && stage < 4 && nodeRef.current === res.node.id) {
          void runPreflight(res.node.id, true)
        }
      } else {
        notify(`已启动本机节点「${res.node.name}」，正在建立本地连接...`)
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
      if (mountedRef.current) notify(err.message || '启用本机节点失败', 'err')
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
      if (!cmd) throw new Error('未返回有效的安装命令，请稍后重试')
      setShowNewVpsBox(true)
      setPendingVps({
        id: node.id,
        name: node.name,
        installCmd: cmd,
      })
      setVpsOnlineCheck(null)
      notify(`已生成「${node.name}」的新一键安装命令（已自动适配 root / sudo）`)
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || '获取安装命令失败', 'err')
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
      notify('已生成新服务器一键安装命令，复制到目标 VPS 运行后点击检测上线！')
      await loadInventory()
    } catch (err: any) {
      notify(err.message || '创建服务器失败', 'err')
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
      if (current()) notify(err.message || '检查失败，请重试', 'err')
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
      notify('新 VPS 已上线！')
      setSelectedNodeId(pendingVps.id)
    }
  })

  const refreshPortCheck = async (current: () => boolean) => {
    const snapshot = await readPreflight(selectedNodeId, false)
    if (!current()) return
    setPortSnapshot(snapshot)
    setFirewallCheck(checkWizardPorts(snapshot, selectedProtos, ports, hy2PortHop))
  }

  const checkFirewallGate = () => runGate('firewall', async current => {
    setFirewallCheck(null)
    wizardEndpoints(selectedProtos, ports, hy2PortHop, null)
    await refreshPortCheck(current)
  })

  const openLocalUFWPorts = () => runGate('ufw_open', async current => {
    setFirewallCheck(null)
    wizardEndpoints(selectedProtos, ports, hy2PortHop, preflight)
    for (const p of blockedPrimary) {
      if (!current()) return
      const port = ports[p]
      const protocol = transports(p)[0]
      const res = await apiFetch(`./api/nodes/${selectedNodeId}/cmd`, {
        method: 'POST',
        body: JSON.stringify({ action: 'open_firewall_port', payload: { port, protocol } }),
      })
      if (!res?.ok) throw new Error(res?.error || `放行 ${port}/${protocol} 失败`)
    }
    if (current()) await refreshPortCheck(current)
  })

  const checkCFDNSGate = () => runGate('dns', async current => {
    setDnsCheck(null)
    const res = await apiFetch<CheckGateResult>('./api/wizard/check-task', {
      method: 'POST',
      body: JSON.stringify({
        task: 'check_dns',
        node_id: selectedNodeId,
        domain: cfDomain.trim(),
        expect_cloudflare: true,
      }),
    })
    if (current()) setDnsCheck(res)
  })

  const activeUser = deliveredUsers[activeDeliveryIdx] || deliveredUsers[0] || null
  const copy = useScopedCopy(activeUser?.sub_url)
  const copyText = async (txt: string, label = '已复制到剪贴板') => {
    const ok = await copy(txt)
    if (ok === undefined) return
    notify(ok ? label : '复制失败，请手动选中复制', ok ? 'ok' : 'err')
  }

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
      steps.push({ id: 'node_quota', label: `设置节点月流量限额 (${nodeQuotaGB} GB / 每月 ${nodeResetDay} 日重置)`, status: 'pending' })
    }
    steps.push({
      id: 'create_inbounds',
      label: `部署 ${selectedProtos.length} 个代理协议节点 (${selectedProtos.map((p) => p.toUpperCase()).join(' + ')})`,
      status: 'pending',
    })
    if (enableChain) {
      steps.push({
        id: 'create_chain',
        label: `为 ${selectedProtos.length} 个入口绑定${chainKind === 'vps' ? '落地服务器' : '外部 SOCKS5/HTTP 出口'}`,
        status: 'pending',
      })
    }
    if (enableExtSub) {
      steps.push({ id: 'create_ext_sub', label: `导入并混编外部机场源「${extSubName.trim() || '备用机场'}」`, status: 'pending' })
    }
    steps.push({ id: 'create_plan', label: `配置 ${ruleSource === 'metacubex_official' ? 'MetaCubeX' : ruleSource} 规则与流控套餐`, status: 'pending' })
    steps.push({
      id: 'create_users',
      label: userMode === 'batch' ? `原子批量开通 ${batchCount} 位独立用户与订阅` : `创建自用账号「${soloUsername.trim() || 'me'}」并绑定套餐`,
      status: 'pending',
    })
    steps.push({ id: 'verify_live', label: '检查首个账号的 Clash 订阅与首个节点的端口', status: 'pending' })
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
          notify(`域名 ${dom} ACME 申请失败（已自动回退自签 SHA-256 指纹模式）：${err?.message || ''}`, 'err')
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
    if (!selectedNode || selectedNode.monitor_only) {
      notify('请选择可部署代理的服务器，纯监控节点不能用于搭建', 'err')
      return
    }
    if (!selectedProtos.length) {
      notify('请至少勾选一种节点协议', 'err')
      return
    }
    if (enableChain && chainKind === 'external_uri' && !parseExternalProxyURI(chainExtUri)) {
      notify(chainInputHint, 'err')
      return
    }
    if (enableChain && chainKind === 'vps' && !otherNodes.some(n => n.id === chainTargetNodeId)) {
      notify('请选择与入口不同的可用落地服务器', 'err')
      return
    }
    if (enableExtSub && !extSubUrl.trim()) {
      notify('请填写备用订阅地址，或关闭混编选项', 'err')
      return
    }
    const prefix = (userMode === 'batch' ? batchPrefix : soloUsername).trim()
    if (!prefix) {
      notify(userMode === 'batch' ? '请填写批量账号前缀' : '请填写自用账号名', 'err')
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
        if (!mountedRef.current) throw new Error('已离开向导，停止后续操作')
        if (st.id === 'node_quota') {
          if (!quota) throw new Error('缺少已校验的节点配额')
          const result = await apiFetch<{ ok: boolean }>(`./api/nodes/${selectedNodeId}`, {
            method: 'PUT',
            body: JSON.stringify(quota),
          })
          if (result?.ok !== true) throw new Error('未收到配额保存确认，请检查节点配置')
          clearSwrCache(['./api/nodes'])
          return `已设置 ${nodeQuotaGB} GB 月流量配额`
        } else if (st.id === 'create_inbounds') {
          memo.createdInbounds = await createInbounds()
          const summary = memo.createdInbounds.map((i) => `${i.Name} (:${i.ListenPort})`).join('、')
          return `已保存 ${summary}`
        } else if (st.id === 'create_chain') {
          const transit = memo.createdInbounds[0]
          if (!transit || memo.createdInbounds.length !== selectedProtos.length) throw new Error('缺少已确认的入口节点')
          const fallback = chainKind === 'external_uri' ? `${transit.Name}-家宽出口` : '两机中转专线'
          const entries = wizardChainEntries(memo.createdInbounds, chainDisplayName.trim() || fallback, existingChainNames)
          if (chainKind === 'external_uri') {
            const parsed = parseExternalProxyURI(chainExtUri)
            if (!parsed) throw new Error(chainInputHint)
            await createWizardChains(selectedNodeId, entries, {
              ChainType: parsed.type, ExitHost: parsed.host, ExitPort: parsed.port,
              ExitUsername: parsed.username, ExitPassword: parsed.password,
            })
          } else {
            const node = otherNodes.find(n => n.id === chainTargetNodeId)
            if (!node) throw new Error('请选择与入口不同的可用落地服务器')
            memo.landing ??= await wizardLanding(node, memo.planTag, () => mountedRef.current)
            if (!mountedRef.current) throw new Error('已离开向导，停止绑定链路')
            await createWizardChains(selectedNodeId, entries, {
              ChainType: 'node_to_node', LandingNodeID: node.id, ...memo.landing,
            })
          }
          const names = entries.map(entry => entry.Name)
          setExistingChainNames(current => [...current, ...names])
          return `已保存 ${names.length} 条链式路由（${names.join('、')}），等待服务器同步`
        } else if (st.id === 'create_ext_sub') {
          if (extSubUrl.trim()) {
            const raw = extSubUrl.trim()
            const isUrl = /^https?:\/\//i.test(raw)
            const uniqueExtName = makeUniqueName(extSubName.trim() || '备用机场', existingExtSubNames)
            const count = await createExternalSource({
              name: uniqueExtName,
              source_type: isUrl ? 'sub_url' : 'manual_uri',
              url_or_uri: raw,
              tags: [memo.planTag, '外部'],
            }, { wizard: true })
            setExistingExtSubNames(names => [...names, uniqueExtName])
            return `已去噪混编 ${count} 个外部节点`
          } else {
            throw new Error('缺少外部订阅地址')
          }
        } else if (st.id === 'create_plan') {
          memo.templateId ||= wizardTemplateID(templates, ruleSource)
          if (!memo.templateId) {
            const tplLabel = ruleSource === 'blackmatrix7' ? 'blackmatrix7 精细分流'
              : ruleSource === 'loyalsoldier' ? 'Loyalsoldier 经典分流' : 'MetaCubeX 官方分流'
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
          if (!mountedRef.current) throw new Error('已离开向导，停止创建套餐')
          const createdPlanName = makeUniqueName(planName.trim() || '流口水向导套餐', existingPlanNames)
          memo.planId = await saveWizardRecord('plans', {
            Name: createdPlanName,
            Description: `由流口水模式自动生成 (${selectedProtos.map((p) => p.toUpperCase()).join('/')})`,
            ...distribution.fields,
            ResetMode: 'fixed_day',
            ResetDay: 1,
            MaxConnections: maxConnections > 0 ? maxConnections : 0,
            MaxOnlineIPs: maxOnlineIPs > 0 ? maxOnlineIPs : 0,
            DefaultExpireDays: expireDays > 0 ? expireDays : 0,
            DefaultTemplateID: memo.templateId,
            NodeTagsJSON: JSON.stringify([memo.planTag]),
          })
          setExistingPlanNames(names => [...names, createdPlanName])
          return `已建套餐「${createdPlanName}」(${distribution.fields.TrafficLimitBytes ? `${trafficGB}GB` : '不限流量'} · ${distribution.fields.SpeedLimitKbps ? `${speedMbps}Mbps` : '不限速'})`
        } else if (st.id === 'create_users') {
          if (memo.usersCreated.length === 0) {
            memo.usersCreated = await createWizardUsers({
              plan_id: memo.planId,
              prefix,
              count: distribution.users,
              expire_days: expireDays,
              remark: `流口水模式 (${preset})`,
              exact_single: userMode === 'solo',
            })
            if (!mountedRef.current) throw new Error('已离开向导，请到用户管理核对开户结果')
            setDeliveredUsers(memo.usersCreated)
            setDeliveredProtos([...selectedProtos])
            setActiveDeliveryIdx(0)
            setQrKind('auto')
          }
          return `已成功开通 ${memo.usersCreated.length} 个独立账号 (${memo.usersCreated.map((u) => u.username).slice(0, 4).join('、')}${memo.usersCreated.length > 4 ? ' 等' : ''})`
        } else if (st.id === 'verify_live') {
          // --- 等待配置下发后再检查，失败仍可取回本次开户结果 ---
          await new Promise((r) => setTimeout(r, 900))
          if (!mountedRef.current) throw new Error('已离开向导，停止校验')
          const first = memo.usersCreated[0]
          if (!first) throw new Error('未收到已开通的用户信息')
          await verifyWizardClash(first.sub_token, memo.planTag, memo.createdInbounds)
          if (!mountedRef.current) throw new Error('已离开向导，停止校验')
          const firstInb = memo.createdInbounds[0]
          const protocol = firstInb.Protocol === 'hysteria2' ? 'udp' : 'tcp'
          const pChk = await apiFetch<CheckGateResult>('./api/wizard/check-task', {
            method: 'POST',
            body: JSON.stringify({
              task: 'check_port',
              node_id: selectedNodeId,
              port: firstInb.ListenPort,
              expect_listening: true,
              protocol,
            }),
          }).catch(() => null)
          if (!mountedRef.current) throw new Error('已离开向导，停止校验')
          const check = wizardPortResult(pChk, firstInb, protocol)
          setPostPortCheck(check)
          const summary = `首个账号的 Clash 订阅已包含本次 ${memo.createdInbounds.length} 个入口`
          return check.passed ? summary : summary + '，首个端口仍需核对'
        }
        throw new Error('无法识别的搭建步骤')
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
        notify(`步骤「${failed.label}」失败: ${failed.error}`, 'err')
        return
      }
      resumeRef.current = null
      setExecDone(true)
      notify('账号已创建，首个账号的 Clash 订阅入口已核对')
      await loadInventory()
    }
    await resumeRef.current()
  }

  // --- 离开失败步骤会丢失内存中的重试进度，但不会回滚已提交的资源 ---
  const leaveRun = async (next: () => void) => {
    if (executing) return
    if (execFailedStepId && !await confirm({
      title: '放弃本次重试进度？',
      message: '已创建的资源会保留。重新搭建可能产生重复资源，请先核对并保存已有账号信息。',
      confirmLabel: '放弃进度',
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
          title: '一键服务器网络加速！小白也能 1 分钟调出最佳速度～',
          message: '选一台服务器，不想等就点「极速基础调优（3 秒）」，想实测口子并防机房限速就点「全面深度调优」，全程自动搞定！',
          subtext: '首次加速会自动备份出厂状态，随时都能一键还原，放心点就好～',
        }
      }
      if (droolToolView === 'brutal') {
        return {
          mood: 'drool',
          title: '节点加速（S13 自适应 Brutal v2）！专治晚高峰丢包卡顿～',
          message: '统一主力加速引擎，可选叠加「首包双发秒开」让网页打开更跟手！每台服务器首次填一下带宽（测过速可直接点采用），以后本机节点一键秒开，订阅不用改！',
          subtext: '多人一起用会自动公平分速，线路真堵死也会自动保护防断网～',
        }
      }
      if (hoveredPreset === 'tcpfit') {
        return {
          mood: 'drool',
          title: '想让服务器网速更稳更快？来一键调优服务器！',
          message: '不用记任何命令和参数！支持「3 秒极速基础调优」和「全面深度调优（自动用全球公共节点实测带宽与限速拐点）」两种服务器级傻瓜模式！',
          subtext: '自动备份出厂状态，随时无损还原～',
        }
      }
      if (hoveredPreset === 'brutal') {
        return {
          mood: 'drool',
          title: '晚高峰 TCP 节点丢包卡顿？来给节点套 S13 加速！',
          message: '统一主力引擎 S13 自适应 TCP Brutal v2，可选开启内置「首包双发秒开」抢跑加速，无需纠结选哪套引擎，手机电脑订阅链接完全不用改！',
          subtext: '每台服务器填一次带宽就能一直用，多人共用也不互抢～',
        }
      }
      if (hoveredPreset === 'custom') {
        return {
          mood: 'thinking',
          title: '想要自由排列组合？小喵陪你一步步定制！',
          message: '进入 4 阶段自由积木向导后，可以任意组合多协议、双栈分流、链式落地、节点限额与多人发车套餐。',
          subtext: '每个阶段都会自动预填最优默认值，你只需修改想调整的地方即可。',
        }
      }
      if (hoveredPreset) {
        const p = PRESETS.find((x) => x.id === hoveredPreset)
        if (p) {
          return {
            mood: 'drool',
            title: `哇！这个「${p.title}」超香的～`,
            message: p.catPitch,
            subtext: `已预选好默认积木：${p.defaults.join(' · ')}`,
          }
        }
      }
      return {
        mood: 'welcome',
        title: '喵！欢迎来到流口水模式，零门槛 1 分钟直出订阅',
        message: '不用理解 Xray 参数、TLS 证书、套餐绑定和分流规则！直接挑下面最合心意的场景卡，剩下的全交给小喵来办～',
        subtext: '想自由搭配多种协议和人数？也可以点下方「4 阶段自由积木拼装」，任意组合零遗漏。',
      }
    }

    if (stage === 1) {
      if (enablingLocal) {
        return {
          mood: 'working',
          title: '正在一键启用本机内置节点...',
          message: '主控正在本机同进程拉起内置 Agent 并建立本地连接，无需 SSH 执行命令，马上就绪！',
        }
      }
      if (preflighting || tuningBBR || checkingGate) {
        return {
          mood: 'working',
          title: '正在帮你的 VPS 做全身网络体检...',
          message: '小喵正在检查双栈 IP、BBR 加速、空闲防冲突端口以及最快非 Cloudflare 伪装域名，马上就好！',
        }
      }
      if (pendingVps && vpsOnlineCheck && !vpsOnlineCheck.passed) {
        return {
          mood: 'error',
          title: '新服务器好像还没连上来哦，别慌！',
          message: vpsOnlineCheck.message,
          subtext: '确认在目标 VPS 执行了那行安装命令，并等待 5 秒后再点一次「检测新机器上线」。',
        }
      }
      if ((nodes.length === 0 && !pendingVps) || (selectedNode && !selectedNode.online)) {
        if (selectedNode?.is_standalone && !selectedNode.online) {
          return {
            mood: 'alert',
            title: `本机节点「${selectedNode.name}」尚未启动哦～`,
            message: '点击下方「启动本机节点」，主控会在本机同进程直接拉起内置 Agent，无需 SSH 输命令！',
            subtext: '启动后几秒内即可绿灯上线并自动完成环境体检。',
          }
        }
        return {
          mood: 'error',
          title: selectedNode ? `服务器「${selectedNode.name}」当前离线啦！` : '还没有在线可用的服务器哦～',
          message: selectedNode
            ? '如果想直接在当前机器搭建，点右上角「一键启用本机节点」立刻上线；若要接入这台远程 VPS，可重新获取安装命令并在其终端粘贴运行。'
            : '如果要在当前安装面板的机器上直接搭节点，点一下「一键启用本机节点」免输命令立刻上线！也可以点「现场接入一台新 VPS」添加远程机器。',
          subtext: '离线节点无法实时同步内核配置和拉起监听端口。',
        }
      }
      if (enableCFCDN && dnsCheck && !dnsCheck.passed) {
        return {
          mood: 'error',
          title: 'Cloudflare 域名解析检查还没通过哦！',
          message: dnsCheck.message,
          subtext: '请核对域名 A/AAAA 记录与橙色小黄云代理状态，保存后等待 10–30 秒再点一次检查。',
        }
      }
      if (enableCFCDN && !dnsCheck) {
        return {
          mood: 'alert',
          title: '这里需要你去 Cloudflare 面板动一下小手！',
          message: '面板没有权限替你改域名解析哦～请按下面 3 步把域名解析到这台 VPS 并点亮橙色小黄云，做好后回来点「我解析好了，点此检查 DNS」！',
          subtext: '检测通过后我会帮你自动配上 Cloudflare 兼容端口与 WebSocket + TLS 路径。',
        }
      }
      if (enableFirewallGate && firewallCheck && !firewallCheck.passed) {
        return {
          mood: 'error',
          title: '端口放行检查未通过，先检查一下安全组吧！',
          message: firewallCheck.message,
          subtext: selectedProtos.includes('hysteria2')
            ? 'Hysteria2 走的是 UDP 协议，安全组规则一定要选 UDP（或 ALL）才通！'
            : '请确认云厂商防火墙与本机端口均无冲突后重试。',
        }
      }
      if (enableFirewallGate && !firewallCheck) {
        return {
          mood: 'alert',
          title: '注意！云厂商安全组记得放行端口哦',
          message: '阿里云 / 腾讯云 / AWS / Oracle / Vultr 等云服务器的外部安全组面板没法自动代开～请先放行下方标出的端口，放行完回来点「我放行好了，点此检查」！',
          subtext: selectedProtos.includes('hysteria2')
            ? 'Hysteria2 走的是 UDP 协议，安全组规则一定要选 UDP（或 ALL）才通！'
            : '若你的 VPS 本身没开云防火墙，可以直接点检查确认本机端口无冲突后继续。',
        }
      }
      if (preflight?.env_checked && (!preflight.env.bbr_enabled || (preflight.env.rmem_max_bytes || 0) < 4 * 1024 * 1024)) {
        return {
          mood: 'alert',
          title: '检测到这台服务器还没做网络加速调优哦！',
          message: '建议先一键调优一下：不想等待可以点体检卡里的「基础调优 (3秒)」，想深度优化带宽与防限速推荐点「全面调优」！',
          subtext: '调优会自动备份出厂配置，随时可回滚；也可以跳过直接搭建节点。',
        }
      }
      if (!preflight?.env_checked) {
        return {
          mood: 'thinking',
          title: `已选中「${selectedNode?.name || '本机'}」，点一下开始环境体检吧～`,
          message: '体检会自动避开被占用的端口、识别双栈网络并测速挑出最快的安全伪装域名。',
        }
      }
      return {
        mood: 'drool',
        title: `已收到「${selectedNode?.name || '本机'}」的环境信息`,
        message: '请核对推荐端口和手动设置的端口，提交前会再次检查配置是否冲突。',
        subtext: '纯新手可以直接点「按默认最优配置一键直出」，想微调协议或人数就点「下一步」。',
      }
    }

    if (stage === 2) {
      if (selectedProtos.length === 0) {
        return {
          mood: 'alert',
          title: '喵？至少要勾选 1 个协议才能搭建哦！',
          message: '如果不确定选哪个，强烈推荐勾「VLESS-REALITY」或者「AnyTLS」（支持 Clash 和 Surge）。',
        }
      }
      if (enableCFCDN && !cfDomain.trim()) {
        return {
          mood: 'alert',
          title: '套 Cloudflare CDN 还需要填你的域名哦！',
          message: '请填入已经解析到本机并开启橙云的域名，小喵会自动为你配置好 WebSocket + TLS。',
        }
      }
      if (enableChain && chainKind === 'external_uri' && (!chainExtUri.trim() || !parseExternalProxyURI(chainExtUri))) {
        return {
          mood: 'alert',
          title: chainExtUri.trim() ? '这条家宽代理链接格式有点怪怪的...' : '请填入落地 SOCKS5 / HTTP 代理链接哦～',
          message: chainInputHint,
        }
      }
      if (enableChain && chainKind === 'vps' && !chainTargetNodeId) {
        return {
          mood: 'alert',
          title: '还没选择第 2 台落地 VPS 哦！',
          message: '请先在下方选定一台已纳管的落地服务器，或者切换到「外部家宽代理链接」模式。',
        }
      }
      return {
        mood: 'thinking',
        title: `已勾选 ${selectedProtos.length} 个协议，还要叠加什么增强积木吗？`,
        message: '这里可以多选协议（比如 VLESS + Hysteria2 互补），也可以按需打开双栈分流、链式落地或节点月流量限额保护。',
        subtext:
          selectedProtos.length === 1 && selectedProtos[0] === 'vless'
            ? '小喵小提示：如果你平时用 Surge 客户端，建议顺手多勾一个 AnyTLS 或 Trojan（因为 Surge 暂不支持 VLESS）。'
            : '所有密钥、证书和防偷流量保护都会在后台全自动生成，不用自己填！',
      }
    }

    if (stage === 3) {
      if (userMode === 'solo' && !soloUsername.trim()) {
        return {
          mood: 'alert',
          title: '自用账号名还没填哦！',
          message: '随便起个简短好记的英文或数字用户名（如 me、alice），填完就能立刻一键开跑。',
        }
      }
      if (userMode === 'batch' && (!batchPrefix.trim() || !Number.isInteger(Number(batchCount)) || Number(batchCount) < 1 || Number(batchCount) > 50)) {
        return {
          mood: 'alert',
          title: '批量账号前缀或人数还没设好哦！',
          message: '请填写账号前缀，人数应为 1 到 50 之间的整数。',
        }
      }
      if (userMode === 'batch') {
        return {
          mood: 'thinking',
          title: `多人发车模式：一次开 ${batchCount} 位亲友独立账号！`,
          message: `点下面的快捷芯片就能秒设每人月流量、限速、最大设备 IP 数和并发连接数；点击一键搭建后，我会一口气给你出全员订阅清单和 CSV 表格！`,
          subtext: `将自动生成 ${batchPrefix || 'friend'}01 ~ ${batchPrefix || 'friend'}${String(batchCount).padStart(2, '0')}，遇到同名会自动顺延绝不冲突。`,
        }
      }
      return {
        mood: 'drool',
        title: '最后一步啦！确认自用账号和分流规则就能起飞～',
        message: '请核对套餐和分流规则。流量与限速填 0 表示不限，留空无法开始搭建。',
      }
    }

    // Stage 4
    if (executing) {
      return {
        mood: 'working',
        title: '戴好护目镜全速施工中，请稍等几秒喵～',
        message: '正在创建节点、绑定套餐和开通订阅，随后会核对首个账号的 Clash 订阅和首个入口的端口。',
      }
    }
    if (execFailedStepId) {
      return {
        mood: 'error',
        title: '呜哇，施工遇到一点小卡顿，别慌！',
        message: '重试会跳过已确认的步骤。若请求中断，请先核对已创建的资源，避免重复操作。',
      }
    }
    if (execDone) {
      const onlyVless = deliveredProtos.length === 1 && deliveredProtos[0] === 'vless'
      if (postPortCheck && !postPortCheck.passed) {
        return {
          mood: 'alert',
          title: '订阅已生成，首个入口的端口仍需核对',
          message: postPortCheck.message,
          subtext: '订阅内容校验通过不代表网络可用。请在节点管理中确认配置和运行状态。',
        }
      }
      return {
        mood: 'celebrate',
        title: `大功告成喵！${deliveredUsers.length > 1 ? `全部 ${deliveredUsers.length} 位成员的订阅都已出炉` : '你的专属订阅和二维码已经就绪'}！`,
        message: '已核对首个账号的 Clash 订阅和首个入口的端口。可扫码或选择客户端导入订阅。',
        subtext: onlyVless
          ? '本次仅创建了 VLESS 入口，面板的 Surge 订阅会跳过它。'
          : '随时可以点下方按钮跳去「用户管理 / 订阅界面」查看或续期，也能去「节点管理」随时微调。',
      }
    }
    return {
      mood: 'welcome',
      title: '准备就绪',
      message: '点击开始即可自动编排全部步骤。',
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
    enableFirewallGate,
    firewallCheck,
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

  const formatShareMessage = (u: BatchUserResult) => {
    return [
      `【W-UI 专属节点订阅 · ${u.username}】`,
      `通用订阅（自动识别客户端）：${u.sub_url}`,
      `Clash / Mihomo 专用：${u.clash_url}`,
      `Surge 专用：${u.surge_url}`,
      `sing-box 专用：${u.singbox_url}`,
      `v2rayN / 小火箭 Base64：${u.base64_url}`,
      `自助查询门户：${u.user_portal_url}  (账号: ${u.username} / 初始密码: ${u.password})`,
    ].join('\n')
  }

  const copyAllBatchTxt = () => {
    const txt = deliveredUsers.map((u, i) => `#${i + 1}\n${formatShareMessage(u)}`).join('\n\n')
    copyText(txt, `已复制全部 ${deliveredUsers.length} 位成员的完整发车清单！`)
  }

  const exportBatchCSV = () => {
    const header = ['用户名', '初始密码', '通用订阅', 'Clash订阅', 'Surge订阅', 'sing-box订阅', 'Base64订阅', '亲友自助门户']
    const esc = (v: string) => `"${String(v || '').replace(/"/g, '""')}"`
    const rows = deliveredUsers.map((u) =>
      [u.username, u.password, u.sub_url, u.clash_url, u.surge_url, u.singbox_url, u.base64_url, u.user_portal_url]
        .map(esc)
        .join(','),
    )
    const csv = '\uFEFF' + [header.map(esc).join(','), ...rows].join('\n')
    const ok = downloadBlob(csv, `w-ui-users-${new Date().toISOString().slice(0, 10)}.csv`, 'text/csv;charset=utf-8')
    if (!ok) return notify('无法导出 CSV 清单，请重试', 'err')
    notify('已发起完整 CSV 清单下载')
  }

  const stageSteps: Array<{ id: WizardStage; label: string }> = [
    { id: 0, label: '0. 选场景' },
    { id: 1, label: '1. 前期准备' },
    { id: 2, label: '2. 中期搭建' },
    { id: 3, label: '3. 后期分发' },
    { id: 4, label: '4. 执行交付' },
  ]

  const isOnlyVlessDelivered = deliveredProtos.length === 1 && deliveredProtos[0] === 'vless'

  return (
    <div className="space-y-4">
      {/* Top Wizard Header & Stepper (dedicated header when inside Server Tuning or Node Brutal tool!) */}
      <div className="m-card px-4 py-3 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <DroolCatIcon size={24} />
          <div>
            <div className="text-sm font-bold tracking-tight flex items-center gap-2">
              {droolToolView === 'tcpfit'
                ? '流口水模式 · 一键服务器加速'
                : droolToolView === 'brutal'
                  ? '流口水模式 · 节点狂暴加速'
                  : '流口水模式'}
              <span className="text-[10px] px-2 py-0.5 rounded-full m-rose-pill font-semibold">
                {droolToolView === 'tcpfit'
                  ? '服务器级调优'
                  : droolToolView === 'brutal'
                    ? '节点级优化'
                    : '新手傻瓜向导'}
              </span>
            </div>
            <div className="text-[11px] m-muted">
              {droolToolView === 'tcpfit'
                ? '服务器内核网络调优 · 二选一自动提速 · 随时可还原出厂状态'
                : droolToolView === 'brutal'
                  ? '给 TCP 节点提速抗丢包 · 按服务器设一次带宽 · 手机电脑订阅零改动'
                  : '只填必要项 · 全程自动优选默认 · 零技术门槛直出多端订阅'}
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
            返回选场景总览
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
          切回专业控制台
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
              返回选场景总览
            </button>
          ) : stage > 0 && !executing ? (
            <button
              type="button"
              onClick={() => leaveRun(() => setStage(0))}
              className="text-[11px] px-2.5 py-1 rounded-full m-card border m-border m-muted hover:opacity-80 cursor-pointer"
            >
              重新选场景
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
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
            {PRESETS.map((p) => (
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
                    <span className={`text-[10px] px-2.5 py-0.5 rounded-full font-semibold ${p.badgeClass}`}>
                      {p.badge}
                    </span>
                  </div>
                  <div>
                    <div className="text-sm font-bold tracking-tight group-hover:underline">{p.title}</div>
                    <p className="text-xs m-muted leading-relaxed mt-1 mb-0">{p.subtitle}</p>
                  </div>
                  <div className="flex flex-wrap gap-1.5 pt-1">
                    {p.defaults.map((d) => (
                      <span key={d} className="text-[10px] px-2 py-0.5 rounded-lg m-subtle m-muted">
                        {d}
                      </span>
                    ))}
                  </div>
                </div>
                <div
                  className="inline-flex items-center justify-between pt-2 border-t m-border text-xs font-semibold"
                  style={{ color: 'var(--m-cocoa)' }}
                >
                  <span>一键按此引导开始</span>
                  <ArrowRight className="w-3.5 h-3.5 group-hover:translate-x-0.5 transition-transform" />
                </div>
              </button>
            ))}
          </div>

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
                    <span>一键服务器加速（TCPFit）</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill font-semibold">服务器级调优</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    优化整机 BBR / FQ 队列与安全大缓冲，支持 3 秒基础调优或全自动实测防限速，随时无损还原。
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
                去服务器调优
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
                    <span>节点狂暴加速（S13 Brutal）</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-rose-pill font-semibold">融合首包秒开</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    统一主力加速引擎！晚高峰抗丢包拉满网速，可选融合首包双发抢跑，每台机器填一次带宽即可长期共用。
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
                去节点狂暴加速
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
                    <span>4 阶段自由积木向导</span>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-violet-pill font-semibold">自由排列组合</span>
                  </div>
                  <div className="text-xs m-muted mt-1 leading-relaxed">
                    选机器体检 → 多选协议 / 双栈 / 链式 / 限额 → 设多人发车 / 限流 / 分流 → 一键直出。
                  </div>
                </div>
              </div>
              <button
                type="button"
                onClick={() => applyPreset('custom')}
                className="w-full px-4 py-2 rounded-xl tcpfit-tab-btn text-xs font-semibold whitespace-nowrap inline-flex items-center justify-center gap-1.5 hover:opacity-90 cursor-pointer"
              >
                <Layers className="w-3.5 h-3.5" />
                自定义自由拼装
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
                <span className="text-sm font-bold">第一步：选在哪台 VPS 上搭建</span>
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
                    {enablingLocal ? '正在启用本机...' : standaloneNode ? '启动本机节点' : '一键启用本机节点'}
                  </button>
                )}
                <button
                  type="button"
                  onClick={() => setShowNewVpsBox((v) => !v)}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-80 cursor-pointer"
                >
                  <Plus className="w-3.5 h-3.5" />
                  {showNewVpsBox ? '收起接入新机器' : '现场接入一台新 VPS'}
                </button>
              </div>
            </div>

            {loadingInit ? (
              <div className="text-xs m-muted py-4">正在读取可用服务器列表...</div>
            ) : nodes.length === 0 ? (
              <div className="p-5 rounded-xl m-subtle text-xs space-y-3">
                <div className="m-muted leading-relaxed">
                  当前面板还没有可用服务器。如果要在当前运行面板的这台机器上直接搭节点，点击下方按钮一键免命令启动本机节点即可；也可以接入远程 VPS。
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
                    {enablingLocal ? '正在启用本机节点...' : '一键启用本机节点（推荐 · 免输命令）'}
                  </button>
                  <button
                    type="button"
                    onClick={() => setShowNewVpsBox(true)}
                    className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-xl m-card border m-border font-medium hover:opacity-85 cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    现场接入一台远程 VPS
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
                              <span className="text-[10px] px-1.5 py-0.5 rounded-md m-teal-pill">本机</span>
                            )}
                          </div>
                          {chosen && <Check className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />}
                        </div>
                        <div className="mt-2 flex flex-wrap gap-1.5 text-[10px] m-muted font-mono">
                          <span>{n.public_ipv4 || n.public_host || '待上报 IP'}</span>
                          {n.has_ipv4 && <span className="px-1.5 py-0.2 rounded m-card border m-border">IPv4</span>}
                          {n.has_ipv6 && <span className="px-1.5 py-0.2 rounded m-teal-pill">IPv6 双栈</span>}
                        </div>
                      </button>
                    )
                  })}
                </div>
                {selectedNode && !selectedNode.online && (
                  <div className="p-3 rounded-xl m-subtle border m-border flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="m-muted">
                      {selectedNode.is_standalone
                        ? `本机节点「${selectedNode.name}」当前离线，点击右侧立即在本机同进程拉起。`
                        : `远程服务器「${selectedNode.name}」当前离线，可重新获取已自动适配 root / sudo 的安装命令。`}
                    </span>
                    {selectedNode.is_standalone ? (
                      <button
                        type="button"
                        disabled={enablingLocal}
                        onClick={enableLocalNode}
                        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
                        启动本机节点
                      </button>
                    ) : (
                      <button
                        type="button"
                        disabled={fetchingOfflineCmd}
                        onClick={() => fetchOfflineVpsInstallCmd(selectedNode)}
                        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg m-cocoa font-semibold hover:opacity-90 disabled:opacity-50 cursor-pointer"
                      >
                        {fetchingOfflineCmd ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Terminal className="w-3.5 h-3.5" />}
                        获取「{selectedNode.name}」安装命令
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
                  现场接入新 VPS（装完点一下检查，绿灯即连上）
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                  <input
                    className="m-input"
                    placeholder="给新机器起个名字 (如: 日本东京落地)"
                    value={newVpsName}
                    onChange={(e) => setNewVpsName(e.target.value)}
                  />
                  <SkinSelect
                    value={newVpsRegion}
                    onChange={setNewVpsRegion}
                    options={[
                      { value: 'US', label: 'US 美国' },
                      { value: 'JP', label: 'JP 日本' },
                      { value: 'SG', label: 'SG 新加坡' },
                      { value: 'HK', label: 'HK 香港' },
                      { value: 'GB', label: 'GB 英国' },
                      { value: 'DE', label: 'DE 德国' },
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
                    {creatingVps ? '生成中...' : '生成一键安装命令'}
                  </button>
                </div>

                {pendingVps && (
                  <div className="p-3 rounded-xl m-card border m-border space-y-2.5">
                    <div className="text-[11px] m-muted leading-relaxed">
                      1. 登录你的新 VPS 终端，直接粘贴运行这行安装命令（写入系统服务需管理员权限，命令已自动适配 root 与非 root 用户的 sudo 提权，无需手动加 sudo）：
                    </div>
                    <div className="flex items-center gap-2">
                      <code className="flex-1 text-[11px] font-mono p-2 rounded-lg m-subtle break-all">
                        {pendingVps.installCmd}
                      </code>
                      <button
                        type="button"
                        onClick={() => copyText(pendingVps.installCmd, '安装命令已复制')}
                        className="px-3 py-2 rounded-lg m-subtle hover:opacity-80 shrink-0 inline-flex items-center gap-1"
                      >
                        <Copy className="w-3.5 h-3.5" /> 复制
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
                        我装好了，点此检查上线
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
                <span className="text-sm font-bold">自动环境体检（真实探测，绝不瞎猜）</span>
              </div>
              <button
                type="button"
                disabled={!!checkingGate || preflighting || !selectedNodeId}
                onClick={() => runPreflight(selectedNodeId, true)}
                className="inline-flex items-center gap-1 px-3 py-1 rounded-full m-subtle text-[11px] font-medium hover:opacity-80"
              >
                <RefreshCw className={`w-3 h-3 ${preflighting ? 'animate-spin' : ''}`} />
                重新体检
              </button>
            </div>

            {preflighting && !preflight ? (
              <div className="text-xs m-muted py-4 flex items-center gap-2">
                <Loader2 className="w-4 h-4 animate-spin" />
                正在检测双栈 IP、BBR 状态、空闲端口与最快安全伪装域名...
              </div>
            ) : preflight ? (
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3 text-xs">
                {/* Network Stack */}
                <div className="p-3 rounded-xl m-subtle space-y-1">
                  <div className="text-[11px] m-muted">公网 IP 与双栈状态</div>
                  <div className="font-mono font-semibold truncate">
                    {preflight.node.public_ipv4 || preflight.node.public_host || '未检测到 IPv4'}
                  </div>
                  <div className="text-[11px]" style={{ color: preflight.node.has_ipv6 ? 'var(--m-teal)' : 'var(--m-muted)' }}>
                    {preflight.node.has_ipv6 ? `IPv6 双栈已就绪 (${preflight.node.public_ipv6})` : '当前为纯 IPv4 机器'}
                  </div>
                </div>

                {/* TCPFit Network Acceleration Card (suggests 3s Base Tune vs Full Auto Tune when untuned!) */}
                {(() => {
                  const rmemMB = Math.round((preflight.env.rmem_max_bytes || 0) / (1024 * 1024))
                  const isTuned = preflight.env.bbr_enabled && rmemMB >= 4
                  return (
                    <div className="p-3 rounded-xl m-subtle space-y-1.5">
                      <div className="text-[11px] m-muted">服务器网络加速 (TCPFit)</div>
                      <div className="font-semibold flex items-center gap-1.5">
                        <span
                          className={`w-2 h-2 rounded-full ${isTuned ? 'bg-emerald-500' : 'bg-amber-500'}`}
                        />
                        {isTuned
                          ? `已加速 · BBR (${preflight.env.default_qdisc || 'fq'}) · ${rmemMB}MB`
                          : '尚未调优（建议一键加速）'}
                      </div>
                      {!isTuned ? (
                        <div className="space-y-1.5">
                          <div className="text-[10px] m-muted leading-snug">
                            不想等待选基础调优(3秒)，想深度优化选全面调优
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
                              基础调优 (3秒)
                            </button>
                            {selectedNode && selectedNode.online && (
                              <button
                                type="button"
                                data-stage1-open-tcpfit="true"
                                onClick={() => setSimpleTcpFitModalNode(selectedNode)}
                                className="px-2 py-1 rounded-lg m-cocoa text-[10px] font-semibold inline-flex items-center gap-1 cursor-pointer"
                              >
                                <Gauge className="w-3 h-3" />
                                全面调优 (推荐)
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
                              一键调优 / 测速
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })()}

                {/* Free Ports + UFW Aware Status */}
                <div className="p-3 rounded-xl m-subtle space-y-1.5">
                  <div className="text-[11px] m-muted">当前选用的端口</div>
                  <div className="font-mono font-semibold">
                    {selectedProtos.map((p) => `${p.toUpperCase()}:${ports[p] || '未填写'}`).join(' · ')}
                  </div>
                  {!preflight.env_checked ? (
                    <div className="text-[11px] m-muted">未收到目标节点的环境信息，端口占用情况尚未核实。</div>
                  ) : isFirewallActive && blockedPrimary.length > 0 ? (
                    <div className="space-y-1">
                      <div className="text-[11px] text-amber-600 font-medium">本机 {activeFirewallLabel} 防火墙尚未放行该端口</div>
                      {canOpenPrimary && (
                        <button
                          type="button"
                          disabled={!!checkingGate || preflighting || !selectedNodeId}
                          onClick={openLocalUFWPorts}
                          data-open-ufw="true"
                          className="px-2.5 py-1 rounded-lg m-cocoa text-[10px] font-semibold inline-flex items-center gap-1"
                        >
                          {checkingGate === 'ufw_open' ? (
                            <Loader2 className="w-3 h-3 animate-spin" />
                          ) : (
                            <ShieldCheck className="w-3 h-3" />
                          )}
                          一键放行本机 {activeFirewallLabel} 主端口
                        </button>
                      )}
                    </div>
                  ) : isFirewallActive ? (
                    <div className="text-[11px]" style={{ color: 'var(--m-teal)' }}>
                      已核对主端口的 {activeFirewallLabel} 放行规则
                    </div>
                  ) : (
                    <div className="text-[11px] m-muted">
                      手动修改端口后请重新核对占用情况。
                    </div>
                  )}
                </div>

                {/* Safe Non-CF SNI */}
                <div className="p-3 rounded-xl m-subtle space-y-1">
                  <div className="text-[11px] m-muted">优选非 CF 安全伪装域名</div>
                  <div className="font-mono font-semibold truncate" style={{ color: 'var(--m-teal)' }}>
                    {realitySni}
                  </div>
                  <div className="text-[11px] m-muted">
                    {preflight.sni_candidates?.find((c) => c.domain === realitySni)?.rtt_ms
                      ? `实测 TLS1.3+H2 · ${preflight.sni_candidates.find((c) => c.domain === realitySni)?.rtt_ms}ms · 非 CF 安全`
                      : '已通过反 Cloudflare 偷流量校验'}
                  </div>
                </div>
              </div>
            ) : null}
          </div>

          {/* 1C: Human-in-the-Loop External Check Gates */}
          <div className="m-card p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                {enableFirewallGate || enableCFCDN ? (
                  <AlertTriangle className="w-4 h-4" style={{ color: 'var(--m-amber)' }} />
                ) : (
                  <ShieldCheck className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                )}
                <span className="text-sm font-bold">
                  {enableFirewallGate || enableCFCDN
                    ? '需要你在面板外配合的检查清单（做好回来点检查）'
                    : '外部操作检查清单（当前方案免外部配置，可选展开）'}
                </span>
              </div>
              <div className="flex items-center gap-3 text-xs">
                <label className="inline-flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={enableFirewallGate}
                    onChange={(e) => setEnableFirewallGate(e.target.checked)}
                  />
                  <span>云防火墙放行检查</span>
                </label>
                <label className="inline-flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={enableCFCDN}
                    onChange={(e) => {
                      setEnableCFCDN(e.target.checked)
                      if (e.target.checked && !selectedProtos.includes('vmess')) {
                        setSelectedProtos((prev) => [...prev, 'vmess'])
                      }
                    }}
                  />
                  <span>套 Cloudflare CDN 域名检查</span>
                </label>
              </div>
            </div>

            {!enableFirewallGate && !enableCFCDN && (
              <div className="p-3.5 rounded-xl m-subtle text-xs m-muted">
                当前方案无需额外的外部域名配置！如果你的云服务器（阿里云 / 腾讯云 / AWS / Oracle / Vultr）有安全组防火墙，记得放行上方分配的端口，也可以勾选右上角开关进行一键检查。
              </div>
            )}

            {/* Gate 1: Cloud Firewall / Security Group */}
            {enableFirewallGate && (
              <div
                className="p-4 rounded-2xl border space-y-3 text-xs"
                style={{ background: 'var(--m-amber-soft)', borderColor: 'var(--m-amber)' }}
              >
                <div className="font-bold flex items-center justify-between gap-2">
                  <span>检查节点监听端口与本机防火墙</span>
                  {firewallCheck?.passed && (
                    <span className="px-2 py-0.5 rounded-full m-teal-pill text-[10px]">监听端口检查通过</span>
                  )}
                </div>
                <ol className="list-decimal pl-5 space-y-1 leading-relaxed m-0">
                  <li>打开你的 VPS 控制台（阿里云 / 腾讯云 / AWS / Oracle / Vultr 等）→ 找到「安全组 / 防火墙 (Firewall)」。</li>
                  <li>
                    添加入站放行规则：
                    {selectedProtos.map((p) => (
                      <code key={p} className="mx-1 px-1.5 py-0.5 rounded bg-black/10 font-mono font-bold">
                        {transports(p).join('/').toUpperCase()} {ports[p] || '未填写'}
                      </code>
                    ))}
                    {selectedProtos.includes('hysteria2') && hy2PortHop.trim() && (
                      <code className="mx-1 px-1.5 py-0.5 rounded bg-black/10 font-mono font-bold">
                        UDP {hy2PortHop.trim()} (端口跳跃)
                      </code>
                    )}
                    ，来源填 <code className="font-mono">0.0.0.0/0</code>（双栈可同时放行 <code className="font-mono">::/0</code>）。
                  </li>
                  <li>点击检查后会核对所选协议的监听端口。云安全组和跳跃范围请另行确认。</li>
                </ol>
                <div className="flex flex-wrap items-center gap-3">
                  <button
                    type="button"
                    disabled={!!checkingGate || preflighting || !selectedNodeId}
                    onClick={checkFirewallGate}
                    data-check-gate="firewall"
                    className="px-4 py-1.5 rounded-xl m-cocoa font-semibold inline-flex items-center gap-1.5"
                  >
                    {checkingGate === 'firewall' ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin" />
                    ) : (
                      <ShieldCheck className="w-3.5 h-3.5" />
                    )}
                    我放行好了，点此检查
                  </button>
                  {blockedPrimary.length > 0 && canOpenPrimary && (
                      <button
                        type="button"
                        disabled={!!checkingGate || preflighting || !selectedNodeId}
                        onClick={openLocalUFWPorts}
                        data-gate-open-ufw="true"
                        className="skin-btn-rose px-3.5 py-1.5 rounded-xl font-semibold inline-flex items-center gap-1.5 cursor-pointer"
                      >
                        {checkingGate === 'ufw_open' ? (
                          <Loader2 className="w-3.5 h-3.5 animate-spin" />
                        ) : (
                          <Zap className="w-3.5 h-3.5" />
                        )}
                        一键放行本机 {activeFirewallLabel} 主端口
                      </button>
                    )}
                  {firewallCheck && (
                    <span
                      className={`font-medium ${
                        firewallCheck.passed ? 'text-emerald-700 dark:text-emerald-300' : 'text-red-600 dark:text-red-300'
                      }`}
                    >
                      {firewallCheck.message}
                    </span>
                  )}
                </div>
              </div>
            )}

            {/* Gate 2: Cloudflare CDN DNS Check Gate */}
            {enableCFCDN && (
              <div
                className="p-4 rounded-2xl border space-y-3 text-xs"
                style={{ background: 'var(--m-violet-soft)', borderColor: 'var(--m-violet)' }}
              >
                <div className="font-bold flex items-center justify-between gap-2">
                  <span>检查门 B：Cloudflare 域名解析与橙色小黄云检查</span>
                  {dnsCheck?.passed && (
                    <span className="px-2 py-0.5 rounded-full m-teal-pill text-[10px]">DNS 已命中 CF 橙云</span>
                  )}
                </div>
                <ol className="list-decimal pl-5 space-y-1 leading-relaxed m-0">
                  <li>
                    登录 Cloudflare 面板 → 进入你的域名 → <b>DNS 记录</b> → 添加一条 <code className="font-mono">A</code> 记录指向当前 VPS IP：
                    <code className="ml-1 px-1.5 py-0.5 rounded bg-black/10 font-mono font-bold">
                      {preflight?.node?.public_ipv4 || selectedNode?.public_ipv4 || '你的VPS公网IP'}
                    </code>
                  </li>
                  <li>
                    确保该记录右侧的代理状态为 <b>橙色小黄云 (Proxied / 已代理)</b>，并在 SSL/TLS 页面设为 <b>Full（完全）</b>。
                  </li>
                  <li>在下方填入你刚解析好的完整域名，点击检查按钮，后端会真实解析 DNS 验证是否命中 Cloudflare 网段！</li>
                </ol>
                <div className="grid grid-cols-1 sm:grid-cols-12 gap-2">
                  <input
                    className="m-input sm:col-span-6 font-mono"
                    placeholder="填入你的 CF 域名，例如 cdn.example.com"
                    value={cfDomain}
                    onChange={(e) => {
                      setCfDomain(e.target.value)
                    }}
                    data-cf-domain-input="true"
                  />
                  <input
                    className="m-input sm:col-span-3 font-mono"
                    placeholder="WS 路径，如 /w-cdn"
                    value={cfPath}
                    onChange={(e) => setCfPath(e.target.value)}
                  />
                  <button
                    type="button"
                    disabled={!!checkingGate || preflighting || !selectedNodeId}
                    onClick={checkCFDNSGate}
                    data-check-gate="dns"
                    className="sm:col-span-3 px-3.5 py-2 rounded-xl m-cocoa font-semibold inline-flex items-center justify-center gap-1.5"
                  >
                    {checkingGate === 'dns' ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin" />
                    ) : (
                      <Globe className="w-3.5 h-3.5" />
                    )}
                    检查 DNS 解析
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

          {/* Stage 1 Bottom Action Bar */}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <button
              type="button"
              onClick={() => setStage(0)}
              className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium inline-flex items-center gap-1.5"
            >
              <ArrowLeft className="w-3.5 h-3.5" />
              返回选场景
            </button>
            <div className="flex flex-wrap items-center gap-2.5">
              {(preset === 'quick_vless' || preset === 'anytls_modern') && selectedNodeId > 0 && (
                <button
                  type="button"
                  disabled={preflighting || !!checkingGate}
                  onClick={startPipeline}
                  data-quick-launch="true"
                  className="skin-btn-rose px-5 py-2.5 rounded-xl text-xs font-bold shadow-sm inline-flex items-center gap-1.5 hover:opacity-90 cursor-pointer"
                >
                  <Play className="w-3.5 h-3.5" />
                  跳过微调 · 按最优默认直接出订阅！
                </button>
              )}
              <button
                type="button"
                disabled={!selectedNodeId}
                onClick={() => setStage(2)}
                data-next-stage="2"
                className="px-5 py-2.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 hover:opacity-90 disabled:opacity-50"
              >
                下一步：选协议与增强积木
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
                  第二步：勾选要部署的节点协议（可多选同时建）
                </div>
                <div className="text-[11px] m-muted mt-0.5">
                  全部自动生成防碰撞端口、密钥和 5 年自签证书；你也可以直接微调端口号。
                </div>
              </div>
              <input
                className="m-input w-48"
                placeholder={`节点名称前缀 (默认 ${selectedNode?.name || 'W-UI'})`}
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
                          <span className="m-muted">{p.id === 'hysteria2' ? 'UDP 端口' : 'TCP 端口'}</span>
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
                              <span className="m-muted">安全伪装 SNI</span>
                              <input
                                className="m-input w-40 py-1 font-mono"
                                value={realitySni}
                                onChange={(e) => setRealitySni(e.target.value)}
                              />
                            </div>
                            {preflight?.sni_candidates && preflight.sni_candidates.length > 0 && (
                              <div className="flex flex-wrap gap-1">
                                {preflight.sni_candidates
                                  .filter((c) => !c.is_cloudflare && c.reachable)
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
                                <span className="m-muted">自有域名正规证书 (可选)</span>
                                <span className="text-[10px] m-muted">留空=免域名自签SHA256</span>
                              </div>
                              <input
                                className="m-input w-full py-1 font-mono"
                                placeholder="留空自动自签；填自有域名自动 ACME"
                                value={tlsOwnDomain}
                                onChange={(e) => setTlsOwnDomain(e.target.value)}
                              />
                            </div>
                            {p.id === 'hysteria2' && (
                              <>
                                <label className="flex items-center justify-between cursor-pointer">
                                  <span className="m-muted">开启 Salamander 防识别混淆</span>
                                  <input
                                    type="checkbox"
                                    checked={hy2UseObfs}
                                    onChange={(e) => setHy2UseObfs(e.target.checked)}
                                  />
                                </label>
                                <div className="flex items-center justify-between gap-2">
                                  <span className="m-muted">UDP 端口跳跃 (可选)</span>
                                  <input
                                    className="m-input w-32 py-1 font-mono"
                                    placeholder="如 20000-20999"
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
                {showMoreProtos ? '收起更多协议' : '展开更多协议（Trojan / VMess / Shadowsocks / SOCKS5 / HTTP）'}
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
                              <span className="m-muted">监听端口</span>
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
                                  { value: '2022-blake3-aes-128-gcm', label: '2022-blake3-aes-128-gcm (推荐)' },
                                  { value: '2022-blake3-aes-256-gcm', label: '2022-blake3-aes-256-gcm' },
                                  { value: 'aes-256-gcm', label: 'aes-256-gcm (老旧客户端兼容)' },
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
                  双栈入/出口分流
                  {preflight?.node?.has_ipv6 && (
                    <span className="text-[10px] px-1.5 py-0.5 rounded-full m-teal-pill">已检出双栈</span>
                  )}
                </div>
                <input
                  type="checkbox"
                  checked={enableDualStackOpt}
                  onChange={(e) => setEnableDualStackOpt(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                典型玩法：入口走优化的 IPv4 线路，出口走干净的 IPv6 落地访问网站，自动容灾回退。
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
                      V4 入口 + V6 干净出口
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setEntryIpMode('dual_prefer_v4')
                        setExitIpMode('dual_prefer_v4')
                      }}
                      className="px-2.5 py-1 rounded-lg m-subtle text-[11px]"
                    >
                      默认双栈优先 V4
                    </button>
                  </div>
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <div className="text-[10px] m-muted mb-1">入口 IP 策略</div>
                      <SkinSelect
                        value={entryIpMode}
                        onChange={setEntryIpMode}
                        options={[
                          { value: 'dual_prefer_v4', label: '双栈优先 V4' },
                          { value: 'dual_prefer_v6', label: '双栈优先 V6' },
                          { value: 'ipv4_only', label: '仅 IPv4' },
                          { value: 'ipv6_only', label: '仅 IPv6' },
                        ]}
                        size="sm"
                        className="w-full"
                        testId="drool-entry-ip"
                      />
                    </div>
                    <div>
                      <div className="text-[10px] m-muted mb-1">出口 IP 策略</div>
                      <SkinSelect
                        value={exitIpMode}
                        onChange={setExitIpMode}
                        options={[
                          { value: 'dual_prefer_v4', label: '双栈优先 V4' },
                          { value: 'dual_prefer_v6', label: '双栈优先 V6' },
                          { value: 'ipv4_only', label: '仅 IPv4' },
                          { value: 'ipv6_only', label: '仅 IPv6' },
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
                  链式代理 / 接家宽 IP
                </div>
                <input
                  type="checkbox"
                  checked={enableChain}
                  onChange={(e) => setEnableChain(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                每个选中的协议入口都会绑定同一个出口，可选另一台服务器或外部 SOCKS5 / HTTP 代理。混编的外部订阅保持原配置。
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
                      接 SOCKS5 / HTTP 家宽
                    </button>
                    <button
                      type="button"
                      onClick={() => setChainKind('vps')}
                      className={`flex-1 py-1 rounded-lg text-[11px] font-medium ${
                        chainKind === 'vps' ? 'm-cocoa' : 'm-subtle m-muted'
                      }`}
                    >
                      串第 2 台 VPS ({otherNodes.length})
                    </button>
                  </div>
                  <input
                    className="m-input w-full"
                    placeholder={selectedProtos.length > 1 ? '链路名称（自动附加协议名）' : '链路显示名称'}
                    value={chainDisplayName}
                    onChange={(e) => setChainDisplayName(e.target.value)}
                  />
                  {chainKind === 'external_uri' ? (
                    <input
                      className="m-input w-full font-mono"
                      placeholder="粘贴 SOCKS5 或 HTTP 代理链接"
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
                        { value: 0, label: '请选择落地 VPS...' },
                        ...otherNodes.map((n) => ({
                          value: n.id,
                          label: `${n.name} (${n.online ? '在线' : '离线'})`,
                        })),
                      ]}
                      className="w-full"
                      testId="drool-chain-node"
                    />
                  ) : (
                    <div className="text-[11px] text-amber-600">
                      目前面板只有 1 台机器，可返回第一步点击「现场接入一台新 VPS」。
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
                  节点月流量配额保护
                </div>
                <input
                  type="checkbox"
                  checked={enableNodeQuota}
                  onChange={(e) => setEnableNodeQuota(e.target.checked)}
                />
              </label>
              <p className="text-[11px] m-muted m-0">
                防止 VPS 跑超商家月流量包被停机或扣天价超额账单，设好上限与重置日自动监控。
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
                      <div className="text-[10px] m-muted mb-1">自定义月流量 (GB)</div>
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
                      <div className="text-[10px] m-muted mb-1">每月重置日 (1~28)</div>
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
              上一步：机器与体检
            </button>
            <button
              type="button"
              disabled={!selectedProtos.length || preflighting || !!checkingGate}
              onClick={reviewQuota}
              data-next-stage="3"
              className="px-5 py-2.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5 hover:opacity-90 disabled:opacity-50"
            >
              下一步：人数、限流与分流规则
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
                第三步：几个人用？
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
                  <div className="font-bold">单人自用</div>
                  <div className="text-[11px] m-muted mt-0.5">开 1 个独立账号，最简单直接</div>
                </button>
                <button
                  type="button"
                  onClick={() => setUserMode('batch')}
                  data-user-mode="batch"
                  className={`p-3 rounded-2xl border text-left transition ${
                    userMode === 'batch' ? 'border-[var(--m-rose)] m-subtle' : 'm-border'
                  }`}
                >
                  <div className="font-bold">多人合租 / 发车</div>
                  <div className="text-[11px] m-muted mt-0.5">填人数 N，一键批量出 N 份独立订阅</div>
                </button>
              </div>

              {userMode === 'solo' ? (
                <div className="space-y-3">
                  <div>
                    <label className="block m-muted mb-1">自用账号名</label>
                    <input
                      className="m-input w-full font-mono"
                      value={soloUsername}
                      onChange={(e) => setSoloUsername(e.target.value)}
                      placeholder="例如 me 或 mynode"
                    />
                  </div>
                </div>
              ) : (
                <div className="space-y-3">
                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <label className="m-muted">开户人数 N (1 ~ 50 人)</label>
                      <span className="font-bold font-mono" style={{ color: 'var(--m-rose)' }}>
                        {batchCount} 人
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
                    <label className="block m-muted mb-1">批量账号前缀</label>
                    <input
                      className="m-input w-full font-mono"
                      value={batchPrefix}
                      onChange={(e) => setBatchPrefix(e.target.value)}
                      placeholder="如 friend"
                    />
                    <div className="text-[11px] m-muted mt-1">
                      将自动生成：<code className="font-mono">{batchPrefix || 'friend'}01</code> ~{' '}
                      <code className="font-mono">
                        {batchPrefix || 'friend'}
                        {String(batchCount).padStart(2, '0')}
                      </code>
                    </div>
                  </div>
                </div>
              )}

              <div>
                <label className="block m-muted mb-1">自动创建的套餐名称</label>
                <input
                  className="m-input w-full"
                  value={planName}
                  onChange={(e) => setPlanName(e.target.value)}
                />
              </div>
            </div>

            {/* 3B: Plan Limits Quick Chips */}
            <div className="lg:col-span-7 m-card p-5 space-y-4 text-xs">
              <div className="font-bold text-sm flex items-center gap-2">
                <Shield className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
                流控与防分享限制（点一下快捷芯片就行）
              </div>

              {/* Monthly Traffic */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">每人每月可用流量</span>
                  <span className="font-mono font-semibold">{Number(trafficGB) > 0 ? `${trafficGB} GB` : trafficGB && Number(trafficGB) === 0 ? '不限流量' : '请检查额度'}</span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  {[0, 50, 100, 200, 500].map((v) => (
                    <button
                      key={v}
                      type="button"
                      onClick={() => setTrafficGB(String(v))}
                      className={`px-3 py-1 rounded-full font-medium ${
                        trafficGB === String(v) ? 'm-cocoa' : 'm-subtle m-muted hover:opacity-80'
                      }`}
                    >
                      {v === 0 ? '不限' : `${v} GB`}
                    </button>
                  ))}
                  <input
                    type="number"
                    min={0}
                    step="any"
                    className="m-input w-24 py-1 font-mono"
                    placeholder="自定义 GB"
                    value={trafficGB}
                    onChange={(e) => setTrafficGB(e.target.value)}
                  />
                </div>
              </div>

              {/* Speed Limit */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">每人平滑限速（防止单人跑满带宽）</span>
                  <span className="font-mono font-semibold">{Number(speedMbps) > 0 ? `${speedMbps} Mbps` : speedMbps && Number(speedMbps) === 0 ? '不限速' : '请检查限速'}</span>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  {[0, 50, 100, 200, 500].map((v) => (
                    <button
                      key={v}
                      type="button"
                      onClick={() => setSpeedMbps(String(v))}
                      className={`px-3 py-1 rounded-full font-medium ${
                        speedMbps === String(v) ? 'm-cocoa' : 'm-subtle m-muted hover:opacity-80'
                      }`}
                    >
                      {v === 0 ? '不限速' : `${v} Mbps`}
                    </button>
                  ))}
                  <input
                    type="number"
                    min={0}
                    step="any"
                    className="m-input w-24 py-1 font-mono"
                    placeholder="自定义 M"
                    value={speedMbps}
                    onChange={(e) => setSpeedMbps(e.target.value)}
                  />
                </div>
              </div>

              {/* Online IP Limit & Max Connections */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="m-muted">同时在线 IP 上限 (60s)</span>
                    <span className="font-mono font-semibold">{maxOnlineIPs > 0 ? `${maxOnlineIPs} 台` : '不限'}</span>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {[0, 2, 3, 5].map((v) => (
                      <button
                        key={v}
                        type="button"
                        onClick={() => setMaxOnlineIPs(v)}
                        className={`px-2.5 py-1 rounded-full font-medium ${
                          maxOnlineIPs === v ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {v === 0 ? '不限' : `${v} 台`}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="m-muted">最大并发连接数</span>
                    <span className="font-mono font-semibold">{maxConnections > 0 ? `${maxConnections}` : '不限'}</span>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {[0, 100, 200, 500].map((v) => (
                      <button
                        key={v}
                        type="button"
                        onClick={() => setMaxConnections(v)}
                        className={`px-2.5 py-1 rounded-full font-medium ${
                          maxConnections === v ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {v === 0 ? '不限' : `${v}`}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

              {/* Expire Days */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="m-muted">账号有效期</span>
                  <span className="font-mono font-semibold">{expireDays > 0 ? `${expireDays} 天` : '永久有效'}</span>
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {[
                    { v: 0, l: '永久' },
                    { v: 30, l: '30 天' },
                    { v: 90, l: '90 天' },
                    { v: 365, l: '365 天' },
                  ].map((o) => (
                    <button
                      key={o.v}
                      type="button"
                      onClick={() => setExpireDays(o.v)}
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
                <div className="font-bold">高星开源自动更新分流规则（国内直连 / AI / 流媒体）</div>
                <div className="flex flex-wrap gap-2">
                  {[
                    { id: 'metacubex_official', label: 'MetaCubeX 官方二进制规则（推荐）' },
                    { id: 'blackmatrix7', label: 'blackmatrix7 精细分流（已归档）' },
                    { id: 'loyalsoldier', label: 'Loyalsoldier 经典规则' },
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
                  <span>顺便混编一条备用机场订阅（可选）</span>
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
                      placeholder="机场备注名"
                      value={extSubName}
                      onChange={(e) => setExtSubName(e.target.value)}
                    />
                    <input
                      className="m-input sm:col-span-2 font-mono"
                      type="password"
                      autoComplete="new-password"
                      placeholder="粘贴 https:// 订阅链接或单条节点链接"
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
              上一步：修改协议
            </button>
            <button
              type="button"
              disabled={preflighting || !!checkingGate}
              onClick={startPipeline}
              data-start-build="true"
              className="skin-btn-rose px-6 py-2.5 rounded-xl text-xs font-bold shadow-md inline-flex items-center gap-2 hover:opacity-90 cursor-pointer"
            >
              <Play className="w-4 h-4" />
              开始一键搭建并出订阅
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
                自动编排施工进度
              </div>
              {execFailedStepId && !executing && (
                <button
                  type="button"
                  onClick={() => resumeRef.current?.()}
                  className="px-3.5 py-1.5 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5"
                >
                  <RotateCcw className="w-3.5 h-3.5" />
                  重试失败步骤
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
                      ? '完成'
                      : st.status === 'running'
                        ? '进行中'
                        : st.status === 'error'
                          ? '需处理'
                          : '等待'}
                  </span>
                </div>
              ))}
            </div>
          </div>

          {/* Delivery Dashboard (QR Code + Mainstream Client Links + Batch Export) */}
          {execFailedStepId === 'verify_live' && activeUser && (
            <div role="alert" className="m-card p-4 text-sm">
              账号已创建，订阅校验尚未通过。请先保存下方账号信息，重试仅重新校验。
            </div>
          )}
          {(execDone || execFailedStepId === 'verify_live') && activeUser && deliveryLinks && (
            <div className="space-y-4" data-delivery-ready={execDone}>
              {execDone && postPortCheck && !postPortCheck.passed && (
                <div role="status" className="m-card p-4 text-sm text-amber-600">{postPortCheck.message}</div>
              )}
              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                {/* Left: Local Offline SVG QR Code Card */}
                <div className="lg:col-span-4 m-card p-5 flex flex-col items-center justify-between gap-3">
                  <div className="w-full flex items-center justify-between">
                    <div className="text-xs font-bold flex items-center gap-1.5">
                      <QrCode className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                      手机扫码导入
                    </div>
                    <span className="text-[10px] px-2 py-0.5 rounded-full m-teal-pill">纯本地离线生成</span>
                  </div>

                  <div className="flex flex-wrap justify-center gap-1">
                    {(
                      [
                        { id: 'auto', label: '通用' },
                        { id: 'clash', label: 'Clash' },
                        { id: 'surge', label: 'Surge' },
                        { id: 'singbox', label: 'sing-box' },
                        { id: 'base64', label: '小火箭' },
                      ] as Array<{ id: ClientLinkKind; label: string }>
                    ).map((k) => (
                      <button
                        key={k.id}
                        type="button"
                        onClick={() => setQrKind(k.id)}
                        className={`px-2 py-0.5 rounded-full text-[10px] font-medium ${
                          qrKind === k.id ? 'm-cocoa' : 'm-subtle m-muted'
                        }`}
                      >
                        {k.label}
                      </button>
                    ))}
                  </div>

                  <QrCodeBox
                    value={deliveryLinks.qr[qrKind]}
                    label={`当前展示账号：${activeUser.username} (${qrKind.toUpperCase()})`}
                    downloadName={`w-ui-${activeUser.username}-${qrKind}`}
                  />
                </div>

                {/* Right: Full Mainstream Client Subscription Links & One-Click Deep Links */}
                <div className="lg:col-span-8 m-card p-5 space-y-4 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div>
                      <div className="text-sm font-bold">
                        全端主流客户端订阅中心 · <span className="font-mono">{activeUser.username}</span>
                      </div>
                      <div className="text-[11px] m-muted mt-0.5">
                        亲友门户初始密码：<code className="font-mono font-bold">{activeUser.password}</code> · 门户地址：
                        <code className="font-mono ml-1">{activeUser.user_portal_url}</code>
                      </div>
                    </div>
                    <button
                      type="button"
                      onClick={() => copyText(formatShareMessage(activeUser), '已复制完整发给朋友文案！')}
                      className="px-3.5 py-1.5 rounded-xl m-rose-pill font-semibold inline-flex items-center gap-1.5"
                    >
                      <Copy className="w-3.5 h-3.5" />
                      一键复制完整分享文案
                    </button>
                  </div>

                  {/* Primary Adaptive Universal Sub */}
                  <div className="p-3 rounded-xl m-subtle space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="font-semibold">通用自适应订阅链接（推荐 · 自动识别 Clash / Surge / sing-box / v2rayN）</span>
                      <button
                        type="button"
                        onClick={() => copyText(activeUser.sub_url, '已复制通用订阅链接')}
                        className="px-2.5 py-1 rounded-lg m-cocoa text-[11px] font-medium inline-flex items-center gap-1"
                      >
                        <Copy className="w-3 h-3" /> 复制
                      </button>
                    </div>
                    <div className="font-mono text-[11px] break-all m-muted" data-sub-url="auto">
                      {activeUser.sub_url}
                    </div>
                  </div>

                  {/* Dedicated Mainstream Clients Grid */}
                  {(() => {
                    const deep = deliveryLinks.deep
                    return (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                        {/* Clash / Mihomo */}
                        <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">Clash / Mihomo / FlClash / Stash</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-teal-pill">?t=clash</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.clash_url, '已复制 Clash 订阅链接')}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> 复制链接
                            </button>
                            <a
                              href={deep.clash}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> 一键导入 Clash
                            </a>
                          </div>
                        </div>

                        {/* Surge */}
                        <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">Surge (iOS / macOS 原生托管)</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-violet-pill">?t=surge</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.surge_url, '已复制 Surge 托管配置链接')}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> 复制托管链接
                            </button>
                            <a
                              href={deep.surge}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> 一键导入 Surge
                            </a>
                          </div>
                          {isOnlyVlessDelivered && (
                            <div className="text-[10px] text-amber-600 leading-snug">
                              提示：本次仅建了 VLESS，当前面板 Surge 导出暂不输出 VLESS；如需 Surge 可再加一个 AnyTLS 或 Trojan 节点。
                            </div>
                          )}
                        </div>

                        {/* sing-box */}
                        <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">sing-box (SFA / SFI / SFM)</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-teal-pill">?t=singbox</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.singbox_url, '已复制 sing-box 订阅链接')}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> 复制链接
                            </button>
                            <a
                              href={deep.singbox}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> 一键导入 sing-box
                            </a>
                          </div>
                        </div>

                        {/* Shadowrocket & v2rayN */}
                        <div className="p-3 rounded-xl border m-border space-y-2">
                          <div className="flex items-center justify-between">
                            <span className="font-bold">Shadowrocket / v2rayN / NekoBox</span>
                            <span className="text-[10px] px-1.5 py-0.5 rounded m-amber-pill">?t=base64</span>
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            <button
                              type="button"
                              onClick={() => copyText(activeUser.base64_url, '已复制 Base64 订阅链接')}
                              className="px-2.5 py-1 rounded-lg m-subtle font-medium inline-flex items-center gap-1"
                            >
                              <Copy className="w-3 h-3" /> 复制 Base64
                            </button>
                            <a
                              href={deep.shadowrocket}
                              className="px-2.5 py-1 rounded-lg m-cocoa font-medium inline-flex items-center gap-1"
                            >
                              <ExternalLink className="w-3 h-3" /> 唤起小火箭
                            </a>
                          </div>
                        </div>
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
                      多人发车全员清单（共 {deliveredUsers.length} 位独立账号）
                    </div>
                    <div className="flex flex-wrap gap-2">
                      <button
                        type="button"
                        onClick={copyAllBatchTxt}
                        className="px-3.5 py-1.5 rounded-xl m-subtle font-semibold inline-flex items-center gap-1.5 hover:opacity-80"
                      >
                        <Copy className="w-3.5 h-3.5" />
                        一键复制全部发车文案 (TXT)
                      </button>
                      <button
                        type="button"
                        onClick={exportBatchCSV}
                        className="px-3.5 py-1.5 rounded-xl m-cocoa font-semibold inline-flex items-center gap-1.5 hover:opacity-90"
                      >
                        <Download className="w-3.5 h-3.5" />
                        导出完整 CSV 表格
                      </button>
                    </div>
                  </div>

                  <div className="overflow-x-auto">
                    <table className="w-full text-left border-collapse">
                      <thead>
                        <tr className="border-b m-border m-muted text-[11px]">
                          <th className="py-2 pr-3">#</th>
                          <th className="py-2 pr-3">账号</th>
                          <th className="py-2 pr-3">初始密码</th>
                          <th className="py-2 pr-3">通用订阅链接</th>
                          <th className="py-2 text-right">快捷操作</th>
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
                                  {selectedRow ? '当前扫码中' : '显示二维码'}
                                </button>
                                <button
                                  type="button"
                                  onClick={() => copyText(formatShareMessage(u), `已复制 ${u.username} 分享文案`)}
                                  className="px-2.5 py-1 rounded-lg m-rose-pill text-[11px] font-medium"
                                >
                                  复制发朋友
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
                  节点与账号均已写入面板数据库，随时可以前往专业控制台查看实时流量或再次增删改。
                </div>
                <div className="flex flex-wrap gap-2">
                  <button
                    type="button"
                    onClick={() => leaveRun(() => onNavigate('users'))}
                    className="px-4 py-2 rounded-xl m-cocoa text-xs font-semibold inline-flex items-center gap-1.5"
                  >
                    <Users className="w-3.5 h-3.5" />
                    前往用户管理 / 订阅界面
                  </button>
                  <button
                    type="button"
                    onClick={() => leaveRun(() => onNavigate('nodes'))}
                    className="px-4 py-2 rounded-xl m-subtle text-xs font-semibold inline-flex items-center gap-1.5"
                  >
                    <Radio className="w-3.5 h-3.5" />
                    查看已建节点
                  </button>
                  <button
                    type="button"
                    onClick={() => leaveRun(() => setStage(0))}
                    className="px-4 py-2 rounded-xl m-card border m-border text-xs font-medium"
                  >
                    再搭一组新方案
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
