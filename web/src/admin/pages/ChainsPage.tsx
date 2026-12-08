import React, { useEffect, useMemo, useState } from 'react'
import { ArrowRight, GitFork, Globe, Layers, Plus, Server, Trash2, X } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { CardGridSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { ChainRouteModel, InboundModel, NodeSummary, ToastFn } from '../types'

type ChainType = 'node_to_node' | 'node_to_socks5' | 'node_to_http'
type DeliveryMode = 'server_xray' | 'client_dialer'

function parseExternalProxyLine(raw: string): {
  type?: 'node_to_socks5' | 'node_to_http'
  host: string
  port: number
  user: string
  pass: string
} | null {
  const s = raw.trim()
  if (!s) return null
  // Format 1: socks5://user:pass@host:port or http://user:pass@[ipv6]:port
  if (s.includes('://')) {
    try {
      const u = new URL(s)
      const proto = u.protocol.replace(':', '').toLowerCase()
      const cleanHost = u.hostname.replace(/^\[|\]$/g, '')
      return {
        type: proto.startsWith('http') ? 'node_to_http' : 'node_to_socks5',
        host: cleanHost,
        port: Number(u.port) || (proto.startsWith('http') ? 8080 : 1080),
        user: decodeURIComponent(u.username || ''),
        pass: decodeURIComponent(u.password || ''),
      }
    } catch {
      return null
    }
  }
  // Format 2a: [ipv6]:port or [ipv6]:port:user:pass
  if (s.startsWith('[')) {
    const endBracket = s.indexOf(']')
    if (endBracket > 1 && s[endBracket + 1] === ':') {
      const host = s.slice(1, endBracket)
      const rest = s.slice(endBracket + 2).split(':')
      if (rest.length === 1 || rest.length === 3) {
        const port = Number(rest[0])
        if (port > 0 && port <= 65535) {
          return {
            host,
            port,
            user: rest[1] || '',
            pass: rest[2] || '',
          }
        }
      }
    }
    return null
  }
  // Format 2b: host:port:user:pass or host:port
  const parts = s.split(':')
  if (parts.length === 2 || parts.length === 4) {
    const port = Number(parts[1])
    if (parts[0] && port > 0 && port <= 65535) {
      return {
        host: parts[0],
        port,
        user: parts[2] || '',
        pass: parts[3] || '',
      }
    }
  }
  return null
}

export const ChainsPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const [chains, setChains] = useState<ChainRouteModel[]>(() => readSwrCache<ChainRouteModel[]>('./api/chains') || [])
  const [nodes, setNodes] = useState<NodeSummary[]>(() => readSwrCache<NodeSummary[]>('./api/nodes') || [])
  const [inbounds, setInbounds] = useState<InboundModel[]>(() => readSwrCache<InboundModel[]>('./api/inbounds') || [])
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/chains'))
  const [modalOpen, setModalOpen] = useState(false)
  const [saving, setSaving] = useState(false)

  const [name, setName] = useState('')
  const [chainType, setChainType] = useState<ChainType>('node_to_node')
  const [deliveryMode, setDeliveryMode] = useState<DeliveryMode>('server_xray')
  const [transitInbID, setTransitInbID] = useState<number>(0)
  const [landingInbID, setLandingInbID] = useState<number>(0)
  const [quickPaste, setQuickPaste] = useState('')
  const [exitHost, setExitHost] = useState('')
  const [exitPort, setExitPort] = useState<number>(1080)
  const [exitUsername, setExitUsername] = useState('')
  const [exitPassword, setExitPassword] = useState('')
  const [hideLanding, setHideLanding] = useState(false)

  const load = async () => {
    try {
      const [cs, ns, inbs] = await Promise.all([
        fetchSwr<ChainRouteModel[]>('./api/chains'),
        fetchSwr<NodeSummary[]>('./api/nodes'),
        fetchSwr<InboundModel[]>('./api/inbounds'),
      ])
      setChains(cs || [])
      setNodes(ns || [])
      setInbounds(inbs || [])
    } catch (err: any) {
      if (err?.name === 'AbortError') return
      notify(err.message, 'err')
    } finally {
      setLoaded(true)
    }
  }

  useEffect(() => {
    load()
  }, [])

  const nodeMap = useMemo(() => {
    const m: Record<number, NodeSummary> = {}
    nodes.forEach((n) => (m[n.id] = n))
    return m
  }, [nodes])

  const inbMap = useMemo(() => {
    const m: Record<number, InboundModel> = {}
    inbounds.forEach((i) => (m[i.ID] = i))
    return m
  }, [inbounds])

  const handleQuickPaste = (val: string) => {
    setQuickPaste(val)
    const parsed = parseExternalProxyLine(val)
    if (parsed) {
      if (parsed.type) setChainType(parsed.type)
      setExitHost(parsed.host)
      setExitPort(parsed.port)
      setExitUsername(parsed.user)
      setExitPassword(parsed.pass)
    }
  }

  const resetForm = () => {
    setName('')
    setChainType('node_to_node')
    setDeliveryMode('server_xray')
    setTransitInbID(0)
    setLandingInbID(0)
    setQuickPaste('')
    setExitHost('')
    setExitPort(1080)
    setExitUsername('')
    setExitPassword('')
    setHideLanding(false)
  }

  const closeModal = () => {
    setModalOpen(false)
    resetForm()
  }

  const createChain = async (e: React.FormEvent) => {
    e.preventDefault()
    if (saving) return
    const tInb = inbMap[transitInbID]
    if (!name.trim() || !tInb) {
      notify('请填写合成节点名称并选择前置入口节点', 'err')
      return
    }
    if (chainType === 'node_to_node') {
      const lInb = inbMap[landingInbID]
      if (!lInb) {
        notify('请选择后置落地出口节点', 'err')
        return
      }
      if (lInb.ID === tInb.ID) {
        notify('前置入口节点与后置落地节点不能相同', 'err')
        return
      }
      setSaving(true)
      try {
        await apiFetch('./api/chains', {
          method: 'POST',
          body: JSON.stringify({
            Name: name.trim(),
            ChainType: 'node_to_node',
            DeliveryMode: deliveryMode,
            TransitNodeID: tInb.NodeID,
            TransitInboundID: tInb.ID,
            LandingNodeID: lInb.NodeID,
            LandingInboundID: lInb.ID,
            HideLandingNode: hideLanding,
            Enabled: true,
          }),
        })
        notify('两节点链式合成已创建并实时同步至中转与落地节点')
        resetAndReload()
      } catch (err: any) {
        notify(err.message, 'err')
      } finally {
        setSaving(false)
      }
      return
    }

    if (!exitHost.trim() || !exitPort || exitPort <= 0 || exitPort > 65535) {
      notify('请填写有效的外部 SOCKS5 / HTTP 落地代理地址与端口', 'err')
      return
    }
    setSaving(true)
    try {
      await apiFetch('./api/chains', {
        method: 'POST',
        body: JSON.stringify({
          Name: name.trim(),
          ChainType: chainType,
          DeliveryMode: deliveryMode,
          TransitNodeID: tInb.NodeID,
          TransitInboundID: tInb.ID,
          ExitHost: exitHost.trim(),
          ExitPort: Number(exitPort),
          ExitUsername: exitUsername.trim(),
          ExitPassword: exitPassword,
          Enabled: true,
        }),
      })
      notify(`节点 + ${chainType === 'node_to_http' ? 'HTTP' : 'SOCKS5'} 链式合成已创建并同步`)
      resetAndReload()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  const resetAndReload = () => {
    closeModal()
    load()
  }

  const toggleEnabled = async (ch: ChainRouteModel) => {
    try {
      await apiFetch(`./api/chains/${ch.ID}`, {
        method: 'PUT',
        body: JSON.stringify({ enabled: !ch.Enabled }),
      })
      notify(ch.Enabled ? '已暂停链式转发' : '已启用链式转发并热同步')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const removeChain = async (ch: ChainRouteModel) => {
    if (!(await confirm({ title: '删除链式合成路由', message: `确认删除链式合成路由「${ch.Name}」并恢复直连？`, confirmLabel: '确认删除', danger: true }))) return
    try {
      await apiFetch(`./api/chains/${ch.ID}`, { method: 'DELETE' })
      notify('链式合成路由已删除并恢复直连')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const chainBadge = (t: string) => {
    if (t === 'node_to_socks5') return '节点 + SOCKS5'
    if (t === 'node_to_http') return '节点 + HTTP'
    return '两节点串联'
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="text-sm font-semibold">链式代理与多跳合成节点</div>
          <div className="text-xs m-muted">
            支持「两节点前后串联合成为一节点」或「单节点搭配外部 SOCKS5 / HTTP 住宅家宽代理合成为一节点」，支持服务端 Xray 全客户端通用级联与客户端 dialer-proxy 双模式
          </div>
        </div>
        <button
          onClick={() => {
            resetForm()
            setModalOpen(true)
          }}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium cursor-pointer"
        >
          <Plus className="w-3.5 h-3.5" />
          新建链式合成节点
        </button>
      </div>

      {!loaded && chains.length === 0 ? (
        <CardGridSkeleton count={2} cols={2} />
      ) : (
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        {chains.length === 0 ? (
          <div className="col-span-full m-card p-12 text-center text-xs m-muted space-y-1">
            <div>暂无链式合成节点</div>
            <div>支持将「优化中转节点 → 干净落地节点」或「自建节点 → 外部 SOCKS5 / HTTP 家宽代理」合成一个节点直接下发给用户</div>
          </div>
        ) : (
          chains.map((ch) => {
            const tSrv = nodeMap[ch.TransitNodeID]
            const lSrv = nodeMap[ch.LandingNodeID]
            const tInb = inbMap[ch.TransitInboundID]
            const lInb = inbMap[ch.LandingInboundID]
            const isExt = ch.ChainType === 'node_to_socks5' || ch.ChainType === 'node_to_http'
            return (
              <div key={ch.ID} className="m-card p-5 space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2 min-w-0">
                    <GitFork className="w-4 h-4 shrink-0" style={{ color: 'var(--m-violet)' }} />
                    <span className="text-sm font-semibold truncate">{ch.Name}</span>
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-violet-pill">
                      {chainBadge(ch.ChainType)}
                    </span>
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-subtle m-muted">
                      {ch.DeliveryMode === 'client_dialer' ? '客户端 dialer-proxy' : '服务端单节点级联'}
                    </span>
                  </div>
                  <div className="flex items-center gap-1 shrink-0">
                    <button
                      onClick={() => toggleEnabled(ch)}
                      className={`px-2 py-1 rounded-lg text-[10px] font-medium cursor-pointer ${
                        ch.Enabled ? 'm-teal-pill' : 'm-subtle m-muted'
                      }`}
                    >
                      {ch.Enabled ? '运行中' : '已暂停'}
                    </button>
                    <button
                      onClick={() => removeChain(ch)}
                      className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>

                <div className="flex items-center gap-3 p-3 rounded-xl m-subtle text-xs">
                  <div className="flex-1 min-w-0">
                    <div className="text-[10px] m-muted">前置入口（第一跳）</div>
                    <div className="font-semibold truncate">{tSrv?.name || `#${ch.TransitNodeID}`}</div>
                    <div className="font-mono text-[11px] m-muted truncate">
                      {tInb ? `${tInb.Name} (:${tInb.ListenPort})` : `#${ch.TransitInboundID}`}
                    </div>
                  </div>
                  <ArrowRight className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                  <div className="flex-1 min-w-0">
                    <div className="text-[10px] m-muted">
                      {isExt ? `后置落地 (${ch.ChainType === 'node_to_http' ? 'HTTP' : 'SOCKS5'} 代理)` : '后置落地（第二跳）'}
                    </div>
                    {isExt ? (
                      <>
                        <div className="font-semibold font-mono truncate">
                          {ch.ExitHost}:{ch.ExitPort}
                        </div>
                        <div className="text-[11px] m-muted truncate">
                          {ch.ExitUsername ? `账号认证: ${ch.ExitUsername}` : '无账密认证'}
                        </div>
                      </>
                    ) : (
                      <>
                        <div className="font-semibold truncate">{lSrv?.name || `#${ch.LandingNodeID}`}</div>
                        <div className="font-mono text-[11px] m-muted truncate">
                          {lInb ? `${lInb.Name} (${lInb.Protocol.toUpperCase()})` : `#${ch.LandingInboundID}`}
                        </div>
                      </>
                    )}
                  </div>
                </div>
              </div>
            )
          })
        )}
      </div>
      )}

      {modalOpen && (
        <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
          <form
            onSubmit={createChain}
            data-chain-modal="true"
            className="m-card w-full max-w-3xl h-[min(86vh,760px)] flex flex-col overflow-hidden text-[13px]"
          >
            <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
              <div className="text-base font-bold">新建链式代理合成节点</div>
              <button type="button" onClick={closeModal} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
                <X className="w-4 h-4" />
              </button>
            </div>

            <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4">

            {/* Chain Type Selector */}
            <div>
              <label className="block m-muted mb-1.5">链式组合方式</label>
              <div className="grid grid-cols-3 gap-2">
                {(
                  [
                    ['node_to_node', '两节点串联', Server],
                    ['node_to_socks5', '节点 + SOCKS5', Globe],
                    ['node_to_http', '节点 + HTTP', Layers],
                  ] as const
                ).map(([id, label, Icon]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => {
                      setChainType(id)
                      if (id === 'node_to_http' && exitPort === 1080) setExitPort(8080)
                      if (id === 'node_to_socks5' && exitPort === 8080) setExitPort(1080)
                    }}
                    className={`py-2 px-2.5 rounded-xl font-medium inline-flex items-center justify-center gap-1.5 transition ${
                      chainType === id ? 'm-cocoa' : 'm-subtle m-muted'
                    }`}
                  >
                    <Icon className="w-3.5 h-3.5" />
                    {label}
                  </button>
                ))}
              </div>
            </div>

            <div>
              <label className="block m-muted mb-1">合成后的订阅节点名称</label>
              <input
                className="m-input w-full"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={
                  chainType === 'node_to_node'
                    ? '如: 香港中转 → 美国落地'
                    : '如: 日本节点 → 美国家宽静态住宅'
                }
              />
            </div>

            <div>
              <label className="block m-muted mb-1">选择前置入口节点（第一跳 · 客户端直接连接）</label>
              <SkinSelect
                value={transitInbID}
                onChange={(v) => setTransitInbID(Number(v))}
                options={[
                  { value: 0, label: '请选择前置节点...' },
                  ...inbounds.map((i) => ({
                    value: i.ID,
                    label: `[${nodeMap[i.NodeID]?.name || `#${i.NodeID}`}] ${i.Name} (${i.Protocol.toUpperCase()} :${i.ListenPort})`,
                  })),
                ]}
                className="w-full"
                testId="chain-transit"
              />
            </div>

            {chainType === 'node_to_node' ? (
              <div className="space-y-3">
                <div>
                  <label className="block m-muted mb-1">选择后置落地节点（第二跳 · 最终出口 IP，支持 VLESS / SS2022 / Hy2）</label>
                  <SkinSelect
                    value={landingInbID}
                    onChange={(v) => setLandingInbID(Number(v))}
                    options={[
                      { value: 0, label: '请选择落地节点...' },
                      ...inbounds.map((i) => ({
                        value: i.ID,
                        label: `[${nodeMap[i.NodeID]?.name || `#${i.NodeID}`}] ${i.Name} (${i.Protocol.toUpperCase()} :${i.ListenPort})`,
                      })),
                    ]}
                    className="w-full"
                    testId="chain-landing"
                  />
                </div>
                <label className="flex items-center gap-2 px-3 py-2 rounded-xl m-subtle cursor-pointer">
                  <input
                    type="checkbox"
                    checked={hideLanding}
                    onChange={(e) => setHideLanding(e.target.checked)}
                  />
                  <span>订阅中隐藏原始落地节点（好友只看到合成后的单个节点）</span>
                </label>
              </div>
            ) : (
              <div className="p-3.5 rounded-2xl m-subtle space-y-3">
                <div>
                  <label className="block m-muted mb-1">
                    快速粘贴 {chainType === 'node_to_http' ? 'HTTP' : 'SOCKS5'} 代理串（自动拆分填充）
                  </label>
                  <input
                    className="m-input w-full font-mono"
                    style={{ background: 'var(--m-card)' }}
                    value={quickPaste}
                    onChange={(e) => handleQuickPaste(e.target.value)}
                    placeholder={
                      chainType === 'node_to_http'
                        ? 'http://user:pass@1.2.3.4:8080 或 1.2.3.4:8080:user:pass'
                        : 'socks5://user:pass@1.2.3.4:1080 或 1.2.3.4:1080:user:pass'
                    }
                  />
                </div>
                <div className="grid grid-cols-3 gap-2">
                  <div className="col-span-2">
                    <label className="block m-muted mb-1">落地代理地址 (IP / 域名)</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitHost}
                      onChange={(e) => setExitHost(e.target.value)}
                      placeholder="203.0.113.10"
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">端口</label>
                    <input
                      type="number"
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitPort}
                      onChange={(e) => setExitPort(Number(e.target.value))}
                    />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <label className="block m-muted mb-1">认证用户名（无认证可留空）</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitUsername}
                      onChange={(e) => setExitUsername(e.target.value)}
                      placeholder="username"
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">认证密码（无认证可留空）</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitPassword}
                      onChange={(e) => setExitPassword(e.target.value)}
                      placeholder="password"
                    />
                  </div>
                </div>
              </div>
            )}

            {/* Delivery Mode */}
            <div>
              <label className="block m-muted mb-1">链式合成交付方式</label>
              <SkinSelect
                value={deliveryMode}
                onChange={(v) => setDeliveryMode(v as DeliveryMode)}
                options={[
                  {
                    value: 'server_xray',
                    label: '服务端 Xray 级联（推荐：合成单一普通节点，全客户端通用）',
                  },
                  {
                    value: 'client_dialer',
                    label: '客户端双跳（Mihomo dialer-proxy / sing-box detour）',
                  },
                ]}
                className="w-full"
                testId="chain-delivery"
              />
            </div>
            </div>

            <div className="px-6 py-4 border-t m-border flex justify-end gap-2.5 shrink-0">
              <button type="button" onClick={closeModal} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
                取消
              </button>
              <button
                type="submit"
                disabled={saving}
                className="px-5 py-2 rounded-xl m-cocoa font-medium text-[13px] cursor-pointer disabled:opacity-50"
              >
                {saving ? '合成中...' : '合成并下发'}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  )
}
