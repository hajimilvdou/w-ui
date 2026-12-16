import { tr } from '../../shared/language.ts'
import React, { useEffect, useMemo, useState } from 'react'
import { Flame, Server, WifiOff, X } from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { NodeSummary, ToastFn } from '../types'
import { BrutalWorkbenchPanel } from './BrutalWorkbenchPanel'
import { filterBrutalEligibleNodes } from '../pages/drool/brutalTask'

export interface BrutalWorkbenchModalProps {
  nodes: NodeSummary[]
  initialNodeId?: number
  notify: ToastFn
  onClose: () => void
  onUpdated?: () => void
}

export const BrutalWorkbenchModal: React.FC<BrutalWorkbenchModalProps> = ({
  nodes,
  initialNodeId,
  notify,
  onClose,
  onUpdated,
}) => {
  // M04: 统一排除纯监控节点，全部为监控节点时显示空状态而非回退显示监控节点
  const selectableNodes = useMemo(() => filterBrutalEligibleNodes(nodes), [nodes])

  // --- 入口只决定初始选择，刷新列表时保留手动选中的服务器 ---
  const [activeNodeId, setActiveNodeId] = useState(() =>
    initialNodeId ?? selectableNodes.find(n => n.online)?.id ?? selectableNodes[0]?.id
  )

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const activeNode = selectableNodes.find(n => n.id === activeNodeId) ?? selectableNodes[0]

  return (
    <div
      className="fixed inset-0 z-50 bg-black/50 backdrop-blur-sm flex items-center justify-center p-3 sm:p-4"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        className="m-card tcpfit-modal w-full max-w-5xl h-[88vh] flex flex-col p-5 sm:p-6 text-[13px]"
        data-brutal-workbench-modal="true"
      >
        {/* Header */}
        <div className="flex items-start justify-between gap-3 pb-3.5 border-b m-border shrink-0">
          <div className="space-y-1 min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <div className="w-8 h-8 rounded-xl m-rose-pill flex items-center justify-center shrink-0">
                <Flame className="w-4 h-4" />
              </div>
              <div className="text-base font-bold tracking-tight">
                {tr('节点加速 · S13 TCP Brutal', 'Node acceleration · S13 TCP Brutal')}
              </div>
              {activeNode && (
                <span
                  className={`px-2.5 py-0.5 rounded-full text-[11px] font-semibold ${
                    activeNode.online ? 'm-teal-pill' : 'm-subtle m-muted'
                  }`}
                >
                  {activeNode.name} · {activeNode.online ? tr('在线', 'Online') : tr('离线', 'Offline')}
                </span>
              )}
            </div>
            <div className="text-xs m-muted">
              {tr('先选服务器，再设置带宽和分配方式。保存后，手机和电脑不用重新导入订阅。', 'Choose a server, then set the bandwidth and how to share it. You won\'t need to reimport subscriptions on your devices.')}
            </div>
          </div>

          <button
            type="button"
            onClick={onClose}
            aria-label={tr('关闭节点狂暴加速控制台', 'Close node acceleration')}
            className="p-2 rounded-xl tcpfit-tab-btn cursor-pointer shrink-0"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Server Switcher Bar (for managing per-node Brutal across all proxy servers from NodesPage) */}
        {selectableNodes.length > 0 && (
          <div className="flex items-center gap-2 py-3 border-b m-border overflow-x-auto no-scrollbar shrink-0">
            <span className="text-[11px] m-muted inline-flex items-center gap-1 shrink-0 mr-1">
              <Server className="w-3.5 h-3.5" />
              {tr('选择服务器', 'Choose a server')}
            </span>
            {selectableNodes.map((srv) => {
              const selected = activeNode?.id === srv.id
              return (
                <button
                  key={srv.id}
                  type="button"
                  data-brutal-server-tab={srv.id}
                  onClick={() => setActiveNodeId(srv.id)}
                  className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-xs font-semibold whitespace-nowrap cursor-pointer transition ${
                    selected ? 'm-cocoa shadow-sm' : 'tcpfit-tab-btn'
                  }`}
                >
                  <span
                    className="w-1.5 h-1.5 rounded-full shrink-0"
                    style={{ background: srv.online ? 'var(--m-teal)' : 'var(--m-danger)' }}
                  />
                  <RegionFlag code={srv.region_code} />
                  <span>{srv.name}</span>
                  <span className="text-[10px] opacity-75 font-mono">({srv.inbound_count} {tr('节点)', 'nodes)')}</span>
                </button>
              )
            })}
          </div>
        )}

        {/* Scrollable Body */}
        <div className="flex-1 min-h-0 overflow-y-auto pt-4 pr-0.5">
          {!activeNode ? (
            <div className="h-full flex flex-col items-center justify-center gap-2 text-center m-muted py-12">
              <Server className="w-8 h-8 opacity-40" />
              <div className="text-sm font-semibold">{tr('暂无可用代理服务器', 'No proxy servers available')}</div>
              <div className="text-xs">{tr('请先接入至少一台代理服务器后再配置节点狂暴加速。', 'Connect a proxy server before setting up node acceleration.')}</div>
            </div>
          ) : !activeNode.online ? (
            <div className="h-full flex flex-col items-center justify-center gap-2 text-center m-muted py-12">
              <WifiOff className="w-8 h-8 opacity-50" style={{ color: 'var(--m-danger)' }} />
              <div className="text-sm font-semibold">{tr('服务器「', 'Server “')}{activeNode.name}{tr('」当前离线', '” is offline')}</div>
              <div className="text-xs">{tr('请确认该服务器 Agent 在线后，再安装或管理 TCP Brutal 节点加速。', 'Make sure the server Agent is online before installing or managing TCP Brutal.')}</div>
            </div>
          ) : (
            <BrutalWorkbenchPanel
              key={activeNode.id}
              node={activeNode}
              notify={notify}
              onUpdated={onUpdated}
            />
          )}
        </div>
      </div>
    </div>
  )
}
