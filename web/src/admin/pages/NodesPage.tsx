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
  const [extTags, setExtTags] = useState('外部')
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
    const targets = nodeList.filter((n) => n.online && !n.monitor_only)
    targets.forEach((n) => {
      if (!force && readFreshBrutalCache(n.id)) return
      void probeNodeBrutal(n.id, force)
    })
  }

  // --- 保存已完成，诊断失败只提示核对，避免管理员重复新建 ---
  const diagnoseAfterSave = async (nodeID: number, entry: number) => {
    try {
      const report = await checkNetwork(nodeID, undefined, [entry])
      if (!mountedRef.current) return
      if (report.warning) return notify(report.warning, 'err')
      if (!report.rows.length) return notify('未收到该入口的状态，请重新诊断')
      for (const row of report.rows) {
        const issue = row.risk || networkAdvice(row)
        if (issue) return notify(`${row.port}/${row.protocol.toUpperCase()} · ${issue}`)
      }
    } catch {
      if (mountedRef.current) notify('配置已保存，网络状态未确认，请点击网络诊断')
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
        notify(err.message || '加载节点失败', 'err')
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
      notify(inb.Enabled ? '已保存停用设置，等待节点同步' : '已保存启用设置，等待节点同步')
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
      notify('当前入站设置 JSON 已损坏，无法切换狂暴加速，请先修复原配置', 'err')
      return
    }
    const curEnabled = Boolean(parsed.settings?.tcpBrutal?.enabled)

    if (srv && !srv.online) {
      notify(`所属服务器「${srv.name}」当前离线，无法切换节点狂暴加速`, 'err')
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
          notify(`无法检测「${srv?.name || '该服务器'}」的加速引擎与带宽配置，请稍后重试或打开加速控制台`, 'err')
          return
        }
        if (!readiness.loaded) {
          if (!readiness.supported) {
            notify(
              `「${srv?.name || '该服务器'}」不支持内核加速：${readiness.unsupportedReason || '需独立内核 Linux ≥ 5.10'}`,
              'err',
            )
            return
          }
          notify(`「${srv?.name || '该服务器'}」还没安装加速引擎，已为你打开加速控制台，一键装好后随时秒开关！`)
          openBrutalWorkbench(inb.NodeID)
          return
        }
        const portOwnRate = Number(parsed.settings?.tcpBrutal?.rate_mbps || 0)
        if (readiness && portOwnRate < MIN_BRUTAL_RATE_MBPS && !readiness.rateConfigured) {
          notify(`「${srv?.name || '该服务器'}」还没设置过服务器带宽上限，已为你打开加速台设置一次（测过速可直接采用测速值，设好后本机节点以后一键秒开）`)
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
        notify(`已保存关闭「${inb.Name}」狂暴加速标记，等待节点同步（如需使用请先为所属服务器安装引擎）`)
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
          ? `已保存开启「${inb.Name}」TCP 狂暴加速，等待节点同步`
          : `已保存关闭「${inb.Name}」TCP 狂暴加速，等待节点同步`,
      )
      loadAll()
    } catch (err: any) {
      notify(err.message || '切换狂暴加速失败', 'err')
    } finally {
      setTogglingBrutalId(null)
    }
  }

  const deleteInbound = async (inb: InboundModel) => {
    if (!(await confirm({ title: '删除代理节点', message: `确认删除入站节点「${inb.Name}」吗？`, confirmLabel: '确认删除', danger: true }))) return
    try {
      await apiFetch(`./api/inbounds/${inb.ID}`, { method: 'DELETE' })
      notify('入站已删除，等待 Agent 同步')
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
      notify(err.message || '解析失败', 'err')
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
      if (mountedRef.current) notify(err.message || '外部订阅操作失败', 'err')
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
      notify('请填写外部来源名称与订阅链接/节点 URI', 'err')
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
      return `导入成功，已解析 ${count} 个外部节点`
    })
  }

  const changeExt = (es: ExternalSubModel, action: 'sync' | 'delete') => runExternal(es.ID, async () => {
    if (action === 'delete') {
      const ok = await confirm({ title: '移除外部订阅源', message: `确认移除「${es.Name}」及其导入的外部节点？`, confirmLabel: '确认移除', danger: true })
      if (!ok || !mountedRef.current) return
      await changeExternalSource(es.ID, 'delete')
      return '已移除外部订阅源'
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
            <span className="text-sm font-semibold">导入外部机场订阅 / 单节点 URI</span>
            <span className="text-[11px] px-2 py-0.5 rounded-full m-violet-pill">
              {extLoadFailed ? '订阅列表加载失败' : `已接入 ${extSubs.length} 个外部源`}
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
                    placeholder="来源名称 (如: 备用机场)"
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
                      { value: 'manual_uri', label: '手工粘贴分享链接 / Base64' },
                      { value: 'sub_url', label: '远程机场订阅 URL' },
                    ]}
                    className="w-full"
                    testId="ext-sub-type"
                  />
                  <input
                    className="m-input"
                    placeholder="标签 (逗号分隔)"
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
                      ? '输入 https://... 外部机场订阅链接 (拉取时自动过滤“剩余/流量/到期”噪音节点)'
                      : '粘贴 anytls:// / vless:// / hysteria2:// / trojan:// / vmess:// / ss:// / socks:// 链接，或整段 Base64 订阅内容'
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
                      {extPreview === 'pending' ? '解析中…' : '解析预览'}
                    </button>
                  )}
                  <button
                    onClick={createExt}
                    disabled={savingExt}
                    className="px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium hover:opacity-90 disabled:opacity-50"
                  >
                    {savingExt ? '正在导入…' : '保存并混编入套餐'}
                  </button>
                  {typeof extPreview === 'number' && (
                    <span role="status" className="text-xs m-teal-pill px-2.5 py-1 rounded-full">
                      已识别 {extPreview} 个有效节点
                    </span>
                  )}
                </div>
              </div>

              <div className="lg:col-span-5 space-y-2">
                <div className="text-xs font-semibold m-muted">已保存的外部订阅源</div>
                {extLoadFailed ? (
                  <button className="text-xs m-muted underline" onClick={loadExternal}>加载失败，点击重新获取外部订阅</button>
                ) : extSubs.length === 0 ? (
                  <div className="text-xs m-muted py-6 text-center rounded-xl m-subtle">暂无外部导入源</div>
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
                              {es.SourceType === 'sub_url' ? '订阅 URL' : '手工 URI'} · {es.ParsedCount == null ? '数据异常' : `${es.ParsedCount} 个节点`}
                            </div>
                          </div>
                          <div className="flex items-center gap-1.5 shrink-0">
                            <button
                              onClick={() => changeExt(es, 'sync')}
                              disabled={pending}
                              title="重新拉取同步"
                              className="p-1.5 rounded-lg hover:bg-black/5 disabled:opacity-50"
                            >
                              <RefreshCw className="w-3.5 h-3.5" />
                            </button>
                            <button
                              onClick={() => changeExt(es, 'delete')}
                              disabled={pending}
                              title="删除"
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
                ['ALL', '全部'],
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
              placeholder="搜索节点或服务器..."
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
            {hideAddr ? '显示地址' : '隐藏地址'}
          </button>
          <button
            type="button"
            data-nodes-brutal-btn="true"
            onClick={() => openBrutalWorkbench()}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-full m-rose-pill text-xs font-semibold shadow-xs hover:opacity-90 cursor-pointer"
            title="节点级 TCP 狂暴加速控制台（安装引擎、策略池、按端口细调）"
          >
            <Flame className="w-3.5 h-3.5" />
            狂暴加速
          </button>
          <button
            onClick={() => setWizardOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium shadow-sm hover:opacity-90 cursor-pointer"
          >
            <Plus className="w-3.5 h-3.5" />
            新增自建节点
          </button>
        </div>
      </div>

      {/* Inbound Nodes Table */}
      <div className="m-card p-5 overflow-x-auto">
        {!loaded && inbounds.length === 0 ? (
          <TableSkeleton rows={5} cols={6} bare />
        ) : filteredInbounds.length === 0 ? (
          <div className="py-12 text-center space-y-2">
            <div className="text-sm font-medium">暂无自建代理入站节点</div>
            <div className="text-xs m-muted">
              点击右上角「新增自建节点」通过 2 步向导快速下发 AnyTLS / VLESS / Hysteria2 / Trojan / VMess / Shadowsocks / SOCKS5 / HTTP
            </div>
          </div>
        ) : (
          <table className="w-full text-xs text-left">
            <thead>
              <tr className="m-muted border-b m-border">
                <th className="py-2 pr-3">节点名称</th>
                <th className="py-2 pr-3">所属服务器</th>
                <th className="py-2 pr-3">协议 / TLS</th>
                <th className="py-2 pr-3">端口 / 跳跃</th>
                <th className="py-2 pr-3">入口 & 出口双栈策略</th>
                <th className="py-2 pr-3">状态</th>
                <th className="py-2 text-right">操作</th>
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
                        {hideAddr ? '***.***.***.***' : srv?.public_host || srv?.public_ipv4 || srv?.public_ipv6 || '自动'}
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
                            certBadge = { text: 'ACME正规', cls: 'm-teal-pill' }
                          } else if (src === 'custom' || (s?.certFile && s?.keyFile)) {
                            certBadge = { text: '自有证书', cls: 'm-teal-pill' }
                          } else {
                            certBadge = { text: '自签SHA256', cls: 'm-subtle m-muted' }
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
                      {srv && inb.Enabled && <NetworkButton node={srv} entry={inb.ID} reload={loadAll} />}
                      {inb.PortHopRange && (
                        <div className="text-[10px] m-muted">跳跃 {inb.PortHopRange}</div>
                      )}
                    </td>
                    <td className="py-3 pr-3">
                      <div className="flex flex-wrap items-center gap-1">
                        <span className="px-2 py-0.5 rounded-md text-[10px] m-subtle">
                          入: {formatEntryExitLabel(inb.EntryIPMode)}
                        </span>
                        <ArrowRight className="w-3 h-3 m-muted" />
                        <span className="px-2 py-0.5 rounded-md text-[10px] m-teal-pill">
                          出: {formatEntryExitLabel(inb.ExitIPMode)}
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
                          {inb.Enabled ? '运行中' : '已停用'}
                        </button>
                        {(() => {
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
                              ? '先设带宽'
                              : '节点加速'
                          let cls = brutalOn ? 'm-rose-pill' : 'm-subtle m-muted hover:opacity-90'
                          let tip = brutalOn
                            ? '已开启节点加速 · 点击一键关闭'
                            : hostNeedsRate
                              ? `「${srv?.name || ''}」还没设置过带宽上限 · 点击去填一次（测过速可直接采用，设好后以后秒开）`
                              : '服务器加速引擎与带宽已就绪 · 点击一键开启加速（自动共用本机带宽，无需重复设置）'

                          if (hostUnsupported) {
                            label = brutalOn ? '未生效' : '不支持'
                            cls = 'm-subtle m-muted opacity-65'
                            tip = `所属服务器暂不支持内核加速：${hostReady?.unsupportedReason || '需独立内核 Linux ≥ 5.10'}`
                          } else if (hostMissingEngine) {
                            if (brutalOn) {
                              label = '缺引擎'
                              cls = 'm-amber-pill'
                              tip = `该节点勾选了加速，但所属服务器「${srv?.name || ''}」还没装加速引擎 · 点击关闭或点右上角「狂暴加速」安装`
                            } else {
                              label = '需装引擎'
                              cls = 'm-subtle m-muted hover:opacity-90'
                              tip = `所属服务器「${srv?.name || ''}」还没安装加速引擎 · 点击直接打开加速台一键安装`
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
                          title="编辑节点与双栈策略"
                        >
                          <Edit3 className="w-3.5 h-3.5" />
                        </button>
                        <button
                          onClick={() => deleteInbound(inb)}
                          className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10"
                          title="删除节点"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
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

