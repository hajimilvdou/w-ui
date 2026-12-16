import { canDiagnose } from '../permissions'
import { tr } from '../../shared/language.ts'
import { useOwner, useAccess } from '@admin/adminRole'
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
  const access = useAccess()
  const canDelete = access.nodes === 'write' && access.chains === 'write'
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
        notify(tr('已启用本机节点「{0}」并成功上线！', 'Local node “{0}” is enabled and online.', res.node.name))
      } else {
        notify(tr('已启动本机节点「{0}」，正在建立本地连接...', 'Local node “{0}” started. Connecting…', res.node.name))
        if (localTimerRef.current !== null) window.clearTimeout(localTimerRef.current)
        localTimerRef.current = window.setTimeout(() => {
          localTimerRef.current = null
          if (mountedRef.current) void load(false)
        }, 1600)
      }
      await load(false)
    } catch (err: any) {
      if (mountedRef.current) notify(err.message || tr('启用本机节点失败', 'Could not enable local node'), 'err')
    } finally {
      if (mountedRef.current) setEnablingLocal(false)
    }
  }

  const copyText = async (txt: string) => {
    const ok = await copyToClipboard(txt)
    if (!ok) {
      notify(tr('复制失败，请手动选中复制', 'Copy failed. Select the text and copy it manually.'), 'err')
      return
    }
    setCopied(true)
    notify(tr('已复制到剪贴板', 'Copied to clipboard'))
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
      notify(tr('已向「{0}」推送配置同步', 'Sent a configuration sync to “{0}”', n.name))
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
        notify(tr('双栈探测失败: ', 'Dual-stack check failed: ') + (res.error || tr('Agent 执行失败', 'Agent command failed')), 'err')
        return
      }
      const out = parseAgentOutput(res?.output)
      if (!out || out.error) {
        notify(tr('双栈探测失败: ', 'Dual-stack check failed: ') + (out?.error || tr('未返回有效探测结果', 'No valid result returned')), 'err')
        return
      }
      const v4Text = out.has_ipv4 ? tr('通 ({0}ms)', 'Reachable ({0} ms)', out.v4_rtt_ms) : tr('不通', 'Unreachable')
      const v6Text = out.has_ipv6 ? tr('通 ({0}ms)', 'Reachable ({0} ms)', out.v6_rtt_ms) : tr('不通', 'Unreachable')
      notify(tr('{0} 双栈出口探测：IPv4 {1} / IPv6 {2}', '{0} outbound check: IPv4 {1} / IPv6 {2}', n.name, v4Text, v6Text))
      // Persist newly probed dual-stack flags onto the server record.
      await apiFetch(`./api/nodes/${n.id}`, {
        method: 'PUT',
        body: JSON.stringify({ has_ipv4: !!out.has_ipv4, has_ipv6: !!out.has_ipv6 }),
      }).catch(() => {})
      load()
    } catch (err: any) {
      notify(tr('双栈探测失败: ', 'Dual-stack check failed: ') + err.message, 'err')
    }
  }

  const openTune = (n: NodeSummary, tab: WorkbenchTab = 'overview') => {
    setTuneTab(tab)
    setTuneNode(n)
  }

  const { move: moveNode, saving: savingOrder } = useListOrder(
    serversURL, nodes, setNodes, (node) => node.id, load, notify, tr('探针节点展示顺序已更新', 'Status page order updated'),
  )

  const changeNode = async (n: NodeSummary, action: 'visibility' | 'delete') => {
    if (pending.current.has(n.id)) return
    pending.current.add(n.id)
    setBusy(new Set(pending.current))
    try {
      if (action === 'delete' && !(await confirm({
        title: tr('删除服务器', 'Delete server'),
        message: tr('确认删除服务器「{0}」？关联入站、链式路由、监控和延迟历史也会一起删除。', 'Delete server “{0}”? This also removes its inbound nodes, proxy chains, monitoring data and latency history.', n.name) +
          (n.is_standalone ? '' : (n.online ? tr('远程清理需节点收到退役通知。', 'Remote cleanup requires the node to receive its retirement notice.') : tr('节点离线，端口和离线配置仍待清理。', 'The node is offline. Ports and cached settings still need cleanup.')) + tr('请在该服务器卸载 Agent 并核对防火墙。', 'Uninstall the Agent on that server and check its firewall.')),
        confirmLabel: tr('确认删除', 'Delete'), danger: true,
      }))) return
      if (!mountedRef.current) return
      const fields = action === 'delete' ? null : { public_visible: !n.public_visible }
      const updated = await saveServerChange(n.id, fields)
      if (!mountedRef.current) return
      setNodes(updated)
      if (action === 'delete') notify(tr('服务器已删除', 'Server deleted'))
      else notify(n.public_visible ? tr('已将「{0}」从公共探针隐藏', '“{0}” hidden from the public status page', n.name) : tr('已在公共探针显示「{0}」', '“{0}” is visible on the public status page', n.name))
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
              title={tr('卡片视图', 'Card view')}
            >
              <LayoutGrid className="w-3.5 h-3.5" />
            </button>
            <button
              onClick={() => setViewMode('list')}
              className={`p-1.5 rounded-full ${viewMode === 'list' ? 'm-cocoa' : 'm-muted'}`}
              title={tr('列表视图', 'List view')}
            >
              <List className="w-3.5 h-3.5" />
            </button>
          </div>
          {loaded && <span className="text-xs m-muted">{tr('共', 'Total:')} {nodes.length} {tr('台纳管服务器（支持调整公共探针展示顺序）', 'managed servers (reorder for the public status page)')}</span>}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            onClick={() => setHideIP((v) => !v)}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-full m-card text-xs m-muted cursor-pointer"
          >
            {hideIP ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
            {hideIP ? tr('显示 IP', 'Show IP') : tr('隐藏 IP', 'Hide IP')}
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
              {enablingLocal ? tr('正在启用本机...', 'Enabling local node…') : standaloneNode ? tr('启动本机节点', 'Start local node') : tr('一键启用本机节点', 'Enable local node')}
            </button>
          )}
          <button
            onClick={() => setAddOpen(true)}
            data-add-server-btn="true"
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium shadow-sm cursor-pointer"
          >
            <Plus className="w-3.5 h-3.5" />
            {tr('添加服务器', 'Add server')}
          </button>
        </div>
      </div>

      {canDiagnose(access) && loaded && <ServerImpact nodes={nodes} />}
      {loadError && (
        <div role="alert" className="m-card p-4 flex items-center justify-between gap-3 text-xs">
          {loaded ? tr('刷新失败，部分服务器信息可能已过期。', 'Refresh failed. Some server details may be out of date.') : tr('服务器列表加载失败。', 'Failed to load servers.')}
          <button type="button" onClick={() => void load()} className="m-subtle px-3 py-1 rounded cursor-pointer">
            {tr('重新加载', 'Reload')}
          </button>
        </div>
      )}
      {!loaded ? (
        !loadError && <CardGridSkeleton count={3} cols={3} />
      ) : nodes.length === 0 ? (
        <div className="m-card p-10 text-center space-y-4">
          <div className="space-y-1.5">
            <div className="text-sm font-semibold">{tr('尚未纳管任何 VPS 服务器', 'No VPS servers connected yet')}</div>
            <div className="text-xs m-muted max-w-lg mx-auto leading-relaxed">
              {tr('可直接一键启用当前主控所在机器为本机内置节点（同进程运行、免 SSH 执行命令），或添加远程 VPS 获取已自动适配 root / sudo 的一键安装命令。', 'Enable the built-in node on this machine without SSH, or add a remote VPS to generate an install command with automatic root or sudo support.')}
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
              {enablingLocal ? tr('正在启用本机节点...', 'Enabling local node…') : tr('一键启用本机节点（免命令直连）', 'Enable local node (no commands)')}
            </button>
            <button
              type="button"
              onClick={() => setAddOpen(true)}
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5" />
              {tr('添加远程 VPS', 'Add remote VPS')}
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
                          {tr('纯监控', 'Monitor only')}
                        </span>
                      )}
                    </div>
                    <div className="text-[11px] m-muted truncate">
                      {n.group_name} · {n.is_standalone ? tr('本机单机', 'Local') : n.agent_version || tr('等待接入', 'Waiting for connection')}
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
                    title={tr('探针排序前移', 'Move up on status page')}
                  >
                    <ArrowUp className="w-3 h-3" />
                  </button>
                  <button
                    type="button"
                    onClick={() => moveNode(idx, 1)}
                    disabled={savingOrder || idx === nodes.length - 1}
                    className="p-1 rounded m-subtle disabled:opacity-30 cursor-pointer"
                    title={tr('探针排序后移', 'Move down on status page')}
                  >
                    <ArrowDown className="w-3 h-3" />
                  </button>
                  <button
                    type="button"
                    disabled={busy.has(n.id)}
                    onClick={() => changeNode(n, 'visibility')}
                    className="p-1 rounded m-subtle cursor-pointer"
                    title={n.public_visible ? tr('探针公开展示中（点击隐藏）', 'Visible on status page (click to hide)') : tr('已从探针隐藏（点击公开）', 'Hidden on status page (click to show)')}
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
                  <span>{tr('内核配置异常：', 'Core configuration issue:')} {n.last_config_error}</span>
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
                    <span className="m-muted shrink-0">{tr('优选域名', 'Preferred domain')}</span>
                    <span className="truncate">{hideIP ? '***.***' : n.public_host}</span>
                  </div>
                )}
                <div className="flex justify-between gap-2">
                  <span className="m-muted shrink-0">{tr('实时带宽', 'Live bandwidth')}</span>
                  <span>
                    ↑{formatSpeed(n.live_up_bps)} / ↓{formatSpeed(n.live_down_bps)}
                  </span>
                </div>
                {n.remark && (
                  <div className="pt-1.5 mt-1 border-t m-border font-sans text-[11px] m-muted truncate" title={n.remark}>
                    {tr('备注：', 'Note:')} {n.remark}
                  </div>
                )}
              </div>

              <div className="flex items-center justify-between text-[11px] m-muted">
                <span>
                  {n.monitor_only ? tr('纯监控探针', 'Monitoring only') : tr('入站 {0} 个', '{0} inbounds', n.inbound_count)} {tr('· 配额', '· Quota')}{' '}
                  {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : tr('不限', 'Unlimited')}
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
                  {tr('编辑', 'Edit')}
                </button>
                <button
                  onClick={() => openTune(n, 'overview')}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <Gauge className="w-3 h-3" />
                  {tr('调优', 'Tune')}
                </button>
                <button
                  onClick={() => probeDualStack(n)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <Wifi className="w-3 h-3" />
                  {tr('双栈探测', 'Check IPv4/IPv6')}
                </button>
                <button
                  onClick={() => syncNode(n)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                >
                  <RefreshCw className="w-3 h-3" />
                  {tr('同步', 'Sync')}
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
                      {tr('启动本机', 'Start local node')}
                    </button>
                  )
                ) : owner && (
                  <button
                    onClick={() => rotateToken(n)}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-subtle text-[11px] hover:opacity-80 cursor-pointer"
                  >
                    <Terminal className="w-3 h-3" />
                    {tr('安装命令', 'Install command')}
                  </button>
                )}
                {canDelete && <button
                  disabled={busy.has(n.id)}
                  onClick={() => changeNode(n, 'delete')}
                  className="ml-auto p-1 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                  title={tr('删除服务器', 'Delete server')}
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>}
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="m-card p-5 overflow-x-auto">
          <table className="w-full text-xs text-left">
            <thead>
              <tr className="m-muted border-b m-border">
                <th className="py-2 pr-3">{tr('排序', 'Order')}</th>
                <th className="py-2 pr-3">{tr('服务器', 'Servers')}</th>
                <th className="py-2 pr-3">IPv4 / IPv6</th>
                <th className="py-2 pr-3">{tr('实时速率', 'Live speed')}</th>
                <th className="py-2 pr-3">{tr('倍率 / 配额', 'Multiplier / Quota')}</th>
                <th className="py-2 pr-3">{tr('探针可见', 'On status page')}</th>
                <th className="py-2 text-right">{tr('操作', 'Actions')}</th>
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
                        <span className="px-1.5 py-0.5 rounded text-[9.5px] m-teal-pill">{tr('纯监控', 'Monitor only')}</span>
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
                    {n.traffic_multiplier}x / {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : tr('不限', 'Unlimited')}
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
                      <span>{n.public_visible ? tr('公开', 'Public') : tr('隐藏', 'Hidden')}</span>
                    </button>
                  </td>
                  <td className="py-2.5 text-right space-x-1">
                    <NetworkButton node={n} reload={load} />
                    <button disabled={busy.has(n.id)} onClick={() => setEditingNode(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      {tr('编辑', 'Edit')}
                    </button>
                    <button onClick={() => openTune(n, 'overview')} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      {tr('调优', 'Tune')}
                    </button>
                    <button onClick={() => syncNode(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                      {tr('同步', 'Sync')}
                    </button>
                    {n.is_standalone ? (
                      !n.online && (
                        <button
                          type="button"
                          disabled={enablingLocal}
                          onClick={handleEnableLocal}
                          className="px-2 py-1 rounded m-teal-pill font-medium cursor-pointer"
                        >
                          {tr('启动本机', 'Start local node')}
                        </button>
                      )
                    ) : owner && (
                      <button onClick={() => rotateToken(n)} className="px-2 py-1 rounded m-subtle cursor-pointer">
                        {tr('安装命令', 'Install command')}
                      </button>
                    )}
                    {canDelete && <button disabled={busy.has(n.id)} onClick={() => changeNode(n, 'delete')} className="px-2 py-1 rounded text-red-500 cursor-pointer">
                      {tr('删除', 'Delete')}
                    </button>}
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
                name: createdRes.node?.Name || tr('新服务器', 'New server'),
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
                <div className="text-sm font-semibold">{tr('部署 Agent 至「', 'Deploy Agent to “')}{installModal.name}」</div>
                {installModal.monitorOnly && (
                  <span className="px-2 py-0.5 rounded-full text-[10.5px] font-medium m-teal-pill">
                    {tr('纯监控轻量模式 (--monitor-only)', 'Monitoring only (--monitor-only)')}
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
                {tr('Linux 一键脚本 (systemd)', 'Linux install script (systemd)')}
              </button>
              <button
                type="button"
                onClick={() => setInstallTab('docker')}
                className={`px-3.5 py-1 rounded-full font-medium cursor-pointer ${
                  installTab === 'docker' ? 'm-cocoa' : 'm-muted'
                }`}
              >
                {tr('Docker 容器一键接入', 'Connect via Docker')}
              </button>
            </div>

            <div className="text-xs m-muted leading-relaxed">
              {installTab === 'docker'
                ? tr('将对应架构的 w-ui-agent 二进制放置于宿主机 /usr/local/bin/w-ui-agent 并赋予可执行权限后，直接粘贴下方命令即可拉起（已自动适配 root 与非 root 的 sudo 权限，支持 NAS / 群晖 / 飞牛 / 轻量宿主机）：', 'Place the w-ui-agent binary for your architecture at /usr/local/bin/w-ui-agent on the host and make it executable. Run the command below. It uses sudo automatically if needed and supports NAS, Synology, fnOS and lightweight hosts.')
                : installModal.monitorOnly
                  ? tr('纯监控轻量模式不启动代理核心，仅采集 CPU/内存/磁盘/带宽/多线路延迟并反向 WSS 上报（适合 NAS、建站机、展示机）。安装系统服务需管理员权限，下方命令已自动适配 root 与非 root 的 sudo 提权，直接粘贴执行即可：', 'Monitoring mode skips the proxy core. It reports CPU, memory, disk, bandwidth and latency over WSS. This suits NAS, web and display servers. Run the command below to install the system service. It uses sudo automatically if needed.')
                  : tr('在目标 VPS 终端直接粘贴执行即可（写入 /usr/local/bin 与注册 systemd/OpenRC 系统服务需管理员权限；下方命令已自动适配 root 与非 root 用户的 sudo 提权，无需手动在前面加 sudo）：', 'Run this command in the target VPS terminal. Writing to /usr/local/bin and registering a systemd or OpenRC service require administrator privileges. The command uses sudo automatically if needed.')}
            </div>

            <pre className="p-4 rounded-xl bg-[#1b1714] text-[#f5eee6] text-xs font-mono whitespace-pre-wrap break-all skin-dark-scroll">
              {installTab === 'docker' && installModal.dockerCmd ? installModal.dockerCmd : installModal.cmd}
            </pre>

            <div className="flex items-center justify-between gap-2 flex-wrap">
              <span className="text-[11px] font-mono m-muted">{tr('一次性注册 Token:', 'One-time registration token:')} {installModal.token}</span>
              <button
                type="button"
                onClick={() =>
                  copyText(installTab === 'docker' && installModal.dockerCmd ? installModal.dockerCmd : installModal.cmd)
                }
                className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
              >
                {copied ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
                {tr('复制', 'Copy')}{installTab === 'docker' ? ' Docker ' : ' Linux '}{tr('命令', 'Command')}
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

