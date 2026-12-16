import { useOwner } from '@admin/adminRole'
import React, { useEffect, useRef, useState } from 'react'
import { NetworkButton } from './nodes/NetworkPanel'
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Check,
  Copy,
  Edit3,
  Eye,
  EyeOff,
  Gauge,
  LayoutGrid,
  List,
  Loader2,
  Plus,
  RefreshCw,
  Terminal,
  Trash2,
  Wifi,
  X,
  Zap,
} from 'lucide-react'
import { apiFetch, copyToClipboard, formatBytes, formatShortDate, formatSpeed } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { RegionFlag } from '@shared/Flags'
import { CardGridSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { cachedServers, enableLocalServer, loadServers, saveServerChange, serversURL } from './servers/serverList'
import { NodeSummary, ToastFn } from '../types'
import { useListOrder } from '../useListOrder'
import { TcpFitWorkbenchModal, WorkbenchTab } from '../components/TcpFitWorkbenchModal'
import { ServerFormModal } from './servers/ServerFormModal'
import { ServerImpact } from './ServiceHealth'

export const ServersPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const owner = useOwner()
  const confirm = useConfirm()
  const mountedRef = useRef(true)
  const abortRef = useRef<AbortController | null>(null)
  const copyTimerRef = useRef<number | null>(null)
  const localTimerRef = useRef<number | null>(null)
  const [nodes, setNodes] = useState<NodeSummary[]>(() => cachedServers() ?? [])
  const [loaded, setLoaded] = useState(() => !!cachedServers())
  const [loadError, setLoadError] = useState(false)
  const pending = useRef(new Set<number>())
  const [busy, setBusy] = useState<ReadonlySet<number>>(() => new Set())
  const [enablingLocal, setEnablingLocal] = useState(false)
  const [viewMode, setViewMode] = useState<'grid' | 'list'>('grid')
  const [hideIP, setHideIP] = useState(false)
  const [addOpen, setAddOpen] = useState(false)
  const [editingNode, setEditingNode] = useState<NodeSummary | null>(null)
  const [installModal, setInstallModal] = useState<{
    name: string
    cmd: string
    dockerCmd: string
    token: string
    monitorOnly?: boolean
  } | null>(null)
  const [installTab, setInstallTab] = useState<'linux' | 'docker'>('linux')
  const [tuneNode, setTuneNode] = useState<NodeSummary | null>(null)
  const [tuneTab, setTuneTab] = useState<WorkbenchTab>('overview')
  const [copied, setCopied] = useState(false)

  const load = async (silent = false) => {
    // --- 后台轮询不打断慢请求，手动刷新和写入后的刷新仍可替换旧请求 ---
    if (!mountedRef.current || (silent && abortRef.current)) return
    abortRef.current?.abort()
    const ctrl = new AbortController()
    abortRef.current = ctrl
    try {
      const data = await loadServers(ctrl.signal)
      if (!mountedRef.current || ctrl.signal.aborted) return
      setNodes(data)
      setLoaded(true)
      setLoadError(false)
    } catch (err: any) {
      if (ctrl.signal.aborted || !mountedRef.current) return
      setLoadError(true)
      if (err?.name === 'AbortError') return
      if (!silent) {
        notify(err.message, 'err')
      }
    } finally {
      if (abortRef.current === ctrl) abortRef.current = null
    }
  }

  useEffect(() => {
    mountedRef.current = true
    load(false)
    const onTick = () => {
      if (document.visibilityState === 'visible') {
        load(true)
      }
    }
    const t = window.setInterval(onTick, 10000)
    document.addEventListener('visibilitychange', onTick)
    return () => {
      mountedRef.current = false
      window.clearInterval(t)
      document.removeEventListener('visibilitychange', onTick)
      abortRef.current?.abort()
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
      if (localTimerRef.current !== null) {
        window.clearTimeout(localTimerRef.current)
        localTimerRef.current = null
      }
    }
  }, [])

  const standaloneNode = nodes.find((n) => n.is_standalone) || null
  const canEnableLocal = !standaloneNode || !standaloneNode.online

  const handleEnableLocal = async () => {
    if (enablingLocal) return
    setEnablingLocal(true)
    try {
      const res = await enableLocalServer()
      if (!mountedRef.current) return
      if (res.online) {
        notify(`已启用本机节点「${res.node.name}」并成功上线！`)
      } else {
        notify(`已启动本机节点「${res.node.name}」，正在建立本地连接...`)
        if (localTimerRef.current !== null) window.clearTimeout(localTimerRef.current)
        localTimerRef.current = window.setTimeout(() => {
          localTimerRef.current = null
          if (mountedRef.current) void load(false)
        }, 1600)
      }
      await load(false)
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || '启用本机节点失败', 'err')
    } finally {
      if (mountedRef.current) setEnablingLocal(false)
    }
  }

  const copyText = async (txt: string) => {
    const ok = await copyToClipboard(txt)
    if (!ok) {
      notify('复制失败，请手动选中复制', 'err')
      return
    }
    setCopied(true)
    notify('已复制到剪贴板')
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current)
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null
      if (mountedRef.current) setCopied(false)
    }, 1800)
  }

  const syncNode = async (n: NodeSummary) => {
    try {
      await apiFetch(`./api/nodes/${n.id}/sync`, { method: 'POST' })
      notify(`已向「${n.name}」推送配置同步`)
      setTimeout(load, 800)
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const rotateToken = async (n: NodeSummary) => {
    try {
      const res = await apiFetch(`./api/nodes/${n.id}/token`, { method: 'POST' })
      setInstallTab('linux')
      setInstallModal({
        name: n.name,
        cmd: res.install_command,
        dockerCmd: res.docker_command || '',
        token: res.install_token,
        monitorOnly: !!n.monitor_only,
      })
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const parseAgentOutput = (raw: any) => {
    if (typeof raw !== 'string') return raw
    const trimmed = raw.trim()
    if (!trimmed) return null
    try {
      return JSON.parse(trimmed)
    } catch {
      return { error: trimmed }
    }
  }

  const probeDualStack = async (n: NodeSummary) => {
    try {
      const res = await apiFetch(`./api/nodes/${n.id}/cmd`, {
        method: 'POST',
        body: JSON.stringify({ action: 'probe_dualstack', payload: {} }),
      })
      if (res?.ok === false) {
        notify('双栈探测失败: ' + (res.error || 'Agent 执行失败'), 'err')
        return
      }
      const out = parseAgentOutput(res?.output)
      if (!out || out.error) {
        notify('双栈探测失败: ' + (out?.error || '未返回有效探测结果'), 'err')
        return
      }
      const v4Text = out.has_ipv4 ? `通 (${out.v4_rtt_ms}ms)` : '不通'
      const v6Text = out.has_ipv6 ? `通 (${out.v6_rtt_ms}ms)` : '不通'
      notify(`${n.name} 双栈出口探测：IPv4 ${v4Text} / IPv6 ${v6Text}`)
      // Persist newly probed dual-stack flags onto the server record.
      await apiFetch(`./api/nodes/${n.id}`, {
        method: 'PUT',
        body: JSON.stringify({ has_ipv4: !!out.has_ipv4, has_ipv6: !!out.has_ipv6 }),
      }).catch(() => {})
      load()
    } catch (err: any) {
      notify('双栈探测失败: ' + err.message, 'err')
    }
  }

  const openTune = (n: NodeSummary, tab: WorkbenchTab = 'overview') => {
    setTuneTab(tab)
    setTuneNode(n)
  }

  const { move: moveNode, saving: savingOrder } = useListOrder(
    serversURL, nodes, setNodes, (node) => node.id, load, notify, '探针节点展示顺序已更新',
  )

  const changeNode = async (n: NodeSummary, action: 'visibility' | 'delete') => {
    if (pending.current.has(n.id)) return
    pending.current.add(n.id)
    setBusy(new Set(pending.current))
    try {
      if (action === 'delete' && !(await confirm({
        title: '删除服务器',
        message: `确认删除服务器「${n.name}」？关联入站、链式路由、监控和延迟历史也会一起删除。` +
          (n.is_standalone ? '' : (n.online ? '远程清理需节点收到退役通知。' : '节点离线，端口和离线配置仍待清理。') + '请在该服务器卸载 Agent 并核对防火墙。'),
        confirmLabel: '确认删除', danger: true,
      }))) return
      if (!mountedRef.current) return
      const fields = action === 'delete' ? null : { public_visible: !n.public_visible }
      const updated = await saveServerChange(n.id, fields)
      if (!mountedRef.current) return
      setNodes(updated)
      if (action === 'delete') notify('服务器已删除')
      else notify(n.public_visible ? `已将「${n.name}」从公共探针隐藏` : `已在公共探针显示「${n.name}」`)
      void load()
    } catch (err: any) {
      if (mountedRef.current) notify(err.message, 'err')
    } finally {
      pending.current.delete(n.id)
      if (mountedRef.current) setBusy(new Set(pending.current))
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <div className="inline-flex items-center p-1 rounded-full m-card">
            <button
              onClick={() => setViewMode('grid')}
              className={`p-1.5 rounded-full ${viewMode === 'grid' ? 'm-cocoa' : 'm-muted'}`}
              title="卡片视图"
            >
              <LayoutGrid className="w-3.5 h-3.5" />
            </button>
            <button
              onClick={() => setViewMode('list')}
              className={`p-1.5 rounded-full ${viewMode === 'list' ? 'm-cocoa' : 'm-muted'}`}
              title="列表视图"
            >
              <List className="w-3.5 h-3.5" />
            </button>
          </div>
          {loaded && <span className="text-xs m-muted">共 {nodes.length} 台纳管服务器（支持调整公共探针展示顺序）</span>}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            onClick={() => setHideIP((v) => !v)}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-card text-xs m-muted cursor-pointer"
          >
            {hideIP ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
            {hideIP ? '显示 IP' : '隐藏 IP'}
          </button>
          {loaded && canEnableLocal && (
            <button
              type="button"
              disabled={enablingLocal}
              onClick={handleEnableLocal}
              data-enable-local-server-btn="true"
              className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-full m-teal-pill text-xs font-semibold shadow-sm hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
              {enablingLocal ? '正在启用本机...' : standaloneNode ? '启动本机节点' : '一键启用本机节点'}
            </button>
          )}
          <button
            onClick={() => setAddOpen(true)}
            data-add-server-btn="true"
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium shadow-sm cursor-pointer"
          >
            <Plus className="w-3.5 h-3.5" />
            添加服务器
          </button>
        </div>
      </div>

      {loaded && <ServerImpact nodes={nodes} />}
      {loadError && (
        <div role="alert" className="m-card p-4 flex items-center justify-between gap-3 text-xs">
          {loaded ? '刷新失败，部分服务器信息可能已过期。' : '服务器列表加载失败。'}
          <button type="button" onClick={() => void load()} className="m-subtle px-3 py-1 rounded cursor-pointer">
            重新加载
          </button>
        </div>
      )}
      {!loaded ? (
        !loadError && <CardGridSkeleton count={3} cols={3} />
      ) : nodes.length === 0 ? (
        <div className="m-card p-10 text-center space-y-4">
          <div className="space-y-1.5">
            <div className="text-sm font-semibold">尚未纳管任何 VPS 服务器</div>
            <div className="text-xs m-muted max-w-lg mx-auto leading-relaxed">
              可直接一键启用当前主控所在机器为本机内置节点（同进程运行、免 SSH 执行命令），或添加远程 VPS 获取已自动适配 root / sudo 的一键安装命令。
            </div>
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2.5">
            <button
              type="button"
              disabled={enablingLocal}
              onClick={handleEnableLocal}
              data-empty-enable-local-btn="true"
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa text-xs font-semibold shadow-sm hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {enablingLocal ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5" />}
              {enablingLocal ? '正在启用本机节点...' : '一键启用本机节点（免命令直连）'}
            </button>
            <button
              type="button"
              onClick={() => setAddOpen(true)}
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5" />
              添加远程 VPS
            </button>
          </div>
        </div>
      ) : viewMode === 'grid' ? (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
          {nodes.map((n, idx) => (
            <div key={n.id} className="m-card p-5 space-y-3">
              <div className="flex items-start justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <span
                    className="w-2.5 h-2.5 rounded-full shrink-0"
                    style={{ background: n.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                  />
                  <RegionFlag code={n.region_code} />
                  <div className="min-w-0">
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span className="text-sm font-semibold truncate">{n.name}</span>
                      {n.monitor_only && (
                        <span className="px-1.5 py-0.5 rounded text-[9.5px] font-medium m-teal-pill shrink-0">
                          纯监控
                        </span>
                      )}
                    </div>
                    <div className="text-[11px] m-muted truncate">
                      {n.group_name} · {n.is_standalone ? '本机单机' : n.agent_version || '等待接入'}
                      {n.os_info ? ` · ${n.os_info.split(' ').slice(0, 2).join(' ')}` : ''}
                    </div>
                  </div>
                </div>
                <div className="flex items-center gap-1 shrink-0">
                  <button
                    type="button"
                    onClick={() => moveNode(idx, -1)}
                    disabled={savingOrder || idx === 0}
                    className="p-1 rounded m-subtle disabled:opacity-30 cursor-pointer"
                    title="探针排序前移"
                  >
                    <ArrowUp className="w-3 h-3" />
                  </button>
                  <button
                    type="button"
                    onClick={() => moveNode(idx, 1)}
                    disabled={savingOrder || idx === nodes.length - 1}
                    className="p-1 rounded m-subtle disabled:opacity-30 cursor-pointer"
                    title="探针排序后移"
                  >
                    <ArrowDown className="w-3 h-3" />
                  </button>
                  <button
                    type="button"
                    disabled={busy.has(n.id)}
                    onClick={() => changeNode(n, 'visibility')}
                    className="p-1 rounded m-subtle cursor-pointer"
                    title={n.public_visible ? '探针公开展示中（点击隐藏）' : '已从探针隐藏（点击公开）'}
                    style={{ color: n.public_visible ? 'var(--m-teal)' : 'var(--m-muted)' }}
                  >
                    {n.public_visible ? <Eye className="w-3 h-3" /> : <EyeOff className="w-3 h-3" />}
                  </button>
                  <span className="px-2 py-0.5 rounded-full text-[10px] font-mono m-rose-pill">
                    {n.traffic_multiplier}x
                  </span>
                </div>
              </div>

              {n.last_config_error && (
                <div className="flex items-start gap-2 p-2.5 rounded-xl bg-red-500/10 text-red-500 text-[11px] break-all">
                  <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
                  <span>内核配置异常：{n.last_config_error}</span>
                </div>
              )}

              <div className="rounded-xl m-subtle p-3 space-y-1.5 text-[11px] font-mono">
                <div className="flex justify-between gap-2">
                  <span className="m-muted shrink-0">IPv4</span>
                  <span className="truncate">{hideIP ? '***.***.***.***' : n.public_ipv4 || '—'}</span>
                </div>
                <div className="flex justify-between gap-2">
                  <span className="m-muted shrink-0">IPv6</span>
                  <span className="truncate">{hideIP ? '****::****' : n.public_ipv6 || '—'}</span>
                </div>
                {n.public_host && (
                  <div className="flex justify-between gap-2">
                    <span className="m-muted shrink-0">优选域名</span>
                    <span className="truncate">{hideIP ? '***.***' : n.public_host}</span>
                  </div>
                )}
                <div className="flex justify-between gap-2">
                  <span className="m-muted shrink-0">实时带宽</span>
                  <span>
                    ↑{formatSpeed(n.live_up_bps)} / ↓{formatSpeed(n.live_down_bps)}
                  </span>
                </div>
                {n.remark && (
                  <div className="pt-1.5 mt-1 border-t m-border font-sans text-[11px] m-muted truncate" title={n.remark}>
                    备注：{n.remark}
                  </div>
                )}
              </div>

              <div className="flex items-center justify-between text-[11px] m-muted">
                <span>
                  {n.monitor_only ? '纯监控探针' : `入站 ${n.inbound_count} 个`} · 配额{' '}
                  {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '不限'}
                </span>
                <span>{formatShortDate(n.billing_expire_at)}</span>
              </div>

              <div className="flex flex-wrap items-center gap-1.5 pt-2 border-t m-border">
                <NetworkButton node={n} reload={load} />
                <button
                  disabled={busy.has(n.id)}
                  onClick={() => setEditingNode(n)}
                  data-edit-server={n.id}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <Edit3 className="w-3 h-3" />
                  编辑
                </button>
                <button
                  onClick={() => openTune(n, 'overview')}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <Gauge className="w-3 h-3" />
                  调优
                </button>
                <button
                  onClick={() => probeDualStack(n)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <Wifi className="w-3 h-3" />
                  双栈探测
                </button>
                <button
                  onClick={() => syncNode(n)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <RefreshCw className="w-3 h-3" />
                  同步
                </button>
                {n.is_standalone ? (
                  !n.online && (
                    <button
                      type="button"
                      disabled={enablingLocal}
                      onClick={handleEnableLocal}
                      className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-teal-pill text-[11px] font-medium hover:opacity-85 disabled:opacity-50 cursor-pointer"
                    >
                      {enablingLocal ? <Loader2 className="w-3 h-3 animate-spin" /> : <Zap className="w-3 h-3" />}
                      启动本机
                    </button>
                  )
                ) : owner && (
                  <button
                    onClick={() => rotateToken(n)}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                  >
                    <Terminal className="w-3 h-3" />
                    安装命令
                  </button>
                )}
                <button
                  disabled={busy.has(n.id)}
                  onClick={() => changeNode(n, 'delete')}
                  className="ml-auto p-1 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                  title="删除服务器"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="m-card p-5 overflow-x-auto">
          <table className="w-full text-xs text-left">
            <thead>
              <tr className="m-muted border-b m-border">
                <th className="py-2 pr-3">排序</th>
                <th className="py-2 pr-3">服务器</th>
                <th className="py-2 pr-3">IPv4 / IPv6</th>
                <th className="py-2 pr-3">实时速率</th>
                <th className="py-2 pr-3">倍率 / 配额</th>
                <th className="py-2 pr-3">探针可见</th>
                <th className="py-2 text-right">操作</th>
              </tr>
            </thead>
            <tbody className="divide-y m-border">
              {nodes.map((n, idx) => (
                <tr key={n.id}>
                  <td className="py-2.5 pr-3 whitespace-nowrap">
                    <div className="inline-flex items-center gap-1">
                      <button
                        type="button"
                        onClick={() => moveNode(idx, -1)}
                        disabled={savingOrder || idx === 0}
                        className="p-1 rounded m-subtle disabled:opacity-30 cursor-pointer"
                      >
                        <ArrowUp className="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onClick={() => moveNode(idx, 1)}
                        disabled={savingOrder || idx === nodes.length - 1}
                        className="p-1 rounded m-subtle disabled:opacity-30 cursor-pointer"
                      >
                        <ArrowDown className="w-3 h-3" />
                      </button>
                    </div>
                  </td>
                  <td className="py-2.5 pr-3">
                    <div className="inline-flex items-center gap-2">
                      <span
                        className="w-2 h-2 rounded-full"
                        style={{ background: n.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                      />
                      <RegionFlag code={n.region_code} />
                      <span className="font-medium">{n.name}</span>
                      {n.monitor_only && (
                        <span className="px-1.5 py-0.5 rounded text-[9.5px] m-teal-pill">纯监控</span>
                      )}
                    </div>
                  </td>
                  <td className="py-2.5 pr-3 font-mono text-[11px] m-muted">
                    {hideIP ? '***.***' : `${n.public_ipv4 || '—'} / ${n.public_ipv6 || '—'}`}
                  </td>
                  <td className="py-2.5 pr-3 font-mono text-[11px]">
                    ↑{formatSpeed(n.live_up_bps)} ↓{formatSpeed(n.live_down_bps)}
                  </td>
                  <td className="py-2.5 pr-3 font-mono">
                    {n.traffic_multiplier}x / {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '不限'}
                  </td>
                  <td className="py-2.5 pr-3">
                    <button
                      type="button"
                      disabled={busy.has(n.id)}
                      onClick={() => changeNode(n, 'visibility')}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded m-subtle text-[11px] cursor-pointer"
                      style={{ color: n.public_visible ? 'var(--m-teal)' : 'var(--m-muted)' }}
                    >
                      {n.public_visible ? <Eye className="w-3 h-3" /> : <EyeOff className="w-3 h-3" />}
                      <span>{n.public_visible ? '公开' : '隐藏'}</span>
                    </button>
                  </td>
                  <td className="py-2.5 text-right space-x-1">
                    <NetworkButton node={n} reload={load} />
                    <button disabled={busy.has(n.id)} onClick={() => setEditingNode(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      编辑
                    </button>
                    <button onClick={() => openTune(n, 'overview')} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      调优
                    </button>
                    <button onClick={() => syncNode(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      同步
                    </button>
                    {n.is_standalone ? (
                      !n.online && (
                        <button
                          type="button"
                          disabled={enablingLocal}
                          onClick={handleEnableLocal}
                          className="px-2 py-1 rounded m-teal-pill font-medium cursor-pointer"
                        >
                          启动本机
                        </button>
                      )
                    ) : owner && (
                      <button onClick={() => rotateToken(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                        安装命令
                      </button>
                    )}
                    <button disabled={busy.has(n.id)} onClick={() => changeNode(n, 'delete')} className="px-2 py-1 rounded text-red-500 cursor-pointer">
                      删除
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {/* Add / Edit Server Modal */}
      {(addOpen || editingNode) && (
        <ServerFormModal
          existing={editingNode}
          notify={notify}
          onClose={() => {
            setAddOpen(false)
            setEditingNode(null)
          }}
          onSaved={(result) => {
            if (!mountedRef.current) return
            setAddOpen(false)
            setEditingNode(null)
            if ('update' in result) {
              setNodes(result.update)
            } else {
              const createdRes = result.created
              setInstallTab('linux')
              setInstallModal({
                name: createdRes.node?.Name || '新服务器',
                cmd: createdRes.install_command,
                dockerCmd: createdRes.docker_command || '',
                token: createdRes.install_token,
                monitorOnly: !!createdRes.node?.MonitorOnly,
              })
            }
            load()
          }}
        />
      )}

      {/* One-Click Agent Install Command Modal (Linux systemd + Docker) */}
      {installModal && (
        <div className="fixed inset-0 z-50 bg-black/45 flex items-center justify-center p-4">
          <div className="m-card w-full max-w-2xl p-6 space-y-4">
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2 flex-wrap">
                <div className="text-sm font-semibold">部署 Agent 至「{installModal.name}」</div>
                {installModal.monitorOnly && (
                  <span className="px-2 py-0.5 rounded-full text-[10.5px] font-medium m-teal-pill">
                    纯监控轻量模式 (--monitor-only)
                  </span>
                )}
              </div>
              <button onClick={() => setInstallModal(null)} className="p-1 m-muted cursor-pointer">
                <X className="w-4 h-4" />
              </button>
            </div>

            <div className="inline-flex items-center p-1 rounded-full m-subtle border m-border text-xs">
              <button
                type="button"
                onClick={() => setInstallTab('linux')}
                className={`px-3.5 py-1 rounded-full font-medium cursor-pointer ${
                  installTab === 'linux' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                Linux 一键脚本 (systemd)
              </button>
              <button
                type="button"
                onClick={() => setInstallTab('docker')}
                className={`px-3.5 py-1 rounded-full font-medium cursor-pointer ${
                  installTab === 'docker' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                Docker 容器一键接入
              </button>
            </div>

            <div className="text-xs m-muted leading-relaxed">
              {installTab === 'docker'
                ? '将对应架构的 w-ui-agent 二进制放置于宿主机 /usr/local/bin/w-ui-agent 并赋予可执行权限后，直接粘贴下方命令即可拉起（已自动适配 root 与非 root 的 sudo 权限，支持 NAS / 群晖 / 飞牛 / 轻量宿主机）：'
                : installModal.monitorOnly
                  ? '纯监控轻量模式不启动代理核心，仅采集 CPU/内存/磁盘/带宽/多线路延迟并反向 WSS 上报（适合 NAS、建站机、展示机）。安装系统服务需管理员权限，下方命令已自动适配 root 与非 root 的 sudo 提权，直接粘贴执行即可：'
                  : '在目标 VPS 终端直接粘贴执行即可（写入 /usr/local/bin 与注册 systemd/OpenRC 系统服务需管理员权限；下方命令已自动适配 root 与非 root 用户的 sudo 提权，无需手动在前面加 sudo）：'}
            </div>

            <pre className="p-4 rounded-xl bg-[#1b1714] text-[#f5eee6] text-xs font-mono whitespace-pre-wrap break-all skin-dark-scroll">
              {installTab === 'docker' && installModal.dockerCmd ? installModal.dockerCmd : installModal.cmd}
            </pre>

            <div className="flex items-center justify-between gap-2 flex-wrap">
              <span className="text-[11px] font-mono m-muted">一次性注册 Token: {installModal.token}</span>
              <button
                type="button"
                onClick={() =>
                  copyText(installTab === 'docker' && installModal.dockerCmd ? installModal.dockerCmd : installModal.cmd)
                }
                className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
              >
                {copied ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
                复制{installTab === 'docker' ? ' Docker ' : ' Linux '}命令
              </button>
            </div>
          </div>
        </div>
      )}

      {/* TCPFit Server Tuning Workbench Modal */}
      {tuneNode && (
        <TcpFitWorkbenchModal
          node={tuneNode}
          allNodes={nodes}
          notify={notify}
          initialTab={tuneTab}
          onClose={() => setTuneNode(null)}
          onUpdated={load}
        />
      )}
    </div>
  )
}

