import { useAccess } from '../adminRole'
import { tr } from '../../shared/language.ts'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { NetworkButton } from './nodes/NetworkPanel'
import { checkNetwork, networkAdvice } from './nodes/networkCheck'
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Edit3,
  Eye,
  EyeOff,
  FileKey2,
  Flame,
  Globe,
  KeyRound,
  Loader2,
  Lock,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  Sparkles,
  Trash2,
  X,
} from 'lucide-react'
import { apiFetch, formatEntryExitLabel } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { RegionFlag } from '@shared/Flags'
import { TableSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { BrutalHostStatus, ExternalSubModel, InboundModel, NodeSummary, ToastFn } from '../types'
import { BrutalWorkbenchModal } from '../components/BrutalWorkbenchModal'
import { EditInboundModal } from './nodes/EditInboundModal'
import { buildInboundBrutalTogglePatch, describeNodeConfigSync, parseInboundSettings } from './nodes/inboundEdit'
import { MIN_BRUTAL_RATE_MBPS, parseMasterBrutalConfig } from './drool/brutalTask'
import { AddNodeWizardModal } from './nodes/AddNodeWizardModal'
import {
  cachedExternalSources, changeExternalSource, createExternalSource, externalInput, externalPreview,
  formatExternalSyncNotice, loadExternalSources, syncExternalSource,
} from './nodes/externalSources'

interface HostBrutalReadiness {
  checked: boolean
  loaded: boolean
  supported: boolean
  rateConfigured: boolean
  defaultEngine: string
  unsupportedReason?: string
  engineLabel?: string
}

const BRUTAL_READY_CACHE_TTL_MS = 60_000
const hostBrutalCache = new Map<number, { data: HostBrutalReadiness; ts: number }>()

function readFreshBrutalCache(nodeId: number): HostBrutalReadiness | null {
  const entry = hostBrutalCache.get(nodeId)
  if (!entry) return null
  if (Date.now() - entry.ts > BRUTAL_READY_CACHE_TTL_MS) {
    hostBrutalCache.delete(nodeId)
    return null
  }
  return entry.data
}

function parseCmdOutput(raw: any): any {
  if (typeof raw !== 'string') return raw
  const s = raw.trim()
  if (!s) return null
  try {
    return JSON.parse(s)
  } catch {
    return null
  }
}

export const NodesPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const mountedRef = useRef(true)
  const access = useAccess()
  const manageHost = access.servers === 'write'
  const [nodes, setNodes] = useState<NodeSummary[]>(() => readSwrCache<NodeSummary[]>('./api/nodes') || [])
  const [inbounds, setInbounds] = useState<InboundModel[]>(() => readSwrCache<InboundModel[]>('./api/inbounds') || [])
  const [extSubs, setExtSubs] = useState(cachedExternalSources)
  const [extLoadFailed, setExtLoadFailed] = useState(false)
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/inbounds'))
  const [hideAddr, setHideAddr] = useState(false)
  const [protoFilter, setProtoFilter] = useState('ALL')
  const [search, setSearch] = useState('')
  const [extOpen, setExtOpen] = useState(false)
  const [wizardOpen, setWizardOpen] = useState(false)
  const [editingInb, setEditingInb] = useState<InboundModel | null>(null)
  const [brutalModalOpen, setBrutalModalOpen] = useState(false)
  const [brutalModalNodeId, setBrutalModalNodeId] = useState<number | undefined>(undefined)
  const [hostBrutalMap, setHostBrutalMap] = useState<Record<number, HostBrutalReadiness>>(() => {
    const init: Record<number, HostBrutalReadiness> = {}
    const now = Date.now()
    hostBrutalCache.forEach((v, k) => {
      if (now - v.ts <= BRUTAL_READY_CACHE_TTL_MS) {
        init[k] = v.data
      }
    })
    return init
  })
  const [togglingBrutalId, setTogglingBrutalId] = useState<number | null>(null)

  // --- 外部订阅导入表单 ---
  const [extName, setExtName] = useState('')
  const [extType, setExtType] = useState<'sub_url' | 'manual_uri'>('manual_uri')
  const [extBody, setExtBody] = useState('')
  const [extTags, setExtTags] = useState(tr('外部', 'External'))
  const [preview] = useState(externalPreview)
  const [extPreview, setExtPreview] = useState<number | 'pending' | null>(null)
  const [pendingExt, setPendingExt] = useState(() => new Set<number>())
  const savingExt = pendingExt.has(0)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      preview.cancel()
    }
  }, [preview])

  const probeNodeBrutal = async (nodeId: number, force = false): Promise<HostBrutalReadiness | null> => {
    if (!force) {
      const cached = readFreshBrutalCache(nodeId)
      if (cached) {
        if (mountedRef.current) {
          setHostBrutalMap((prev) => (prev[nodeId] === cached ? prev : { ...prev, [nodeId]: cached }))
        }
        return cached
      }
    }
    try {
      const res = await apiFetch(`./api/nodes/${nodeId}/cmd`, {
        method: 'POST',
        body: JSON.stringify({ action: 'brutal_detect', payload: {} }),
      })
      if (res?.ok === false) return null
      const st = parseCmdOutput(res?.output) as BrutalHostStatus | null
      if (!st) return null
      const srv = nodeById[nodeId]
      const masterCfg = parseMasterBrutalConfig(srv?.brutal_config_json)
      const effectiveCfg = masterCfg || st.config
      const ready: HostBrutalReadiness = {
        checked: true,
        loaded: Boolean(st.brutal_loaded),
        supported: Boolean(st.brutal_supported || st.brutal_loaded),
        rateConfigured: Boolean(effectiveCfg?.rate_configured) && Number(effectiveCfg?.total_rate_mbps || 0) >= MIN_BRUTAL_RATE_MBPS,
        defaultEngine: 'brutal',
        unsupportedReason: st.brutal_unsupported_reason || '',
        engineLabel: 'Brutal',
      }
      hostBrutalCache.set(nodeId, { data: ready, ts: Date.now() })
      if (mountedRef.current) {
        setHostBrutalMap((prev) => ({ ...prev, [nodeId]: ready }))
      }
      return ready
    } catch {
      return null
    }
  }

  const probeOnlineNodesBrutal = (nodeList: NodeSummary[], force = false) => {
    if (!manageHost) return
    const targets = nodeList.filter((n) => n.online && !n.monitor_only)
    targets.forEach((n) => {
      if (!force && readFreshBrutalCache(n.id)) return
      void probeNodeBrutal(n.id, force)
    })
  }

  // --- 保存已完成，诊断失败只提示核对，避免管理员重复新建 ---
  const diagnoseAfterSave = async (nodeID: number, entry: number) => {
    if (!manageHost) return
    try {
      const report = await checkNetwork(nodeID, undefined, [entry])
      if (!mountedRef.current) return
      if (report.warning) return notify(report.warning, 'err')
      if (!report.rows.length) return notify(tr('未收到该入口的状态，请重新诊断', 'No status received for this entry. Run diagnostics again.'))
      for (const row of report.rows) {
        const issue = row.risk || networkAdvice(row)
        if (issue) return notify(`${row.port}/${row.protocol.toUpperCase()} · ${issue}`)
      }
    } catch {
      if (mountedRef.current) notify(tr('配置已保存，网络状态未确认，请点击网络诊断', 'Settings saved. Run network diagnostics to confirm connectivity.'))
    }
  }

  // --- 订阅列表独立刷新，避免触发与其无关的主机检测 ---
  const loadExternal = async () => {
    try {
      const list = await loadExternalSources()
      if (!mountedRef.current) return
      setExtSubs(list)
      setExtLoadFailed(false)
    } catch (err: any) {
      if (mountedRef.current && err?.name !== 'AbortError') setExtLoadFailed(true)
    }
  }

  const loadAll = async (forceBrutalRefresh = false) => {
    try {
      const [ns, inbs] = await Promise.all([
        fetchSwr<NodeSummary[]>('./api/nodes'),
        fetchSwr<InboundModel[]>('./api/inbounds'),
      ])
      if (!mountedRef.current) return
      const list = ns || []
      setNodes(list)
      setInbounds(inbs || [])
      probeOnlineNodesBrutal(list, forceBrutalRefresh)
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      if (mountedRef.current) {
        notify(err.message || tr('加载节点失败', 'Failed to load nodes'), 'err')
      }
    } finally {
      if (mountedRef.current) {
        setLoaded(true)
      }
    }
  }

  useEffect(() => {
    loadAll()
    void loadExternal()
  }, [])

  const nodeById = useMemo(() => {
    const m: Record<number, NodeSummary> = {}
    nodes.forEach((n) => (m[n.id] = n))
    return m
  }, [nodes])

  const parsedSettingsById = useMemo(() => {
    const m: Record<number, Record<string, any>> = {}
    inbounds.forEach((inb) => {
      try {
        m[inb.ID] = JSON.parse(inb.SettingsJSON || '{}') as Record<string, any>
      } catch {
        m[inb.ID] = {}
      }
    })
    return m
  }, [inbounds])

  const filteredInbounds = useMemo(() => {
    return inbounds.filter((inb) => {
      const p = inb.Protocol.toUpperCase()
      if (protoFilter !== 'ALL') {
        if (protoFilter === 'SS2022') {
          if (!p.startsWith('SS') && p !== 'SHADOWSOCKS') return false
        } else if (protoFilter === 'DIRECT') {
          if (p !== 'SOCKS5' && p !== 'SOCKS' && p !== 'HTTP') return false
        } else if (p !== protoFilter) {
          return false
        }
      }
      if (search.trim()) {
        const q = search.toLowerCase()
        const srv = nodeById[inb.NodeID]?.name || ''
        if (!inb.Name.toLowerCase().includes(q) && !srv.toLowerCase().includes(q) && !inb.Tag.toLowerCase().includes(q)) {
          return false
        }
      }
      return true
    })
  }, [inbounds, protoFilter, search, nodeById])

  const openBrutalWorkbench = (nodeId?: number) => {
    setBrutalModalNodeId(nodeId)
    setBrutalModalOpen(true)
  }

  const toggleInbound = async (inb: InboundModel) => {
    try {
      await apiFetch(`./api/inbounds/${inb.ID}`, {
        method: 'PUT',
        headers: inb.EditVersion ? { 'If-Match': JSON.stringify(inb.EditVersion) } : undefined,
        body: JSON.stringify({ enabled: !inb.Enabled }),
      })
      notify(inb.Enabled ? tr('已保存停用设置，等待节点同步', 'Disabled. Waiting for node sync.') : tr('已保存启用设置，等待节点同步', 'Enabled. Waiting for node sync.'))
      if (!inb.Enabled) void diagnoseAfterSave(inb.NodeID, inb.ID)
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const toggleInboundBrutal = async (inb: InboundModel) => {
    const srv = nodeById[inb.NodeID]
    const parsed = parseInboundSettings(inb.SettingsJSON)
    if (!parsed.ok) {
      notify(tr('当前入站设置 JSON 已损坏，无法切换狂暴加速，请先修复原配置', 'Fix the invalid inbound JSON before changing node acceleration.'), 'err')
      return
    }
    const curEnabled = Boolean(parsed.settings?.tcpBrutal?.enabled)

    if (srv && !srv.online) {
      notify(tr('所属服务器「{0}」当前离线，无法切换节点狂暴加速', 'Server “{0}” is offline. Node acceleration can\'t be changed.', srv.name), 'err')
      return
    }

    setTogglingBrutalId(inb.ID)
    try {
      // Check live host Brutal engine readiness before turning ON (or if DB was stale without engine).
      let readiness: HostBrutalReadiness | null = hostBrutalMap[inb.NodeID] || null
      if (!readiness || !readiness.checked) {
        readiness = await probeNodeBrutal(inb.NodeID)
      }

      if (!curEnabled) {
        if (!readiness) {
          notify(tr('无法检测「{0}」的加速引擎与带宽配置，请稍后重试或打开加速控制台', 'Couldn\'t read the engine and bandwidth settings on “{0}”. Retry later or open the acceleration panel.', srv?.name || tr('该服务器', 'this server')), 'err')
          return
        }
        if (!readiness.loaded) {
          if (!readiness.supported) {
            notify(
              tr('「{0}」不支持内核加速：{1}', '“{0}” doesn\'t support kernel acceleration: {1}', srv?.name || tr('该服务器', 'this server'), readiness.unsupportedReason || tr('需独立内核 Linux ≥ 5.10', 'Requires a dedicated Linux kernel (5.10+)')),
              'err',
            )
            return
          }
          notify(tr('「{0}」还没安装加速引擎，已为你打开加速控制台，一键装好后随时秒开关！', '“{0}” has no acceleration engine. Install it in the panel that just opened.', srv?.name || tr('该服务器', 'this server')))
          openBrutalWorkbench(inb.NodeID)
          return
        }
        const portOwnRate = Number(parsed.settings?.tcpBrutal?.rate_mbps || 0)
        if (readiness && portOwnRate < MIN_BRUTAL_RATE_MBPS && !readiness.rateConfigured) {
          notify(tr('「{0}」还没设置过服务器带宽上限，已为你打开加速台设置一次（测过速可直接采用测速值，设好后本机节点以后一键秒开）', 'Set a bandwidth limit for “{0}” in the acceleration panel. If available, you can use the speed test result. All nodes on this server can then use the setting.', srv?.name || tr('该服务器', 'this server')))
          openBrutalWorkbench(inb.NodeID)
          return
        }
      } else if (readiness && !readiness.loaded) {
        // Node had stale enabled=true while host kernel isn't loaded: turn it off cleanly AND offer quick hint.
        const built = buildInboundBrutalTogglePatch(inb, false)
        if (!built.ok) {
          notify(built.error, 'err')
          return
        }
        await apiFetch(`./api/inbounds/${inb.ID}`, {
          method: 'PUT',
          headers: built.headers,
          body: JSON.stringify(built.patch),
        })
        notify(tr('已保存关闭「{0}」狂暴加速标记，等待节点同步（如需使用请先为所属服务器安装引擎）', 'Acceleration for “{0}” turned off. Waiting for node sync. Install the engine on the server before using it.', inb.Name))
        loadAll()
        return
      }

      const nextEnabled = !curEnabled
      const built = buildInboundBrutalTogglePatch(inb, nextEnabled)
      if (!built.ok) {
        notify(built.error, 'err')
        return
      }
      await apiFetch(`./api/inbounds/${inb.ID}`, {
        method: 'PUT',
        headers: built.headers,
        body: JSON.stringify(built.patch),
      })
      notify(
        nextEnabled
          ? tr('已保存开启「{0}」TCP 狂暴加速，等待节点同步', 'TCP acceleration enabled for “{0}”. Waiting for node sync.', inb.Name)
          : tr('已保存关闭「{0}」TCP 狂暴加速，等待节点同步', 'TCP acceleration disabled for “{0}”. Waiting for node sync.', inb.Name),
      )
      loadAll()
    } catch (err: any) {
      notify(err.message || tr('切换狂暴加速失败', 'Failed to change acceleration'), 'err')
    } finally {
      setTogglingBrutalId(null)
    }
  }

  const deleteInbound = async (inb: InboundModel) => {
    if (!(await confirm({ title: tr('删除代理节点', 'Delete proxy node'), message: tr('确认删除入站节点「{0}」吗？', 'Delete inbound node “{0}”?', inb.Name), confirmLabel: tr('确认删除', 'Delete'), danger: true }))) return
    try {
      await apiFetch(`./api/inbounds/${inb.ID}`, { method: 'DELETE' })
      notify(tr('入站已删除，等待 Agent 同步', 'Inbound deleted. Waiting for Agent sync.'))
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const resetPreview = () => {
    preview.cancel()
    setExtPreview(null)
  }

  const previewExt = async () => {
    setExtPreview('pending')
    try {
      const count = await preview.run(externalInput(extBody, extTags))
      if (count !== undefined) setExtPreview(count)
    } catch (err: any) {
      setExtPreview(null)
      notify(err.message || tr('解析失败', 'Parsing failed'), 'err')
    }
  }

  // --- 新建使用编号 0。同一来源串行操作，不阻塞其他来源 ---
  const runExternal = async (id: number, apply: () => Promise<string | void>) => {
    if (pendingExt.has(id)) return
    setPendingExt(prev => new Set(prev).add(id))
    try {
      const message = await apply()
      if (message && mountedRef.current) {
        notify(message)
        await loadExternal()
      }
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || tr('外部订阅操作失败', 'External subscription operation failed'), 'err')
    } finally {
      if (mountedRef.current) {
        setPendingExt(prev => {
          const next = new Set(prev)
          next.delete(id)
          return next
        })
      }
    }
  }

  const createExt = () => {
    if (!extName.trim() || !extBody.trim()) {
      notify(tr('请填写外部来源名称与订阅链接/节点 URI', 'Enter a source name and a subscription URL or node URI.'), 'err')
      return
    }
    resetPreview()
    return runExternal(0, async () => {
      const count = await createExternalSource({
        name: extName.trim(), source_type: extType, ...externalInput(extBody, extTags),
      })
      if (mountedRef.current) {
        setExtName('')
        setExtBody('')
      }
      return tr('导入成功，已解析 {0} 个外部节点', 'Imported {0} external nodes', count)
    })
  }

  const changeExt = (es: ExternalSubModel, action: 'sync' | 'delete') => runExternal(es.ID, async () => {
    if (action === 'delete') {
      const ok = await confirm({ title: tr('移除外部订阅源', 'Remove external subscription'), message: tr('确认移除「{0}」及其导入的外部节点？', 'Remove “{0}” and all nodes imported from it?', es.Name), confirmLabel: tr('确认移除', 'Remove'), danger: true })
      if (!ok || !mountedRef.current) return
      await changeExternalSource(es.ID, 'delete')
      return tr('已移除外部订阅源', 'External subscription removed')
    }
    const result = await syncExternalSource(es.ID)
    return formatExternalSyncNotice(result)
  })

  return (
    <div className="space-y-4">
      {/* Collapsible External Node Import Drawer */}
      <div className="m-card overflow-hidden">
        <button
          onClick={() => {
            if (extOpen) resetPreview()
            setExtOpen(v => !v)
          }}
          className="w-full px-5 py-3.5 flex items-center justify-between text-left hover:opacity-90"
        >
          <div className="flex items-center gap-2.5">
            <Globe className="w-4 h-4" style={{ color: 'var(--m-violet)' }} />
            <span className="text-sm font-semibold">{tr('导入外部机场订阅 / 单节点 URI', 'Import external subscription or node URI')}</span>
            <span className="text-[11px] px-2 py-0.5 rounded-full m-violet-pill">
              {extLoadFailed ? tr('订阅列表加载失败', 'Failed to load subscriptions') : tr('已接入 {0} 个外部源', '{0} external sources added', extSubs.length)}
            </span>
          </div>
          {extOpen ? <ChevronUp className="w-4 h-4 m-muted" /> : <ChevronDown className="w-4 h-4 m-muted" />}
        </button>

        {extOpen && (
          <div className="px-5 pb-5 pt-2 border-t m-border space-y-4">
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
              <div className="lg:col-span-7 space-y-3">
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                  <input
                    className="m-input"
                    placeholder={tr('来源名称 (如: 备用机场)', 'Source name (e.g. Backup provider)')}
                    value={extName}
                    disabled={savingExt}
                    onChange={(e) => setExtName(e.target.value)}
                  />
                  <SkinSelect
                    value={extType}
                    disabled={savingExt}
                    onChange={(v) => {
                      resetPreview()
                      setExtType(v as 'sub_url' | 'manual_uri')
                    }}
                    options={[
                      { value: 'manual_uri', label: tr('手工粘贴分享链接 / Base64', 'Paste share links / Base64') },
                      { value: 'sub_url', label: tr('远程机场订阅 URL', 'Remote subscription URL') },
                    ]}
                    className="w-full"
                    testId="ext-sub-type"
                  />
                  <input
                    className="m-input"
                    placeholder={tr('标签 (逗号分隔)', 'Tags (comma-separated)')}
                    value={extTags}
                    disabled={savingExt}
                    onChange={(e) => {
                      resetPreview()
                      setExtTags(e.target.value)
                    }}
                  />
                </div>
                <textarea
                  rows={3}
                  className="m-input w-full font-mono"
                  placeholder={
                    extType === 'sub_url'
                      ? tr('输入 https://... 外部机场订阅链接 (拉取时自动过滤“剩余/流量/到期”噪音节点)', 'Enter an https:// subscription URL. Entries showing usage or expiry will be filtered out.')
                      : tr('粘贴 anytls:// / vless:// / hysteria2:// / trojan:// / vmess:// / ss:// / socks:// 链接，或整段 Base64 订阅内容', 'Paste anytls://, vless://, hysteria2://, trojan://, vmess://, ss:// or socks:// links, or a full Base64 subscription.')
                  }
                  value={extBody}
                  disabled={savingExt}
                  onChange={(e) => {
                    resetPreview()
                    setExtBody(e.target.value)
                  }}
                />
                <div className="flex items-center gap-2">
                  {extType === 'manual_uri' && (
                    <button
                      onClick={previewExt}
                      disabled={savingExt || extPreview === 'pending' || !extBody.trim()}
                      className="px-3.5 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-80 disabled:opacity-50"
                    >
                      {extPreview === 'pending' ? tr('解析中…', 'Parsing…') : tr('解析预览', 'Preview')}
                    </button>
                  )}
                  <button
                    onClick={createExt}
                    disabled={savingExt}
                    className="px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium hover:opacity-90 disabled:opacity-50"
                  >
                    {savingExt ? tr('正在导入…', 'Importing…') : tr('保存并混编入套餐', 'Save and include in plans')}
                  </button>
                  {typeof extPreview === 'number' && (
                    <span role="status" className="text-xs m-teal-pill px-2.5 py-1 rounded-full">
                      {tr('已识别', 'Found')} {extPreview} {tr('个有效节点', 'valid nodes')}
                    </span>
                  )}
                </div>
              </div>

              <div className="lg:col-span-5 space-y-2">
                <div className="text-xs font-semibold m-muted">{tr('已保存的外部订阅源', 'Saved external subscriptions')}</div>
                {extLoadFailed ? (
                  <button className="text-xs m-muted underline" onClick={loadExternal}>{tr('加载失败，点击重新获取外部订阅', 'Load failed. Click to fetch subscriptions again.')}</button>
                ) : extSubs.length === 0 ? (
                  <div className="text-xs m-muted py-6 text-center rounded-xl m-subtle">{tr('暂无外部导入源', 'No external sources yet')}</div>
                ) : (
                  <div className="space-y-2 max-h-40 overflow-y-auto pr-1">
                    {extSubs.map((es) => {
                      const pending = pendingExt.has(es.ID)
                      return (
                        <div
                          key={es.ID}
                          className="flex items-center justify-between px-3 py-2 rounded-xl m-subtle text-xs"
                        >
                          <div className="min-w-0">
                            <div className="font-medium truncate">{es.Name}</div>
                            <div className="text-[10px] m-muted">
                              {es.SourceType === 'sub_url' ? tr('订阅 URL', 'Subscription URL') : tr('手工 URI', 'Manual URI')} · {es.ParsedCount == null ? tr('数据异常', 'Invalid data') : tr('{0} 个节点', '{0} nodes', es.ParsedCount)}
                            </div>
                          </div>
                          <div className="flex items-center gap-1.5 shrink-0">
                            <button
                              onClick={() => changeExt(es, 'sync')}
                              disabled={pending}
                              title={tr('重新拉取同步', 'Fetch and sync again')}
                              className="p-1.5 rounded-lg hover:bg-black/5 disabled:opacity-50"
                            >
                              <RefreshCw className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => changeExt(es, 'delete')}
                              disabled={pending}
                              title={tr('删除', 'Delete')}
                              className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 disabled:opacity-50"
                            >
                              <Trash2 className="w-3.5 h-3.5" />
                            </button>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          </div>
        )}
      </div>

      {/* Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="inline-flex flex-wrap items-center gap-1 p-1 rounded-2xl m-card">
            {(
              [
                ['ALL', tr('全部', 'All')],
                ['VLESS', 'VLESS'],
                ['ANYTLS', 'AnyTLS'],
                ['HYSTERIA2', 'Hysteria2'],
                ['TROJAN', 'Trojan'],
                ['VMESS', 'VMess'],
                ['SS2022', 'SS/2022'],
                ['DIRECT', 'SOCKS5/HTTP'],
              ] as const
            ).map(([p, lbl]) => (
              <button
                key={p}
                onClick={() => setProtoFilter(p)}
                className={`px-2.5 py-1 rounded-xl text-xs font-medium ${
                  protoFilter === p ? 'm-cocoa' : 'm-muted'
                }`}
              >
                {lbl}
              </button>
            ))}
          </div>
          <div className="relative">
            <Search className="w-3.5 h-3.5 m-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
            <input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={tr('搜索节点或服务器...', 'Search nodes or servers…')}
              className="m-input pl-9 w-52"
            />
          </div>
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          <button
            onClick={() => setHideAddr((v) => !v)}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-card text-xs m-muted cursor-pointer"
          >
            {hideAddr ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
            {hideAddr ? tr('显示地址', 'Show address') : tr('隐藏地址', 'Hide address')}
          </button>
          {manageHost && <button
            type="button"
            data-nodes-brutal-btn="true"
            onClick={() => openBrutalWorkbench()}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-full m-rose-pill text-xs font-semibold shadow-xs hover:opacity-90 cursor-pointer"
            title={tr('节点级 TCP 狂暴加速控制台（安装引擎、策略池、按端口细调）', 'TCP node acceleration (engine, shared bandwidth and per-port settings)')}
          >
            <Flame className="w-3.5 h-3.5" />
            {tr('狂暴加速', 'Acceleration')}
          </button>}
          <button
            onClick={() => setWizardOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium shadow-sm hover:opacity-90 cursor-pointer"
          >
            <Plus className="w-3.5 h-3.5" />
            {tr('新增自建节点', 'Add self-hosted node')}
          </button>
        </div>
      </div>

      {/* Inbound Nodes Table */}
      <div className="m-card p-5 overflow-x-auto">
        {!loaded && inbounds.length === 0 ? (
          <TableSkeleton rows={5} cols={6} bare />
        ) : filteredInbounds.length === 0 ? (
          <div className="py-12 text-center space-y-2">
            <div className="text-sm font-medium">{tr('暂无自建代理入站节点', 'No self-hosted proxy nodes yet')}</div>
            <div className="text-xs m-muted">
              {tr('点击右上角「新增自建节点」通过 2 步向导快速下发 AnyTLS / VLESS / Hysteria2 / Trojan / VMess / Shadowsocks / SOCKS5 / HTTP', 'Select Add self-hosted node at the top right. The two-step wizard supports AnyTLS, VLESS, Hysteria2, Trojan, VMess, Shadowsocks, SOCKS5 and HTTP.')}
            </div>
          </div>
        ) : (
          <table className="w-full text-xs text-left">
            <thead>
              <tr className="m-muted border-b m-border">
                <th className="py-2 pr-3">{tr('节点名称', 'Node name')}</th>
                <th className="py-2 pr-3">{tr('所属服务器', 'Server')}</th>
                <th className="py-2 pr-3">{tr('协议 / TLS', 'Protocol / TLS')}</th>
                <th className="py-2 pr-3">{tr('端口 / 跳跃', 'Port / Hopping')}</th>
                <th className="py-2 pr-3">{tr('入口 & 出口双栈策略', 'Entry and exit IP preferences')}</th>
                <th className="py-2 pr-3">{tr('状态', 'Status')}</th>
                <th className="py-2 text-right">{tr('操作', 'Actions')}</th>
              </tr>
            </thead>
            <tbody className="divide-y m-border">
              {filteredInbounds.map((inb) => {
                const srv = nodeById[inb.NodeID]
                const parsedSettings = parsedSettingsById[inb.ID] || {}
                return (
                  <tr key={inb.ID}>
                    <td className="py-3 pr-3">
                      <div className="font-semibold">{inb.Name}</div>
                      <div className="text-[10px] font-mono m-muted">{inb.Tag}</div>
                    </td>
                    <td className="py-3 pr-3">
                      <div className="inline-flex items-center gap-1.5 flex-wrap">
                        <RegionFlag code={srv?.region_code} />
                        <span className="font-medium">{srv?.name || `#${inb.NodeID}`}</span>
                        {srv && (() => {
                          const sync = describeNodeConfigSync(srv)
                          const cls =
                            sync.state === 'error'
                              ? 'm-rose-pill'
                              : sync.state === 'applied'
                                ? 'm-teal-pill'
                                : sync.state === 'pending'
                                  ? 'm-amber-pill'
                                  : 'm-subtle m-muted'
                          return (
                            <span
                              title={sync.detail || sync.label}
                              className={`px-1.5 py-0.5 rounded-md text-[10px] font-medium ${cls}`}
                            >
                              {sync.label}
                            </span>
                          )
                        })()}
                      </div>
                      <div className="text-[10px] font-mono m-muted">
                        {hideAddr ? '***.***.***.***' : srv?.public_host || srv?.public_ipv4 || srv?.public_ipv6 || tr('自动', 'Auto')}
                      </div>
                    </td>
                    <td className="py-3 pr-3">
                      {(() => {
                        let meta = inb.TLSMode || 'none'
                        let certBadge: { text: string; cls: string } | null = null
                        const s = parsedSettings
                        const p = inb.Protocol.toLowerCase()
                        const net = s?.streamSettings?.network
                        const src = String(s?.tlsCertSource || '').toLowerCase()
                        const isTls = p === 'hysteria2' || p === 'anytls' || inb.TLSMode?.toLowerCase() === 'tls'
                        if (isTls) {
                          if (src === 'acme') {
                            certBadge = { text: tr('ACME正规', 'ACME'), cls: 'm-teal-pill' }
                          } else if (src === 'custom' || (s?.certFile && s?.keyFile)) {
                            certBadge = { text: tr('自有证书', 'Custom certificate'), cls: 'm-teal-pill' }
                          } else {
                            certBadge = { text: tr('自签SHA256', 'Self-signed SHA-256'), cls: 'm-subtle m-muted' }
                          }
                        }
                        if (p === 'hysteria2') {
                          meta = s.obfsPassword ? 'salamander · quic' : 'quic · tls'
                        } else if (p === 'anytls') {
                          meta = 'padding · tls'
                        } else if (p === 'socks5' || p === 'http') {
                          meta = 'auth'
                        } else if (p.startsWith('ss') || p === 'shadowsocks') {
                          meta = s.method || 'aead'
                        } else if (net && net !== 'tcp') {
                          meta = `${net} · ${inb.TLSMode || 'none'}`
                        }
                        return (
                          <div className="flex items-center flex-wrap gap-1.5">
                            <span className="px-2 py-0.5 rounded-full text-[10px] font-mono font-semibold m-rose-pill">
                              {inb.Protocol.toUpperCase()}
                            </span>
                            <span className="text-[11px] font-mono m-muted">{meta}</span>
                            {certBadge && (
                              <span className={`px-1.5 py-0.5 rounded-md text-[10px] font-medium ${certBadge.cls}`}>
                                {certBadge.text}
                              </span>
                            )}
                          </div>
                        )
                      })()}
                    </td>
                    <td className="py-3 pr-3 font-mono">
                      <div>:{inb.ListenPort}</div>
                      {manageHost && srv && inb.Enabled && <NetworkButton node={srv} entry={inb.ID} reload={loadAll} />}
                      {inb.PortHopRange && (
                        <div className="text-[10px] m-muted">{tr('跳跃', 'Hopping')} {inb.PortHopRange}</div>
                      )}
                    </td>
                    <td className="py-3 pr-3">
                      <div className="flex flex-wrap items-center gap-1">
                        <span className="px-2 py-0.5 rounded-md text-[10px] m-subtle">
                          {tr('入:', 'In:')} {formatEntryExitLabel(inb.EntryIPMode)}
                        </span>
                        <ArrowRight className="w-3 h-3 m-muted" />
                        <span className="px-2 py-0.5 rounded-md text-[10px] m-teal-pill">
                          {tr('出:', 'Out:')} {formatEntryExitLabel(inb.ExitIPMode)}
                        </span>
                      </div>
                    </td>
                    <td className="py-3 pr-3">
                      <div className="flex items-center flex-wrap gap-1.5">
                        <button
                          onClick={() => toggleInbound(inb)}
                          className={`px-2.5 py-0.5 rounded-full text-[10px] font-medium cursor-pointer ${
                            inb.Enabled ? 'm-teal-pill' : 'm-subtle m-muted'
                          }`}
                        >
                          {inb.Enabled ? tr('运行中', 'Running') : tr('已停用', 'Disabled')}
                        </button>
                        {manageHost && (() => {
                          const pLow = inb.Protocol.toLowerCase()
                          if (pLow === 'hysteria2' || pLow === 'hysteria') return null
                          const brutalOn = Boolean(parsedSettings?.tcpBrutal?.enabled)
                          const brutalRate = Number(parsedSettings?.tcpBrutal?.rate_mbps || 0)
                          const hostReady = hostBrutalMap[inb.NodeID]
                          const isBusy = togglingBrutalId === inb.ID
                          const hostMissingEngine = Boolean(hostReady?.checked && !hostReady.loaded)
                          const hostUnsupported = Boolean(hostReady?.checked && !hostReady.loaded && !hostReady.supported)
                          const hostNeedsRate = Boolean(
                            hostReady?.checked &&
                              hostReady.loaded &&
                              brutalRate < MIN_BRUTAL_RATE_MBPS &&
                              !hostReady.rateConfigured,
                          )

                          let label = brutalOn
                            ? `Brutal${brutalRate > 0 ? ` ${brutalRate}M` : ''}`
                            : hostNeedsRate
                              ? tr('先设带宽', 'Set bandwidth')
                              : tr('节点加速', 'Node acceleration')
                          let cls = brutalOn ? 'm-rose-pill' : 'm-subtle m-muted hover:opacity-90'
                          let tip = brutalOn
                            ? tr('已开启节点加速 · 点击一键关闭', 'Acceleration is on. Click to turn it off.')
                            : hostNeedsRate
                              ? tr('「{0}」还没设置过带宽上限 · 点击去填一次（测过速可直接采用，设好后以后秒开）', 'Set a bandwidth limit for “{0}” first. You can use the speed test result.', srv?.name || '')
                              : tr('服务器加速引擎与带宽已就绪 · 点击一键开启加速（自动共用本机带宽，无需重复设置）', 'Engine and bandwidth ready. Click to enable acceleration using this server\'s shared bandwidth.')

                          if (hostUnsupported) {
                            label = brutalOn ? tr('未生效', 'Not active') : tr('不支持', 'Unsupported')
                            cls = 'm-subtle m-muted opacity-65'
                            tip = tr('所属服务器暂不支持内核加速：{0}', 'This server doesn\'t support kernel acceleration: {0}', hostReady?.unsupportedReason || tr('需独立内核 Linux ≥ 5.10', 'Requires a dedicated Linux kernel (5.10+)'))
                          } else if (hostMissingEngine) {
                            if (brutalOn) {
                              label = tr('缺引擎', 'No engine')
                              cls = 'm-amber-pill'
                              tip = tr('该节点勾选了加速，但所属服务器「{0}」还没装加速引擎 · 点击关闭或点右上角「狂暴加速」安装', 'Acceleration is enabled but “{0}” has no engine. Click to turn it off or open Acceleration at the top right to install.', srv?.name || '')
                            } else {
                              label = tr('需装引擎', 'Install required')
                              cls = 'm-subtle m-muted hover:opacity-90'
                              tip = tr('所属服务器「{0}」还没安装加速引擎 · 点击直接打开加速台一键安装', 'Server “{0}” has no engine. Click to open the acceleration panel and install it.', srv?.name || '')
                            }
                          }

                          return (
                            <button
                              type="button"
                              disabled={isBusy}
                              data-node-brutal-pill={inb.ID}
                              data-node-brutal-state={
                                hostUnsupported
                                  ? 'unsupported'
                                  : hostMissingEngine
                                    ? brutalOn
                                      ? 'missing-engine-on'
                                      : 'needs-engine'
                                    : brutalOn
                                      ? 'active'
                                      : 'ready-off'
                              }
                              onClick={() => toggleInboundBrutal(inb)}
                              title={tip}
                              className={`inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[10px] font-semibold cursor-pointer transition disabled:opacity-60 ${cls}`}
                            >
                              {isBusy ? <Loader2 className="w-3 h-3 animate-spin" /> : <Flame className="w-3 h-3" />}
                              {label}
                            </button>
                          )
                        })()}
                      </div>
                    </td>
                    <td className="py-3 text-right">
                      <div className="inline-flex items-center gap-1">
                        <button
                          onClick={() => setEditingInb(inb)}
                          className="p-1.5 rounded-lg m-subtle hover:opacity-80"
                          title={tr('编辑节点与双栈策略', 'Edit node and IP preferences')}
                        >
                          <Edit3 className="w-3.5 h-3.5" />
                        </button>
                        {access.chains === 'write' && <button
                          onClick={() => deleteInbound(inb)}
                          className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10"
                          title={tr('删除节点', 'Delete node')}
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>}
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </div>

      {/* 2-Step Node Creation Wizard Modal with Dual-Stack Entry/Exit + Live Xray JSON Preview */}
      {wizardOpen && (
        <AddNodeWizardModal
          nodes={nodes}
          notify={notify}
          onClose={() => setWizardOpen(false)}
          onNodesChanged={() => {
            loadAll(true)
          }}
          onCreated={(nodeID, entry) => {
            setWizardOpen(false)
            loadAll()
            void diagnoseAfterSave(nodeID, entry)
          }}
        />
      )}

      {/* Edit Existing Inbound Modal */}
      {editingInb && (
        <EditInboundModal
          inb={editingInb}
          server={nodeById[editingInb.NodeID]}
          notify={notify}
          onClose={() => setEditingInb(null)}
          onSaved={() => {
            if (editingInb.Enabled) void diagnoseAfterSave(editingInb.NodeID, editingInb.ID)
            setEditingInb(null)
            loadAll()
          }}
        />
      )}

      {/* Standalone Node-Level S13 TCP Brutal Workbench Modal */}
      {brutalModalOpen && (
        <BrutalWorkbenchModal
          nodes={nodes}
          initialNodeId={brutalModalNodeId}
          notify={notify}
          onClose={() => setBrutalModalOpen(false)}
          onUpdated={() => {
            hostBrutalCache.clear()
            loadAll(true)
          }}
        />
      )}
    </div>
  )
}

