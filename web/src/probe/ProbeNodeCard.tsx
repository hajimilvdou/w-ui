import React from 'react'
import { Activity, Cpu, HardDrive, Maximize2, MemoryStick, Wifi } from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { formatBytes, formatSpeed } from '@shared/format'
import { LatencyBars, SegBar, SkinMeterBar } from '@shared/StatusBlocks'
import { ProbeMessages } from './i18n'
import { calcModeLabel, carrierStats, latencyColor } from './probeHelpers'
import { ProbeLang, ProbeNode } from './types'

export interface NodeGridCardProps {
  node: ProbeNode
  isWide: boolean
  billingVisible: boolean
  showTraffic: boolean
  showExpire: boolean
  showCarriers: boolean
  showSpecs: boolean
  showIpFlags: boolean
  showRemaining: boolean
  lang: ProbeLang
  msg: ProbeMessages
  onSelectNode: (id: number) => void
}

export const ProbeNodeCard: React.FC<NodeGridCardProps> = React.memo(
  ({
    node: n,
    isWide,
    billingVisible,
    showTraffic,
    showExpire,
    showCarriers,
    showSpecs,
    showIpFlags,
    showRemaining,
    lang,
    msg,
    onSelectNode,
  }) => {
  const ramPct = n.mem_total > 0 ? (n.mem_used / n.mem_total) * 100 : 0
  const diskPct = n.disk_total > 0 ? (n.disk_used / n.disk_total) * 100 : 0
  const loadPct = Math.min(100, (n.load_1 / Math.max(1, n.cpu_cores)) * 100)
  const quotaRem = n.monthly_quota_bytes > 0 ? Math.max(0, n.monthly_quota_bytes - n.monthly_used_bytes) : 0
  const quotaRemainPct = n.monthly_quota_bytes > 0 ? (quotaRem / n.monthly_quota_bytes) * 100 : 100
  const isPermanent = n.billing?.cycle === 'onetime' || n.expire_date === '永久'
  const resetDayText =
    lang === 'en'
      ? `${msg.resetDayPrefix} ${n.traffic_reset_day || 1}${msg.resetDaySuffix ? ` ${msg.resetDaySuffix}` : ''}`
      : `${msg.resetDayPrefix}${n.traffic_reset_day || 1}${msg.resetDaySuffix}`

  return (
    <article
      data-node-card={n.id}
      className={`p-card flex flex-col justify-between space-y-3 ${isWide ? 'p-5' : 'p-4'}`}
    >
      <div className="space-y-3">
        <div>
          <div className="flex items-center justify-between gap-2">
            <button
              type="button"
              onClick={() => onSelectNode(n.id)}
              className="font-bold text-sm flex items-center gap-1.5 truncate bg-transparent border-0 p-0 cursor-pointer hover:opacity-80 text-left"
              style={{ color: 'var(--p-text)' }}
            >
              <RegionFlag code={n.region_code} />
              <span className="truncate">{n.alias}</span>
            </button>
            <div className="flex items-center gap-2 shrink-0">
              <button
                type="button"
                data-open-detail={n.id}
                onClick={() => onSelectNode(n.id)}
                className="p-btn px-2 py-0.5 text-[11px] inline-flex items-center gap-1 cursor-pointer"
              >
                <Maximize2 size={11} />
                <span>{msg.detail}</span>
              </button>
              <span
                className="w-2.5 h-2.5 rounded-full shrink-0"
                style={{ backgroundColor: n.online ? 'var(--p-ok)' : 'var(--p-danger)' }}
                title={n.online ? msg.online : msg.offline}
              />
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-1 mt-1.5">
            <span className="px-1.5 py-0.5 rounded p-subtle" style={{ color: 'var(--p-muted)' }}>
              {n.group_name || 'Default'}
            </span>
            {showIpFlags && n.has_ipv4 && (
              <span
                className="px-1.5 py-0.5 rounded font-mono font-semibold p-subtle"
                style={{ color: 'var(--p-ok)' }}
              >
                V4
              </span>
            )}
            {showIpFlags && n.has_ipv6 && (
              <span
                className="px-1.5 py-0.5 rounded font-mono font-semibold p-subtle"
                style={{ color: 'var(--p-info)' }}
              >
                V6
              </span>
            )}
            {typeof n.uptime_24h_pct === 'number' && (
              <span
                data-card-sla-24h={n.uptime_24h_pct.toFixed(1)}
                className="px-1.5 py-0.5 rounded font-mono font-semibold p-subtle"
                style={{
                  color:
                    n.uptime_24h_pct >= 99
                      ? 'var(--p-ok)'
                      : n.uptime_24h_pct >= 95
                        ? 'var(--p-warn)'
                        : 'var(--p-danger)',
                }}
                title={`${msg.sla24h}: ${n.uptime_24h_pct.toFixed(2)}%`}
              >
                SLA {n.uptime_24h_pct.toFixed(1)}%
              </span>
            )}
            {showSpecs && n.os && (
              <span className="px-1.5 py-0.5 rounded p-subtle truncate max-w-[125px]" style={{ color: 'var(--p-muted)' }}>
                {n.os.split(' ').slice(0, 2).join(' ')}
              </span>
            )}
            {(n.tags || []).slice(0, 2).map((tag) => (
              <span
                key={tag}
                className="px-1.5 py-0.5 rounded font-medium p-subtle"
                style={{ color: 'var(--p-accent)' }}
              >
                {tag}
              </span>
            ))}
          </div>
        </div>

        {/* 2x2 Hardware Metrics with 8-Skin Micro-Blocks & Hover/Pin Tooltips */}
        <div className="grid grid-cols-2 gap-x-3.5 gap-y-2.5">
          <div className="space-y-1">
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>{msg.cpu}</span>
              <span className="font-mono font-semibold">{n.cpu_percent.toFixed(2)}%</span>
            </div>
            <div style={{ color: 'var(--p-muted)' }}>
              {showSpecs && n.cpu_cores > 0 ? `${n.cpu_cores} ${msg.cores}` : `${msg.load} ${n.load_1.toFixed(2)}`}
            </div>
            <SegBar
              pct={n.cpu_percent}
              color="var(--p-info)"
              count={isWide ? 20 : 16}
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
          <div className="space-y-1">
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>{msg.mem}</span>
              <span className="font-mono font-semibold">{ramPct.toFixed(2)}%</span>
            </div>
            <div className="truncate" style={{ color: 'var(--p-muted)' }}>
              {formatBytes(n.mem_used)} / {formatBytes(n.mem_total)}
            </div>
            <SegBar
              pct={ramPct}
              color="var(--p-violet)"
              count={isWide ? 20 : 16}
              label={msg.mem}
              valueText={`${ramPct.toFixed(2)}%`}
              detailText={`${formatBytes(n.mem_used)} / ${formatBytes(n.mem_total)}${
                n.swap_total ? ` · Swap ${formatBytes(n.swap_used || 0)}/${formatBytes(n.swap_total)}` : ''
              }`}
              lang={lang}
            />
          </div>
          <div className="space-y-1">
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>{msg.disk}</span>
              <span className="font-mono font-semibold">{diskPct.toFixed(1)}%</span>
            </div>
            <div className="truncate" style={{ color: 'var(--p-muted)' }}>
              {formatBytes(n.disk_used)} / {formatBytes(n.disk_total)}
            </div>
            <SegBar
              pct={diskPct}
              color="var(--p-hot)"
              count={isWide ? 20 : 16}
              label={msg.disk}
              valueText={`${diskPct.toFixed(1)}%`}
              detailText={`${formatBytes(n.disk_used)} / ${formatBytes(n.disk_total)}`}
              lang={lang}
            />
          </div>
          <div className="space-y-1">
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>{msg.load}</span>
              <span className="font-mono font-semibold">{n.load_1.toFixed(2)}</span>
            </div>
            <div className="truncate font-mono" style={{ color: 'var(--p-muted)' }}>
              {n.load_1.toFixed(2)} / {n.load_5.toFixed(2)} / {n.load_15.toFixed(2)}
            </div>
            <SegBar
              pct={loadPct}
              color="var(--p-accent)"
              count={isWide ? 20 : 16}
              label={msg.sysLoad}
              valueText={`${n.load_1.toFixed(2)} / ${n.load_5.toFixed(2)} / ${n.load_15.toFixed(2)}`}
              detailText={`${n.cpu_cores || 1} ${msg.cores} (${loadPct.toFixed(1)}%)`}
              lang={lang}
            />
          </div>
        </div>

        {/* Compact Extended Telemetry Row (Sockets / Procs / Disk IO / Swap) */}
        <div
          className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 px-2.5 py-1.5 rounded-lg p-subtle font-mono text-[10.5px]"
          style={{ color: 'var(--p-muted)' }}
        >
          <span>
            TCP <strong style={{ color: 'var(--p-text)' }}>{n.tcp_conns ?? 0}</strong> · UDP{' '}
            <strong style={{ color: 'var(--p-text)' }}>{n.udp_conns ?? 0}</strong>
          </span>
          <span>
            {msg.procs} <strong style={{ color: 'var(--p-text)' }}>{n.processes ?? 0}</strong>
          </span>
          {((n.disk_read_bps || 0) > 0 || (n.disk_write_bps || 0) > 0) && (
            <span>IO {formatSpeed((n.disk_read_bps || 0) + (n.disk_write_bps || 0))}</span>
          )}
          {n.gpu_name && <span style={{ color: 'var(--p-accent)' }}>GPU {(n.gpu_util_pct || 0).toFixed(0)}%</span>}
        </div>

        {/* Live Up/Down & Out/In */}
        <div className="pt-2 border-t grid grid-cols-2 gap-2" style={{ borderColor: 'var(--p-border)' }}>
          <div>
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>↑ {msg.up}</span>
              <span className="font-mono font-semibold" style={{ color: 'var(--p-warn)' }}>
                {formatSpeed(n.net_up_bps)}
              </span>
            </div>
            <div className="flex justify-between mt-1">
              <span style={{ color: 'var(--p-muted)' }}>{msg.out}</span>
              <span className="font-mono">{showTraffic ? formatBytes(n.net_out_total) : '—'}</span>
            </div>
          </div>
          <div>
            <div className="flex justify-between">
              <span style={{ color: 'var(--p-muted)' }}>↓ {msg.down}</span>
              <span className="font-mono font-semibold" style={{ color: 'var(--p-ok)' }}>
                {formatSpeed(n.net_down_bps)}
              </span>
            </div>
            <div className="flex justify-between mt-1">
              <span style={{ color: 'var(--p-muted)' }}>{msg.in}</span>
              <span className="font-mono">{showTraffic ? formatBytes(n.net_in_total) : '—'}</span>
            </div>
          </div>
        </div>

        {/* Remaining Traffic Quota */}
        {showTraffic && (
          <div className="space-y-1" data-node-traffic-bar="true">
            <div className="flex justify-between gap-1">
              <span style={{ color: 'var(--p-muted)' }}>
                {msg.remainTraffic}{' '}
                <strong className="font-mono" style={{ color: 'var(--p-text)' }}>
                  {n.monthly_quota_bytes > 0 ? formatBytes(quotaRem) : '∞'}
                </strong>
              </span>
              <span className="font-mono" style={{ color: 'var(--p-muted)' }}>
                {formatBytes(n.monthly_used_bytes)} / {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '∞'}
              </span>
            </div>
            <SegBar
              pct={quotaRemainPct}
              color="var(--p-ok)"
              count={isWide ? 28 : 24}
              label={msg.monthlyRemainTraffic}
              valueText={
                n.monthly_quota_bytes > 0
                  ? `${formatBytes(quotaRem)} (${quotaRemainPct.toFixed(1)}%)`
                  : msg.unlimited
              }
              detailText={`${calcModeLabel(n.traffic_calc_mode, msg)} · ${resetDayText} · ↑ ${formatBytes(n.monthly_tx_bytes || 0)} · ↓ ${formatBytes(n.monthly_rx_bytes || 0)}`}
              remainingMode
              lang={lang}
            />
          </div>
        )}

        {/* Multi-Carrier Latency Matrix */}
        {showCarriers && n.carriers && n.carriers.length > 0 && (
          <div
            data-node-carriers="true"
            className={`pt-2 border-t ${isWide ? 'grid grid-cols-2 gap-x-4 gap-y-2' : 'space-y-2'}`}
            style={{ borderColor: 'var(--p-border)' }}
          >
            {n.carriers.map((c, index) => {
              const msCol = latencyColor(c.latest_ms)
              const lossCol = c.loss_rate >= 10 ? 'var(--p-danger)' : c.loss_rate > 0 ? 'var(--p-warn)' : 'var(--p-ok)'
              return (
                <div key={c.target_id ?? index} className="space-y-1">
                  <div className="flex items-center justify-between font-mono">
                    <span className="font-sans" style={{ color: 'var(--p-muted)' }}>
                      {c.name}
                    </span>
                    <span style={{ color: msCol }}>{c.latest_ms === null ? '—' : `${c.latest_ms.toFixed(0)} ms`}</span>
                    <span style={{ color: lossCol }}>{c.loss_rate.toFixed(1)}%</span>
                  </div>
                  <LatencyBars
                    name={c.name}
                    history={c.history_ms || []}
                    historyTs={c.history_ts}
                    intervalSec={c.interval_sec}
                    lossRate={c.loss_rate}
                    lang={lang}
                  />
                </div>
              )
            })}
          </div>
        )}
      </div>

      {/* Card Footer */}
      <div className="pt-2.5 border-t space-y-1.5" style={{ borderColor: 'var(--p-border)' }}>
        <div className="flex items-center justify-between">
          <span className="flex items-center gap-1" style={{ color: 'var(--p-muted)' }}>
            <Activity size={12} /> {msg.uptime}{' '}
            <strong className="font-mono" style={{ color: 'var(--p-info)' }}>
              {n.uptime_days} {msg.days}
            </strong>
          </span>
          {showExpire && (
            <span data-node-expire="true" style={{ color: 'var(--p-muted)' }}>
              {msg.expire}{' '}
              <strong className="font-mono" style={{ color: 'var(--p-warn)' }}>
                {isPermanent
                  ? msg.permanent
                  : n.expire_days !== undefined
                    ? `${n.expire_days} ${msg.days}`
                    : '—'}
              </strong>
            </span>
          )}
        </div>
        <div className="flex items-center justify-between gap-1.5 flex-wrap">
          <div className="flex items-center gap-1.5 flex-wrap">
            <span className="px-1.5 py-0.5 rounded p-subtle" style={{ color: 'var(--p-muted)' }}>
              {n.group_name || 'Default'}
            </span>
            {billingVisible && n.billing && (
              <span className="px-1.5 py-0.5 rounded font-mono font-semibold p-subtle" style={{ color: 'var(--p-ok)' }}>
                {n.billing.display_label}
                {n.billing.auto_renew ? ` · ${msg.autoRenew}` : ''}
              </span>
            )}
            {billingVisible && showRemaining && n.billing?.remaining_label && (
              <span
                data-node-remaining-val="true"
                className="px-1.5 py-0.5 rounded font-mono p-subtle"
                style={{ color: 'var(--p-info)' }}
              >
                {msg.remainingValShort} {n.billing.remaining_label}
              </span>
            )}
          </div>
          <span className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
            {msg.hoverPinHint}
          </span>
        </div>
      </div>
    </article>
  )
})

/* ==================== FULL-PAGE SERVER DETAIL VIEW ("节点详情大页") ==================== */
