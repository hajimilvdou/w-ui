import React, { useMemo, useState } from 'react'
import { Activity, ArrowDownUp, ArrowLeft, Check, Cpu, HardDrive, Link2, MemoryStick, Wifi } from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { copyToClipboard, formatBytes, formatSpeed } from '@shared/format'
import { LatencyBars, SegBar, SkinMeterBar } from '@shared/StatusBlocks'
import { HistoryCharts } from './HistoryCharts'
import { ProbeMessages } from './i18n'
import { calcModeLabel, carrierStats, latencyColor } from './probeHelpers'
import { ProbeLang, ProbeNode } from './types'

export interface NodeDetailViewProps {
  node: ProbeNode
  allNodes: ProbeNode[]
  billingVisible: boolean
  showTraffic: boolean
  showExpire: boolean
  showCarriers: boolean
  showSpecs: boolean
  showIpFlags: boolean
  showRemaining: boolean
  lang: ProbeLang
  msg: ProbeMessages
  onUnauthorized?: () => void
  onBack: () => void
  onSelectNode: (id: number) => void
}

export const ProbeDetailView: React.FC<NodeDetailViewProps> = ({
  node: n,
  allNodes,
  billingVisible,
  showTraffic,
  showExpire,
  showCarriers,
  showSpecs,
  showIpFlags,
  showRemaining,
  lang,
  msg,
  onUnauthorized,
  onBack,
  onSelectNode,
}) => {
  const [copiedLink, setCopiedLink] = useState(false)

  const handleCopyNodeLink = async () => {
    const shareUrl = `${window.location.origin}${window.location.pathname}#node-${n.id}`
    const ok = await copyToClipboard(shareUrl)
    if (ok) {
      setCopiedLink(true)
      window.setTimeout(() => setCopiedLink(false), 1800)
    }
  }

  const ramPct = n.mem_total > 0 ? (n.mem_used / n.mem_total) * 100 : 0
  const swapPct = n.swap_total && n.swap_total > 0 ? ((n.swap_used || 0) / n.swap_total) * 100 : 0
  const diskPct = n.disk_total > 0 ? (n.disk_used / n.disk_total) * 100 : 0
  const loadPct = Math.min(100, (n.load_1 / Math.max(1, n.cpu_cores)) * 100)
  const quotaRem = n.monthly_quota_bytes > 0 ? Math.max(0, n.monthly_quota_bytes - n.monthly_used_bytes) : 0
  const quotaRemainPct = n.monthly_quota_bytes > 0 ? (quotaRem / n.monthly_quota_bytes) * 100 : 100
  const isPermanent = n.billing?.cycle === 'onetime' || n.expire_date === '永久'
  const resetDayText =
    lang === 'en'
      ? `${msg.resetDayPrefix} ${n.traffic_reset_day || 1}${msg.resetDaySuffix ? ` ${msg.resetDaySuffix}` : ''}`
      : `${msg.resetDayPrefix}${n.traffic_reset_day || 1}${msg.resetDaySuffix}`

  const carrierSummary = useMemo(() => {
    const list = n.carriers || []
    const valid = list.filter((c) => c.latest_ms !== null)
    const avgLatest = valid.length > 0 ? valid.reduce((acc, c) => acc + (c.latest_ms || 0), 0) / valid.length : null
    const best = valid.length > 0 ? valid.reduce((a, b) => ((a.latest_ms || 9999) <= (b.latest_ms || 9999) ? a : b)) : null
    const avgLoss = list.length > 0 ? list.reduce((acc, c) => acc + c.loss_rate, 0) / list.length : 0
    const interval = list[0]?.interval_sec || 30
    return { count: list.length, avgLatest, best, avgLoss, interval }
  }, [n.carriers])

  return (
    <div className="space-y-4" data-node-detail-page={n.id}>
      {/* Top Breadcrumb + Quick Node Switcher */}
      <div className="p-card px-4 py-3 flex flex-wrap items-center justify-between gap-3 text-xs">
        <div className="flex items-center gap-3 min-w-0">
          <button
            type="button"
            data-detail-back="true"
            onClick={onBack}
            className="p-btn px-3 py-1.5 inline-flex items-center gap-1.5 font-medium cursor-pointer shrink-0"
          >
            <ArrowLeft size={14} />
            <span>{msg.backAll}</span>
          </button>
          <div className="flex items-center gap-2 min-w-0">
            <RegionFlag code={n.region_code} />
            <span className="text-base font-bold truncate">{n.alias}</span>
            <span
              className="px-2 py-0.5 rounded-full text-[11px] font-semibold shrink-0"
              style={{
                backgroundColor: `color-mix(in srgb, ${n.online ? 'var(--p-ok)' : 'var(--p-danger)'} 16%, transparent)`,
                color: n.online ? 'var(--p-ok)' : 'var(--p-danger)',
              }}
            >
              {n.online ? msg.onlineRunning : msg.offlineState}
            </span>
            {typeof n.uptime_24h_pct === 'number' && (
              <span
                data-detail-sla-24h={n.uptime_24h_pct.toFixed(2)}
                className="px-2 py-0.5 rounded-full text-[11px] font-mono font-semibold shrink-0 p-subtle"
                style={{
                  color:
                    n.uptime_24h_pct >= 99
                      ? 'var(--p-ok)'
                      : n.uptime_24h_pct >= 95
                        ? 'var(--p-warn)'
                        : 'var(--p-danger)',
                }}
              >
                {msg.sla24h} {n.uptime_24h_pct.toFixed(2)}%
              </span>
            )}
            <button
              type="button"
              data-copy-node-link="true"
              onClick={handleCopyNodeLink}
              className="p-btn px-2.5 py-1 text-[11px] inline-flex items-center gap-1 cursor-pointer shrink-0 font-medium"
              title={msg.copyLink}
            >
              {copiedLink ? <Check size={12} style={{ color: 'var(--p-ok)' }} /> : <Link2 size={12} />}
              <span>{copiedLink ? msg.linkCopied : msg.copyLink}</span>
            </button>
          </div>
        </div>

        {/* Quick Node Switcher Pills */}
        {allNodes.length > 1 && (
          <div className="flex items-center gap-1.5 flex-wrap">
            {allNodes.map((item) => {
              const active = item.id === n.id
              return (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => onSelectNode(item.id)}
                  className={`px-2.5 py-1 p-pill cursor-pointer font-medium inline-flex items-center gap-1.5 ${
                    active ? 'p-pill-active' : 'p-subtle'
                  }`}
                >
                  <RegionFlag code={item.region_code} />
                  <span>{item.alias}</span>
                </button>
              )
            })}
          </div>
        )}
      </div>

      {/* System & Hardware Specifications Strip */}
      {showSpecs && (
        <section className="p-card p-4 sm:p-5 text-xs space-y-3" data-hw-spec-panel="true">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-sm font-bold">{msg.hwSpecs}</span>
            <div className="flex flex-wrap items-center gap-1.5">
              {n.virtualization && (
                <span className="px-2 py-0.5 rounded font-mono p-subtle" style={{ color: 'var(--p-accent)' }}>
                  {n.virtualization}
                </span>
              )}
              {(n.tags || []).map((t) => (
                <span key={t} className="px-2 py-0.5 rounded font-medium p-subtle" style={{ color: 'var(--p-info)' }}>
                  {t}
                </span>
              ))}
            </div>
          </div>

          <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5">
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.osLabel}
              </div>
              <div className="font-semibold truncate" title={n.os || 'Linux'}>
                {n.os || 'Linux'}
              </div>
            </div>
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.cpuModelLabel}
              </div>
              <div className="font-semibold truncate" title={n.cpu_model || `${n.cpu_cores} ${msg.cores}`}>
                {n.cpu_model || `${n.cpu_cores || 1} vCPU`}
              </div>
            </div>
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.kernelLabel} / {msg.archLabel}
              </div>
              <div className="font-mono font-semibold truncate">
                {n.kernel ? n.kernel.split('-')[0] : '—'} · {n.arch || 'amd64'}
              </div>
            </div>
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.swap}
              </div>
              <div className="font-mono font-semibold truncate">
                {n.swap_total ? `${formatBytes(n.swap_used || 0)} / ${formatBytes(n.swap_total)} (${swapPct.toFixed(0)}%)` : '—'}
              </div>
            </div>
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.diskIO}
              </div>
              <div className="font-mono font-semibold truncate">
                R {formatSpeed(n.disk_read_bps || 0)} / W {formatSpeed(n.disk_write_bps || 0)}
              </div>
            </div>
            <div className="p-2.5 rounded-xl p-subtle space-y-0.5">
              <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                {msg.conns} / {msg.procs}
              </div>
              <div className="font-mono font-semibold truncate">
                T:{n.tcp_conns ?? 0} U:{n.udp_conns ?? 0} · P:{n.processes ?? 0}
              </div>
            </div>
          </div>

          {n.gpu_name && (
            <div className="p-3 rounded-xl p-subtle flex flex-wrap items-center justify-between gap-3 font-mono text-[11.5px]">
              <span className="font-sans font-semibold" style={{ color: 'var(--p-accent)' }}>
                {msg.gpuLabel}: {n.gpu_name}
              </span>
              <div className="flex flex-wrap items-center gap-4">
                <span>Util {(n.gpu_util_pct || 0).toFixed(1)}%</span>
                <span>
                  VRAM {formatBytes(n.gpu_mem_used || 0)} / {formatBytes(n.gpu_mem_total || 0)}
                </span>
                <span>{(n.gpu_temp_c || 0).toFixed(0)}°C</span>
              </div>
            </div>
          )}
        </section>
      )}

      {/* Node Metadata & Real-Time Hardware Blocks */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 text-xs">
        <div className="lg:col-span-5 p-card p-5 flex flex-col justify-between gap-3">
          <div className="space-y-3">
            <div className="flex items-center justify-between">
              <span className="text-sm font-bold">{msg.nodeOverview}</span>
              <div className="flex items-center gap-1.5">
                <span className="px-2 py-0.5 rounded p-subtle" style={{ color: 'var(--p-muted)' }}>
                  {n.group_name || 'Default'}
                </span>
                {showIpFlags && n.has_ipv4 && (
                  <span className="px-2 py-0.5 rounded font-mono font-semibold p-subtle" style={{ color: 'var(--p-ok)' }}>
                    IPv4
                  </span>
                )}
                {showIpFlags && n.has_ipv6 && (
                  <span className="px-2 py-0.5 rounded font-mono font-semibold p-subtle" style={{ color: 'var(--p-info)' }}>
                    IPv6
                  </span>
                )}
              </div>
            </div>

            <div className="grid grid-cols-2 gap-3 pt-1">
              <div className="p-3 rounded-xl p-subtle space-y-1">
                <div style={{ color: 'var(--p-muted)' }}>{msg.uptimeLong}</div>
                <div className="p-kpi-num text-xl font-bold font-mono" style={{ color: 'var(--p-info)' }}>
                  {n.uptime_days} {msg.days}
                </div>
              </div>
              <div className="p-3 rounded-xl p-subtle space-y-1">
                <div style={{ color: 'var(--p-muted)' }}>{msg.expireRemain}</div>
                <div className="p-kpi-num text-xl font-bold font-mono" style={{ color: 'var(--p-warn)' }}>
                  {!showExpire
                    ? '—'
                    : isPermanent
                      ? msg.permanent
                      : n.expire_days !== undefined
                        ? `${n.expire_days} ${msg.days}`
                        : '—'}
                </div>
              </div>
              <div className="p-3 rounded-xl p-subtle space-y-1">
                <div style={{ color: 'var(--p-muted)' }}>
                  {msg.up} · {msg.out}
                </div>
                <div className="font-mono font-bold text-sm" style={{ color: 'var(--p-warn)' }}>
                  ↑ {formatSpeed(n.net_up_bps)}
                </div>
                <div className="font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                  {msg.out} {showTraffic ? formatBytes(n.net_out_total) : '—'}
                </div>
              </div>
              <div className="p-3 rounded-xl p-subtle space-y-1">
                <div style={{ color: 'var(--p-muted)' }}>
                  {msg.down} · {msg.in}
                </div>
                <div className="font-mono font-bold text-sm" style={{ color: 'var(--p-ok)' }}>
                  ↓ {formatSpeed(n.net_down_bps)}
                </div>
                <div className="font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                  {msg.in} {showTraffic ? formatBytes(n.net_in_total) : '—'}
                </div>
              </div>
            </div>
          </div>

          <div className="p-3.5 rounded-xl p-subtle space-y-2">
            {showCarriers && (
              <>
                <div className="flex items-center justify-between">
                  <span className="font-semibold">{msg.carrierSummary}</span>
                  <span className="font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                    {carrierSummary.count} · {carrierSummary.interval}s
                  </span>
                </div>
                <div className="grid grid-cols-3 gap-2 pt-0.5">
                  <div>
                    <div className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
                      {msg.avgLatency}
                    </div>
                    <div className="font-mono font-bold text-sm mt-0.5" style={{ color: latencyColor(carrierSummary.avgLatest) }}>
                      {carrierSummary.avgLatest !== null ? `${carrierSummary.avgLatest.toFixed(0)} ms` : '—'}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
                      {msg.bestLine}
                    </div>
                    <div className="font-semibold text-[12px] truncate mt-0.5" style={{ color: 'var(--p-ok)' }}>
                      {carrierSummary.best ? `${carrierSummary.best.name}` : '—'}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
                      {msg.avgLoss}
                    </div>
                    <div
                      className="font-mono font-bold text-sm mt-0.5"
                      style={{ color: carrierSummary.avgLoss > 0 ? 'var(--p-warn)' : 'var(--p-ok)' }}
                    >
                      {carrierSummary.avgLoss.toFixed(1)}%
                    </div>
                  </div>
                </div>
              </>
            )}
            {billingVisible && n.billing && (
              <div className={`space-y-1.5 ${showCarriers ? 'pt-2 border-t' : ''}`} style={{ borderColor: 'var(--p-border)' }}>
                <div className="flex items-center justify-between gap-2">
                  <span style={{ color: 'var(--p-muted)' }}>{msg.billingPlan}</span>
                  <span className="font-mono font-semibold" style={{ color: 'var(--p-ok)' }}>
                    {n.billing.display_label}
                    {n.billing.auto_renew ? ` · ${msg.autoRenew}` : ''}
                  </span>
                </div>
                {showRemaining && n.billing.remaining_label && (
                  <div className="flex items-center justify-between gap-2">
                    <span style={{ color: 'var(--p-muted)' }}>{msg.remainingValLabel}</span>
                    <span className="font-mono font-semibold" style={{ color: 'var(--p-info)' }}>
                      {n.billing.remaining_label}
                    </span>
                  </div>
                )}
                {showExpire && (n.billing.expire_date || n.expire_date) && (
                  <div className="flex items-center justify-between gap-2">
                    <span style={{ color: 'var(--p-muted)' }}>{msg.expire}</span>
                    <span className="font-mono" style={{ color: 'var(--p-warn)' }}>
                      {n.billing.expire_date || n.expire_date}
                      {n.billing.expire_days !== undefined ? ` (${n.billing.expire_days} ${msg.days})` : ''}
                    </span>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>

        {/* Large-Format Hardware Status Blocks */}
        <div className="lg:col-span-7 p-card p-5 space-y-4">
          <div className="flex items-center justify-between">
            <span className="text-sm font-bold">{msg.hwTelemetry}</span>
            <span className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
              {msg.hoverPinHintLong}
            </span>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div className="p-3.5 rounded-xl p-subtle space-y-2">
              <div className="flex items-center justify-between">
                <span className="inline-flex items-center gap-1.5 font-semibold">
                  <Cpu size={14} style={{ color: 'var(--p-info)' }} />
                  {msg.cpu}
                </span>
                <span className="font-mono font-bold text-sm">{n.cpu_percent.toFixed(2)}%</span>
              </div>
              <div className="text-[11px]" style={{ color: 'var(--p-muted)' }}>
                {showSpecs && n.cpu_cores > 0
                  ? `${n.cpu_cores} ${msg.cores} · ${msg.load} ${n.load_1.toFixed(2)}`
                  : `${msg.load} ${n.load_1.toFixed(2)}`}
              </div>
              <SegBar
                pct={n.cpu_percent}
                color="var(--p-info)"
                count={20}
                size="lg"
                label={msg.cpu}
                valueText={`${n.cpu_percent.toFixed(2)}%`}
                detailText={
                  showSpecs && n.cpu_cores > 0
                    ? `${n.cpu_cores} ${msg.cores} · ${msg.load} ${n.load_1.toFixed(2)}`
                    : `${msg.load} ${n.load_1.toFixed(2)}`
                }
                lang={lang}
              />
            </div>

            <div className="p-3.5 rounded-xl p-subtle space-y-2">
              <div className="flex items-center justify-between">
                <span className="inline-flex items-center gap-1.5 font-semibold">
                  <MemoryStick size={14} style={{ color: 'var(--p-violet)' }} />
                  {msg.mem}
                </span>
                <span className="font-mono font-bold text-sm">{ramPct.toFixed(2)}%</span>
              </div>
              <div className="text-[11px] font-mono" style={{ color: 'var(--p-muted)' }}>
                {formatBytes(n.mem_used)} / {formatBytes(n.mem_total)}
              </div>
              <SegBar
                pct={ramPct}
                color="var(--p-violet)"
                count={20}
                size="lg"
                label={msg.mem}
                valueText={`${ramPct.toFixed(2)}%`}
                detailText={`${formatBytes(n.mem_used)} / ${formatBytes(n.mem_total)}`}
                lang={lang}
              />
            </div>

            <div className="p-3.5 rounded-xl p-subtle space-y-2">
              <div className="flex items-center justify-between">
                <span className="inline-flex items-center gap-1.5 font-semibold">
                  <HardDrive size={14} style={{ color: 'var(--p-hot)' }} />
                  {msg.disk}
                </span>
                <span className="font-mono font-bold text-sm">{diskPct.toFixed(1)}%</span>
              </div>
              <div className="text-[11px] font-mono" style={{ color: 'var(--p-muted)' }}>
                {formatBytes(n.disk_used)} / {formatBytes(n.disk_total)}
                {n.disk_util_pct ? ` · Util ${n.disk_util_pct.toFixed(0)}%` : ''}
              </div>
              <SegBar
                pct={diskPct}
                color="var(--p-hot)"
                count={20}
                size="lg"
                label={msg.disk}
                valueText={`${diskPct.toFixed(1)}%`}
                detailText={`${formatBytes(n.disk_used)} / ${formatBytes(n.disk_total)} · IOPS R:${(n.disk_read_iops || 0).toFixed(0)} W:${(n.disk_write_iops || 0).toFixed(0)}`}
                lang={lang}
              />
            </div>

            <div className="p-3.5 rounded-xl p-subtle space-y-2">
              <div className="flex items-center justify-between">
                <span className="inline-flex items-center gap-1.5 font-semibold">
                  <Activity size={14} style={{ color: 'var(--p-accent)' }} />
                  {msg.sysLoad}
                </span>
                <span className="font-mono font-bold text-sm">{n.load_1.toFixed(2)}</span>
              </div>
              <div className="text-[11px] font-mono" style={{ color: 'var(--p-muted)' }}>
                1m {n.load_1.toFixed(2)} · 5m {n.load_5.toFixed(2)} · 15m {n.load_15.toFixed(2)}
              </div>
              <SegBar
                pct={loadPct}
                color="var(--p-accent)"
                count={20}
                size="lg"
                label={msg.sysLoad}
                valueText={`${n.load_1.toFixed(2)} / ${n.load_5.toFixed(2)} / ${n.load_15.toFixed(2)}`}
                detailText={`${n.cpu_cores || 1} ${msg.cores} (${loadPct.toFixed(1)}%)`}
                lang={lang}
              />
            </div>
          </div>

          {/* Full-Width Remaining Quota Bar */}
          {showTraffic && (
            <div className="p-3.5 rounded-xl p-subtle space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-semibold flex items-center flex-wrap gap-1.5">
                  <span>{msg.monthlyRemainTraffic}</span>
                  <strong className="font-mono" style={{ color: 'var(--p-ok)' }}>
                    {n.monthly_quota_bytes > 0 ? formatBytes(quotaRem) : msg.unlimited}
                  </strong>
                  <span className="text-[10.5px] font-normal px-1.5 py-0.5 rounded border" style={{ borderColor: 'var(--p-border)', color: 'var(--p-muted)' }}>
                    {calcModeLabel(n.traffic_calc_mode, msg)}
                  </span>
                  <span className="text-[10.5px] font-normal px-1.5 py-0.5 rounded border" style={{ borderColor: 'var(--p-border)', color: 'var(--p-muted)' }}>
                    {resetDayText}
                  </span>
                </span>
                <span className="font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                  ↑ {formatBytes(n.monthly_tx_bytes || 0)} · ↓ {formatBytes(n.monthly_rx_bytes || 0)} ({formatBytes(n.monthly_used_bytes)} /{' '}
                  {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '∞'})
                </span>
              </div>
              <SegBar
                pct={quotaRemainPct}
                color="var(--p-ok)"
                count={32}
                size="lg"
                label={msg.monthlyRemainTraffic}
                valueText={
                  n.monthly_quota_bytes > 0 ? `${formatBytes(quotaRem)} (${quotaRemainPct.toFixed(1)}%)` : msg.unlimited
                }
                detailText={`↑ ${formatBytes(n.monthly_tx_bytes || 0)} · ↓ ${formatBytes(n.monthly_rx_bytes || 0)}`}
                remainingMode
                lang={lang}
              />
            </div>
          )}
        </div>
      </div>

      {/* Historical Telemetry Charts (1h / 6h / 12h / 24h / 7d) */}
      <HistoryCharts nodeId={n.id} msg={msg} onUnauthorized={onUnauthorized} />

      {/* Full-Width Multi-Carrier Real-Time Latency Deep Matrix */}
      {showCarriers && n.carriers && n.carriers.length > 0 && (
        <section className="p-card p-5 space-y-4 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Wifi size={15} style={{ color: 'var(--p-ok)' }} />
              <span className="text-sm font-bold">{msg.carrierMatrixTitle}</span>
              <span className="px-2 py-0.5 rounded-full p-subtle text-[11px]" style={{ color: 'var(--p-muted)' }}>
                {msg.recentSamples}
              </span>
            </div>
            <div className="flex flex-wrap items-center gap-3 text-[11px]" style={{ color: 'var(--p-muted)' }}>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ backgroundColor: 'var(--p-ok)' }} />
                {msg.goodLat}
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ backgroundColor: 'var(--p-warn)' }} />
                {msg.warnLat}
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ backgroundColor: 'var(--p-hot)' }} />
                {msg.hotLat}
              </span>
              <span className="inline-flex items-center gap-1">
                <span className="w-2.5 h-2.5 rounded-sm inline-block" style={{ backgroundColor: 'var(--p-danger)' }} />
                {msg.lossLat}
              </span>
            </div>
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
            {n.carriers.map((c, index) => {
              const stats = carrierStats(c.history_ms || [])
              const msCol = latencyColor(c.latest_ms)
              const lossCol = c.loss_rate >= 10 ? 'var(--p-danger)' : c.loss_rate > 0 ? 'var(--p-warn)' : 'var(--p-ok)'
              return (
                <div key={c.target_id ?? index} className="p-4 rounded-xl p-subtle space-y-2.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <span className="font-bold text-[13px]">{c.name}</span>
                      <span className="font-mono font-bold text-sm" style={{ color: msCol }}>
                        {c.latest_ms === null ? msg.timeout : `${c.latest_ms.toFixed(1)} ms`}
                      </span>
                    </div>
                    <div className="flex items-center gap-3 font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                      <span>
                        {msg.min} {stats.min !== null ? `${stats.min.toFixed(0)}ms` : '—'}
                      </span>
                      <span>
                        {msg.avg} {stats.avg !== null ? `${stats.avg.toFixed(0)}ms` : '—'}
                      </span>
                      <span>
                        {msg.max} {stats.max !== null ? `${stats.max.toFixed(0)}ms` : '—'}
                      </span>
                      <span style={{ color: lossCol }}>
                        {msg.loss} {c.loss_rate.toFixed(1)}%
                      </span>
                    </div>
                  </div>
                  <LatencyBars
                    name={c.name}
                    history={c.history_ms || []}
                    historyTs={c.history_ts}
                    intervalSec={c.interval_sec}
                    lossRate={c.loss_rate}
                    size="lg"
                    lang={lang}
                  />
                </div>
              )
            })}
          </div>
        </section>
      )}
    </div>
  )
}
