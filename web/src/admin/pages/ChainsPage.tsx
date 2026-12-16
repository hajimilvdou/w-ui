import { tr } from '../../shared/language.ts'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { ArrowRight, GitFork, Globe, Layers, Plus, Server, Trash2, X } from 'lucide-react'
import { cachedChains, changeChainRoute, createChainRoute, loadChains } from './chainRoutes'
import { chainHost, chainInputHint, chainPort, defaultChainPort, parseExternalProxyURI, type ExternalChainType } from './chainInput'
import { useConfirm } from '@shared/ConfirmDialog'
import { CardGridSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { fetchSwr, readSwrCache } from '@shared/swrCache'
import { ChainRouteModel, InboundModel, NodeSummary, ToastFn } from '../types'

type ChainType = 'node_to_node' | ExternalChainType
type DeliveryMode = 'server_xray' | 'client_dialer'

export const ChainsPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const [chains, setChains] = useState(cachedChains)
  const [nodes, setNodes] = useState<NodeSummary[]>(() => readSwrCache<NodeSummary[]>('./api/nodes') || [])
  const [inbounds, setInbounds] = useState<InboundModel[]>(() => readSwrCache<InboundModel[]>('./api/inbounds') || [])
  const [phase, setPhase] = useState<'loading' | 'ready' | 'failed'>('loading')
  const [pendingID, setPendingID] = useState<number | null>(null)
  const mounted = useRef(false)
  const activeLoad = useRef<AbortController | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const [saving, setSaving] = useState(false)

  const [name, setName] = useState('')
  const [chainType, setChainType] = useState<ChainType>('node_to_node')
  const [deliveryMode, setDeliveryMode] = useState<DeliveryMode>('server_xray')
  const [transitInbID, setTransitInbID] = useState<number>(0)
  const [landingInbID, setLandingInbID] = useState<number>(0)
  const [quickPaste, setQuickPaste] = useState('')
  const [exitHost, setExitHost] = useState('')
  const [exitPort, setExitPort] = useState<string | null>(null)
  const [exitUsername, setExitUsername] = useState('')
  const [exitPassword, setExitPassword] = useState('')
  const [hideLanding, setHideLanding] = useState(false)
  const externalType = chainType === 'node_to_http' ? 'node_to_http' : 'node_to_socks5'
  const displayedPort = exitPort ?? String(defaultChainPort(externalType))
  const pasteInvalid = chainType !== 'node_to_node' && quickPaste !== '' && !exitHost

  const load = async () => {
    activeLoad.current?.abort()
    const controller = new AbortController()
    activeLoad.current = controller
    const { signal } = controller
    setPhase('loading')
    try {
      const [cs, ns, inbs] = await Promise.all([
        loadChains(signal),
        fetchSwr<NodeSummary[]>('./api/nodes', { signal }),
        fetchSwr<InboundModel[]>('./api/inbounds', { signal }),
      ])
      if (signal.aborted) return
      if (!Array.isArray(ns) || !Array.isArray(inbs)) throw new Error(tr('节点列表不完整', 'Incomplete node list'))
      setChains(cs)
      setNodes(ns)
      setInbounds(inbs)
      setPhase('ready')
    } catch (err: any) {
      if (signal.aborted) return
      setPhase('failed')
      notify(err.message || tr('链式路由加载失败', 'Could not load route chains'), 'err')
    }
  }

  useEffect(() => {
    mounted.current = true
    void load()
    return () => {
      mounted.current = false
      activeLoad.current?.abort()
    }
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
    const parsed = parseExternalProxyURI(val, externalType)
    // --- 每次粘贴都替换全部字段，不能把上一条地址或账号带入下一次保存 ---
    if (parsed) setChainType(parsed.type)
    setExitHost(parsed?.host ?? '')
    setExitPort(parsed ? String(parsed.port) : null)
    setExitUsername(parsed?.username ?? '')
    setExitPassword(parsed?.password ?? '')
  }

  const inboundOptions = useMemo(() => inbounds.map(i => ({
    value: i.ID,
    label: `[${nodeMap[i.NodeID]?.name || `#${i.NodeID}`}] ${i.Name} (${i.Protocol.toUpperCase()} :${i.ListenPort})${i.Enabled ? '' : tr(' · 已停用', ' · Disabled')}`,
    disabled: !i.Enabled,
  })), [inbounds, nodeMap])

  const resetForm = () => {
    setName('')
    setChainType('node_to_node')
    setDeliveryMode('server_xray')
    setTransitInbID(0)
    setLandingInbID(0)
    handleQuickPaste('')
    setHideLanding(false)
  }

  const closeModal = () => {
    setModalOpen(false)
    resetForm()
  }

  const createChain = async (e: React.FormEvent) => {
    e.preventDefault()
    if (saving || phase !== 'ready') return
    const entry = inbMap[transitInbID]
    if (!name.trim() || !entry?.Enabled) {
      notify(tr('请填写名称并选择已启用的前置入口', 'Enter a name and select an enabled entry node'), 'err')
      return
    }
    const landing = inbMap[landingInbID]
    const host = chainHost(exitHost)
    const port = chainPort(displayedPort)
    if (chainType === 'node_to_node') {
      if (!landing?.Enabled || landing.ID === entry.ID) {
        notify(tr('请选择已启用且不同于入口的落地入站', 'Choose an enabled exit node different from the entry'), 'err')
        return
      }
    } else if (pasteInvalid || !host || !port) {
      notify(tr('请填写有效的外部落地地址与端口', 'Enter a valid external exit address and port'), 'err')
      return
    }
    setSaving(true)
    try {
      await createChainRoute({
        Name: name.trim(), ChainType: chainType, DeliveryMode: deliveryMode, Enabled: true,
        TransitNodeID: entry.NodeID, TransitInboundID: entry.ID,
        ...(chainType === 'node_to_node'
          ? { LandingNodeID: landing.NodeID, LandingInboundID: landing.ID, HideLandingNode: hideLanding }
          : { ExitHost: host, ExitPort: port, ExitUsername: exitUsername, ExitPassword: exitPassword }),
      })
      if (!mounted.current) return
      closeModal()
      notify(tr('链式路由已创建', 'Route chain created'))
      await load()
    } catch (err: any) {
      if (mounted.current) notify(err.message || tr('创建链式路由失败', 'Could not create route chain'), 'err')
    } finally {
      if (mounted.current) setSaving(false)
    }
  }

  const changeChain = async (ch: ChainRouteModel, enabled: boolean | null) => {
    if (pendingID !== null || phase !== 'ready') return
    setPendingID(ch.ID)
    try {
      if (enabled === null) {
        const ok = await confirm({ title: tr('删除链式路由', 'Delete route chain'), message: tr('确认删除「{0}」？此操作会影响使用该链路的用户。', 'Delete “{0}”? This will affect users of the route.', ch.Name), confirmLabel: tr('确认删除', 'Delete'), danger: true })
        if (!ok || !mounted.current) return
      }
      await changeChainRoute(ch.ID, enabled)
      if (!mounted.current) return
      notify(enabled === null ? tr('链式路由已删除', 'Route chain deleted') : enabled ? tr('已保存启用设置', 'Enabled') : tr('已保存暂停设置', 'Paused'))
      await load()
    } catch (err: any) {
      if (mounted.current) notify(err.message || tr('链式路由操作失败', 'Route chain operation failed'), 'err')
    } finally {
      if (mounted.current) setPendingID(null)
    }
  }

  const chainBadge = (t: string) => {
    if (t === 'node_to_socks5') return tr('节点 + SOCKS5', 'Node + SOCKS5')
    if (t === 'node_to_http') return tr('节点 + HTTP', 'Node + HTTP')
    return tr('两节点串联', 'Two linked nodes')
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="text-sm font-semibold">{tr('链式代理与多跳合成节点', 'Route chains and multi-hop nodes')}</div>
          <div className="text-xs m-muted">
            {tr('支持「两节点前后串联合成为一节点」或「单节点搭配外部 SOCKS5 / HTTP 住宅家宽代理合成为一节点」，支持服务端 Xray 全客户端通用级联与客户端 dialer-proxy 双模式', 'Combine two nodes or pair a node with an external residential SOCKS5 or HTTP proxy. Use server-side Xray chaining for all clients or client-side dialer-proxy.')}
          </div>
        </div>
        <button
          onClick={() => {
            resetForm()
            setModalOpen(true)
          }}
          disabled={phase !== 'ready' || pendingID !== null || saving}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium cursor-pointer disabled:opacity-50"
        >
          <Plus className="w-3.5 h-3.5" />
          {tr('新建链式合成节点', 'Create route chain')}
        </button>
      </div>

      {phase === 'failed' ? (
        <div role="alert" className="m-card p-4 text-xs flex items-center justify-between gap-2">
          <span>{tr('路由或节点列表未能完整加载，请重新加载后再操作。', 'Some routes or nodes failed to load. Reload before continuing.')}</span>
          <button type="button" className="underline" onClick={load}>{tr('重新加载', 'Reload')}</button>
        </div>
      ) : phase === 'loading' && chains.length === 0 ? (
        <CardGridSkeleton count={2} cols={2} />
      ) : (
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        {chains.length === 0 ? (
          <div className="col-span-full m-card p-12 text-center text-xs m-muted space-y-1">
            <div>{tr('暂无链式合成节点', 'No route chains yet')}</div>
            <div>{tr('支持将「优化中转节点 → 干净落地节点」或「自建节点 → 外部 SOCKS5 / HTTP 家宽代理」合成一个节点直接下发给用户', 'Deliver a relay and exit node, or your own node and an external SOCKS5 or HTTP residential proxy, as one subscription node.')}</div>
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
                      {ch.DeliveryMode === 'client_dialer' ? tr('客户端 dialer-proxy', 'Client-side dialer-proxy') : tr('服务端单节点级联', 'Server-side single node')}
                    </span>
                  </div>
                  <div className="flex items-center gap-1 shrink-0">
                    <button
                      disabled={phase !== 'ready' || pendingID !== null}
                      onClick={() => changeChain(ch, !ch.Enabled)}
                      className={`px-2 py-1 rounded-lg text-[10px] font-medium cursor-pointer ${
                        ch.Enabled ? 'm-teal-pill' : 'm-subtle m-muted'
                      }`}
                    >
                      {pendingID === ch.ID ? tr('处理中…', 'Processing…') : ch.Enabled ? tr('已启用', 'Enabled') : tr('已暂停', 'Paused')}
                    </button>
                    <button
                      aria-label={tr('删除路由 {0}', 'Delete route {0}', ch.Name)}
                      disabled={phase !== 'ready' || pendingID !== null}
                      onClick={() => changeChain(ch, null)}
                      className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>

                <div className="flex items-center gap-3 p-3 rounded-xl m-subtle text-xs">
                  <div className="flex-1 min-w-0">
                    <div className="text-[10px] m-muted">{tr('前置入口（第一跳）', 'Entry (first hop)')}</div>
                    <div className="font-semibold truncate">{tSrv?.name || `#${ch.TransitNodeID}`}</div>
                    <div className="font-mono text-[11px] m-muted truncate">
                      {tInb ? `${tInb.Name} (:${tInb.ListenPort})` : `#${ch.TransitInboundID}`}
                    </div>
                  </div>
                  <ArrowRight className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                  <div className="flex-1 min-w-0">
                    <div className="text-[10px] m-muted">
                      {isExt ? tr('后置落地 ({0} 代理)', 'Exit ({0} proxy)', ch.ChainType === 'node_to_http' ? 'HTTP' : 'SOCKS5') : tr('后置落地（第二跳）', 'Exit (second hop)')}
                    </div>
                    {isExt ? (
                      <>
                        <div className="font-semibold font-mono truncate">
                          {ch.ExitHost}:{ch.ExitPort}
                        </div>
                        <div className="text-[11px] m-muted truncate">
                          {ch.HasAuth ? tr('已配置账密认证', 'Username and password configured') : tr('无账密认证', 'No username or password')}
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
            inert={saving}
            data-chain-modal="true"
            className="m-card w-full max-w-3xl h-[min(86vh,760px)] flex flex-col overflow-hidden text-[13px]"
          >
            <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
              <div className="text-base font-bold">{tr('新建链式代理合成节点', 'Create a route chain')}</div>
              <button type="button" onClick={closeModal} className="p-1.5 rounded-lg m-muted hover:opacity-80 cursor-pointer">
                <X className="w-4 h-4" />
              </button>
            </div>

            <div className="p-6 overflow-y-auto no-scrollbar flex-1 space-y-4">

            {/* Chain Type Selector */}
            <div>
              <label className="block m-muted mb-1.5">{tr('链式组合方式', 'Chain type')}</label>
              <div className="grid grid-cols-3 gap-2">
                {(
                  [
                    ['node_to_node', tr('两节点串联', 'Two linked nodes'), Server],
                    ['node_to_socks5', tr('节点 + SOCKS5', 'Node + SOCKS5'), Globe],
                    ['node_to_http', tr('节点 + HTTP', 'Node + HTTP'), Layers],
                  ] as const
                ).map(([id, label, Icon]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => {
                      if (id !== chainType) setQuickPaste('')
                      setChainType(id)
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
              <label className="block m-muted mb-1">{tr('合成后的订阅节点名称', 'Subscription node name')}</label>
              <input
                className="m-input w-full"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={
                  chainType === 'node_to_node'
                    ? tr('如: 香港中转 → 美国落地', 'e.g. Hong Kong relay → US exit')
                    : tr('如: 日本节点 → 美国家宽静态住宅', 'e.g. Japan node → US static residential IP')
                }
              />
            </div>

            <div>
              <label className="block m-muted mb-1">{tr('选择前置入口节点（第一跳 · 客户端直接连接）', 'Choose the entry node (first hop, connects directly to the client)')}</label>
              <SkinSelect
                value={transitInbID}
                onChange={(v) => {
                  setTransitInbID(Number(v))
                  if (Number(v) === landingInbID) setLandingInbID(0)
                }}
                options={[
                  { value: 0, label: tr('请选择前置节点...', 'Choose an entry node…') },
                  ...inboundOptions,
                ]}
                className="w-full"
                testId="chain-transit"
              />
            </div>

            {chainType === 'node_to_node' ? (
              <div className="space-y-3">
                <div>
                  <label className="block m-muted mb-1">{tr('选择后置落地节点（第二跳 · 最终出口 IP，支持 VLESS / SS2022 / Hy2）', 'Choose the exit node (second hop and final IP, supports VLESS / SS2022 / Hy2)')}</label>
                  <SkinSelect
                    value={landingInbID}
                    onChange={(v) => setLandingInbID(Number(v))}
                    options={[
                      { value: 0, label: tr('请选择落地节点...', 'Choose an exit node…') },
                      ...inboundOptions.map(i => i.value === transitInbID ? { ...i, disabled: true } : i),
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
                  <span>{tr('自动分配时隐藏原始落地节点，手选套餐仍会单独下发已勾选的落地节点。', 'Hide the original exit node on automatic assignment. Plans that explicitly select it will still list it separately.')}</span>
                </label>
              </div>
            ) : (
              <div className="p-3.5 rounded-2xl m-subtle space-y-3">
                <div>
                  <label className="block m-muted mb-1">
                    {tr('快速粘贴', 'Quick paste')} {chainType === 'node_to_http' ? 'HTTP' : 'SOCKS5'} {tr('代理串（自动拆分填充）', 'proxy string (auto-fill fields)')}
                  </label>
                  <input
                    className="m-input w-full font-mono"
                    style={{ background: 'var(--m-card)' }}
                    value={quickPaste}
                    type="password"
                    autoComplete="new-password"
                    aria-invalid={pasteInvalid}
                    onChange={(e) => handleQuickPaste(e.target.value)}
                    placeholder={
                      chainType === 'node_to_http'
                        ? tr('http://user:pass@1.2.3.4:8080 或 1.2.3.4:8080:user:pass', 'http://user:pass@1.2.3.4:8080 or 1.2.3.4:8080:user:pass')
                        : tr('socks5://user:pass@1.2.3.4:1080 或 1.2.3.4:1080:user:pass', 'socks5://user:pass@1.2.3.4:1080 or 1.2.3.4:1080:user:pass')
                    }
                  />
                  {pasteInvalid && <p role="alert" className="text-xs mt-1">{chainInputHint}</p>}
                </div>
                <div className="grid grid-cols-3 gap-2" onChange={() => setQuickPaste('')}>
                  <div className="col-span-2">
                    <label className="block m-muted mb-1">{tr('落地代理地址 (IP / 域名)', 'Exit proxy address (IP or domain)')}</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitHost}
                      onChange={(e) => setExitHost(e.target.value)}
                      placeholder="203.0.113.10"
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('端口', 'Port')}</label>
                    <input
                      inputMode="numeric"
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={displayedPort}
                      onChange={(e) => setExitPort(e.target.value)}
                    />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2" onChange={() => setQuickPaste('')}>
                  <div>
                    <label className="block m-muted mb-1">{tr('认证用户名（无认证可留空）', 'Username (blank if none)')}</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitUsername}
                      onChange={(e) => setExitUsername(e.target.value)}
                      placeholder="username"
                    />
                  </div>
                  <div>
                    <label className="block m-muted mb-1">{tr('认证密码（无认证可留空）', 'Password (blank if none)')}</label>
                    <input
                      className="m-input w-full font-mono"
                      style={{ background: 'var(--m-card)' }}
                      value={exitPassword}
                      type="password"
                      autoComplete="new-password"
                      onChange={(e) => setExitPassword(e.target.value)}
                      placeholder="password"
                    />
                  </div>
                </div>
              </div>
            )}

            {/* Delivery Mode */}
            <div>
              <label className="block m-muted mb-1">{tr('链式合成交付方式', 'Delivery method')}</label>
              <SkinSelect
                value={deliveryMode}
                onChange={(v) => setDeliveryMode(v as DeliveryMode)}
                options={[
                  {
                    value: 'server_xray',
                    label: tr('服务端 Xray 级联（推荐：合成单一普通节点，全客户端通用）', 'Server-side Xray chain (recommended, one node for all clients)'),
                  },
                  {
                    value: 'client_dialer',
                    label: tr('客户端双跳（Mihomo dialer-proxy / sing-box detour）', 'Client-side two hops (Mihomo dialer-proxy / sing-box detour)'),
                  },
                ]}
                className="w-full"
                testId="chain-delivery"
              />
            </div>
            </div>

            <div className="px-6 py-4 border-t m-border flex justify-end gap-2.5 shrink-0">
              <button type="button" onClick={closeModal} className="px-4 py-2 rounded-xl m-subtle text-[13px] cursor-pointer">
                {tr('取消', 'Cancel')}
              </button>
              <button
                type="submit"
                disabled={saving || pasteInvalid}
                className="px-5 py-2 rounded-xl m-cocoa font-medium text-[13px] cursor-pointer disabled:opacity-50"
              >
                {saving ? tr('合成中...', 'Creating…') : tr('合成并下发', 'Create and deploy')}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  )
}
