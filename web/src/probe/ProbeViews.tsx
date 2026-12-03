import React, { useMemo, useState } from 'react'
import { Activity, ArrowDown, ArrowUp, ArrowUpDown, Maximize2 } from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { formatBytes, formatSpeed } from '@shared/format'
import { ProbeMessages } from './i18n'
import { ProbeNode } from './types'

/* ==================== RING GAUGE VIEW ("环形仪表盘视图") ==================== */

interface RadialGaugeProps {
  pct: number
  color: string
  label: string
  sublabel: string
}

const RadialGauge: React.FC<RadialGaugeProps> = ({ pct, color, label, sublabel }) => {
  const safePct = Number.isFinite(pct) ? pct : 0
  const clamped = Math.max(0, Math.min(100, safePct))
  const r = 27
  const circ = 2 * Math.PI * r
  const offset = circ * (1 - clamped / 100)

  return (
    <div className="flex flex-col items-center gap-1.5">
      <div className="relative w-[70px] h-[70px] flex items-center justify-center">
        <svg viewBox="0 0 68 68" className="w-full h-full -rotate-90">
          <circle cx="34" cy="34" r={r} fill="none" stroke="var(--p-empty)" strokeWidth="6" />
          <circle
            cx="34"
            cy="34"
            r={r}
            fill="none"
            stroke={color}
            strokeWidth="6"
            strokeLinecap="round"
            strokeDasharray={circ}
            strokeDashoffset={offset}
            style={{ transition: 'stroke-dashoffset 0.35s ease' }}
          />
        </svg>
        <div className="absolute inset-0 flex flex-col items-center justify-center leading-tight">
          <span className="font-mono font-bold text-[12px]">{clamped.toFixed(0)}%</span>
          <span className="text-[9.5px]" style={{ color: 'var(--p-muted)' }}>
            {label}
          </span>
        </div>
      </div>
      <div className="text-[10.5px] font-mono truncate max-w-[92px] text-center" style={{ color: 'var(--p-muted)' }}>
        {sublabel}
      </div>
    </div>
  )
}

interface ProbeViewProps {
  nodes: ProbeNode[]
  billingVisible: boolean
  showTraffic?: boolean
  showExpire?: boolean
  showRemaining?: boolean
  showSpecs?: boolean
  showIpFlags?: boolean
  msg: ProbeMessages
  onSelectNode: (id: number) => void
}

export const RingGaugeView: React.FC<ProbeViewProps> = ({
  nodes,
  billingVisible,
  showTraffic = true,
  showExpire = true,
  showRemaining = true,
  showSpecs = true,
  msg,
  onSelectNode,
}) => {
  return (
    <section className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4 gap-3.5 text-xs" data-probe-view="ring">
      {nodes.map((n) => {
        const ramPct = n.mem_total > 0 ? (n.mem_used / n.mem_total) * 100 : 0
        const diskPct = n.disk_total > 0 ? (n.disk_used / n.disk_total) * 100 : 0
        const quotaPct = n.monthly_quota_bytes > 0 ? Math.min(100, (n.monthly_used_bytes / n.monthly_quota_bytes) * 100) : 0
        const validCarriers = (n.carriers || []).filter((c) => c.latest_ms !== null)
        const avgMs =
          validCarriers.length > 0
            ? validCarriers.reduce((acc, c) => acc + (c.latest_ms || 0), 0) / validCarriers.length
            : null
        const isPermanent = n.billing?.cycle === 'onetime' || n.expire_date === '永久'

        return (
          <article key={n.id} data-node-card={n.id} className="p-card p-4 flex flex-col justify-between gap-3.5">
            {/* Header */}
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0">
                <button
                  type="button"
                  onClick={() => onSelectNode(n.id)}
                  className="font-bold text-sm flex items-center gap-1.5 truncate bg-transparent border-0 p-0 cursor-pointer hover:opacity-80 text-left"
                  style={{ color: 'var(--p-text)' }}
                >
                  <RegionFlag code={n.region_code} />
                  <span className="truncate">{n.alias}</span>
                </button>
                <div className="flex flex-wrap items-center gap-1 mt-1.5">
                  <span className="px-1.5 py-0.5 rounded p-subtle text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                    {n.group_name || 'Default'}
                  </span>
                  {showSpecs && n.os && (
                    <span className="px-1.5 py-0.5 rounded p-subtle text-[10.5px] truncate max-w-[115px]" style={{ color: 'var(--p-muted)' }}>
                      {n.os.split(' ').slice(0, 2).join(' ')}
                    </span>
                  )}
                  {(n.tags || []).slice(0, 2).map((tag) => (
                    <span key={tag} className="px-1.5 py-0.5 rounded p-subtle text-[10.5px] font-medium" style={{ color: 'var(--p-accent)' }}>
                      {tag}
                    </span>
                  ))}
                </div>
              </div>
              <div className="flex items-center gap-1.5 shrink-0">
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
                />
              </div>
            </div>

            {/* 3 Radial SVG Gauges */}
            <div className="grid grid-cols-3 gap-2 py-1.5 rounded-xl p-subtle px-2">
              <RadialGauge
                pct={n.cpu_percent}
                color="var(--p-info)"
                label={msg.cpu}
                sublabel={showSpecs && n.cpu_cores > 0 ? `${n.cpu_cores} ${msg.cores}` : `${msg.load} ${n.load_1.toFixed(2)}`}
              />
              <RadialGauge pct={ramPct} color="var(--p-violet)" label={msg.mem} sublabel={formatBytes(n.mem_used)} />
              <RadialGauge pct={diskPct} color="var(--p-hot)" label={msg.disk} sublabel={formatBytes(n.disk_used)} />
            </div>

            {/* Live Speed + Connections + Monthly Quota */}
            <div className="space-y-2">
              <div className="grid grid-cols-2 gap-2 font-mono text-[11.5px]">
                <div className="px-2.5 py-1.5 rounded-lg p-subtle flex items-center justify-between">
                  <span style={{ color: 'var(--p-muted)' }}>↑</span>
                  <span className="font-semibold" style={{ color: 'var(--p-warn)' }}>
                    {formatSpeed(n.net_up_bps)}
                  </span>
                </div>
                <div className="px-2.5 py-1.5 rounded-lg p-subtle flex items-center justify-between">
                  <span style={{ color: 'var(--p-muted)' }}>↓</span>
                  <span className="font-semibold" style={{ color: 'var(--p-ok)' }}>
                    {formatSpeed(n.net_down_bps)}
                  </span>
                </div>
              </div>

              <div className="flex items-center justify-between font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
                <span>
                  TCP {n.tcp_conns ?? 0} · UDP {n.udp_conns ?? 0}
                </span>
                <span>
                  {msg.load} {n.load_1.toFixed(2)}
                </span>
                <span>{avgMs !== null ? `${avgMs.toFixed(0)}ms` : '—'}</span>
              </div>

              {showTraffic && (
                <div className="space-y-1">
                  <div className="flex justify-between font-mono text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                    <span>{msg.monthlyTraffic}</span>
                    <span>
                      {formatBytes(n.monthly_used_bytes)} / {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '∞'}
                    </span>
                  </div>
                  <div className="h-1.5 rounded-full overflow-hidden" style={{ backgroundColor: 'var(--p-empty)' }}>
                    <div
                      className="h-full rounded-full"
                      style={{
                        width: `${n.monthly_quota_bytes > 0 ? quotaPct : 100}%`,
                        opacity: n.monthly_quota_bytes > 0 ? 1 : 0.35,
                        backgroundColor:
                          n.monthly_quota_bytes > 0
                            ? quotaPct >= 90
                              ? 'var(--p-danger)'
                              : quotaPct >= 75
                                ? 'var(--p-warn)'
                                : 'var(--p-ok)'
                            : 'var(--p-ok)',
                      }}
                    />
                  </div>
                </div>
              )}
            </div>

            {/* Footer */}
            <div className="pt-2 border-t flex items-center justify-between gap-1.5 text-[11px]" style={{ borderColor: 'var(--p-border)', color: 'var(--p-muted)' }}>
              <span className="inline-flex items-center gap-1 shrink-0">
                <Activity size={11} />
                {msg.uptime}{' '}
                <strong className="font-mono" style={{ color: 'var(--p-info)' }}>
                  {n.uptime_days}
                  {msg.days}
                </strong>
              </span>
              <div className="flex items-center gap-1.5 flex-wrap justify-end">
                {billingVisible && n.billing && (
                  <span className="px-1.5 py-0.5 rounded font-mono font-semibold p-subtle" style={{ color: 'var(--p-ok)' }}>
                    {n.billing.display_label}
                  </span>
                )}
                {billingVisible && showRemaining && n.billing?.remaining_label && (
                  <span className="px-1.5 py-0.5 rounded font-mono p-subtle" style={{ color: 'var(--p-info)' }}>
                    {msg.remainingValShort} {n.billing.remaining_label}
                  </span>
                )}
                {showExpire && (
                  <span>
                    {msg.expire}{' '}
                    <strong className="font-mono" style={{ color: 'var(--p-warn)' }}>
                      {isPermanent
                        ? msg.permanent
                        : n.expire_days !== undefined
                          ? `${n.expire_days}${msg.days}`
                          : '—'}
                    </strong>
                  </span>
                )}
              </div>
            </div>
          </article>
        )
      })}
    </section>
  )
}

/* ==================== COMPACT TABLE VIEW ("高密度紧凑表格视图") ==================== */

type TableSortCol = 'alias' | 'online' | 'cpu' | 'mem' | 'disk' | 'speed' | 'traffic' | 'load' | 'uptime'

export const CompactTableView: React.FC<ProbeViewProps> = ({
  nodes,
  billingVisible,
  showTraffic = true,
  showExpire = true,
  showRemaining = true,
  showSpecs = true,
  showIpFlags = true,
  msg,
  onSelectNode,
}) => {
  const [sortCol, setSortCol] = useState<TableSortCol | null>(null)
  const [sortAsc, setSortAsc] = useState(false)

  const toggleSort = (col: TableSortCol) => {
    if (sortCol === col) {
      setSortAsc((v) => !v)
    } else {
      setSortCol(col)
      setSortAsc(col === 'alias')
    }
  }

  const sorted = useMemo(() => {
    if (!sortCol) return nodes
    const list = [...nodes]
    list.sort((a, b) => {
      let d = 0
      switch (sortCol) {
        case 'alias':
          d = a.alias.localeCompare(b.alias)
          break
        case 'online':
          d = Number(a.online) - Number(b.online)
          break
        case 'cpu':
          d = a.cpu_percent - b.cpu_percent
          break
        case 'mem':
          d = (a.mem_total > 0 ? a.mem_used / a.mem_total : 0) - (b.mem_total > 0 ? b.mem_used / b.mem_total : 0)
          break
        case 'disk':
          d = (a.disk_total > 0 ? a.disk_used / a.disk_total : 0) - (b.disk_total > 0 ? b.disk_used / b.disk_total : 0)
          break
        case 'speed':
          d = a.net_up_bps + a.net_down_bps - (b.net_up_bps + b.net_down_bps)
          break
        case 'traffic':
          d = a.monthly_used_bytes - b.monthly_used_bytes
          break
        case 'load':
          d = a.load_1 - b.load_1
          break
        case 'uptime':
          d = a.uptime_days - b.uptime_days
          break
      }
      return sortAsc ? d : -d
    })
    return list
  }, [nodes, sortCol, sortAsc])

  const renderTh = (col: TableSortCol, label: string, alignRight = false) => {
    const active = sortCol === col
    return (
      <th
        onClick={() => toggleSort(col)}
        className={`px-3 py-2.5 font-semibold whitespace-nowrap cursor-pointer select-none hover:opacity-80 ${
          alignRight ? 'text-right' : 'text-left'
        }`}
        style={{ color: active ? 'var(--p-accent)' : 'var(--p-muted)' }}
      >
        <span className={`inline-flex items-center gap-1 ${alignRight ? 'justify-end' : ''}`}>
          <span>{label}</span>
          {active ? sortAsc ? <ArrowUp size={11} /> : <ArrowDown size={11} /> : <ArrowUpDown size={10} className="opacity-45" />}
        </span>
      </th>
    )
  }

  return (
    <section className="p-card overflow-hidden text-xs" data-probe-view="table">
      <div className="overflow-x-auto">
        <table className="w-full border-collapse min-w-[960px]">
          <thead>
            <tr className="border-b" style={{ borderColor: 'var(--p-border)', backgroundColor: 'var(--p-subtle)' }}>
              {renderTh('alias', msg.tableNode)}
              {renderTh('online', msg.tableStatus)}
              {showSpecs && (
                <th className="px-3 py-2.5 text-left font-semibold whitespace-nowrap" style={{ color: 'var(--p-muted)' }}>
                  {msg.tableSpec}
                </th>
              )}
              {renderTh('cpu', msg.cpu)}
              {renderTh('mem', msg.mem)}
              {renderTh('disk', msg.disk)}
              {renderTh('speed', msg.tableNet, true)}
              {renderTh('traffic', msg.tableTraffic, true)}
              {renderTh('load', msg.tableConnLoad, true)}
              {renderTh('uptime', msg.tableTime, true)}
            </tr>
          </thead>
          <tbody>
            {sorted.map((n) => {
              const ramPct = n.mem_total > 0 ? (n.mem_used / n.mem_total) * 100 : 0
              const diskPct = n.disk_total > 0 ? (n.disk_used / n.disk_total) * 100 : 0
              const quotaPct = n.monthly_quota_bytes > 0 ? Math.min(100, (n.monthly_used_bytes / n.monthly_quota_bytes) * 100) : 0
              const isPermanent = n.billing?.cycle === 'onetime' || n.expire_date === '永久'

              return (
                <tr
                  key={n.id}
                  data-table-row={n.id}
                  onClick={() => onSelectNode(n.id)}
                  className="border-b cursor-pointer transition-colors p-table-row"
                  style={{ borderColor: 'var(--p-border)' }}
                >
                  <td className="px-3 py-2.5">
                    <div className="flex items-center gap-2 min-w-[140px]">
                      <RegionFlag code={n.region_code} />
                      <div className="min-w-0">
                        <div className="font-bold truncate max-w-[160px]">{n.alias}</div>
                        <div className="flex items-center gap-1 mt-0.5 text-[10px]" style={{ color: 'var(--p-muted)' }}>
                          <span>{n.group_name || 'Default'}</span>
                          {showIpFlags && n.has_ipv4 && <span style={{ color: 'var(--p-ok)' }}>V4</span>}
                          {showIpFlags && n.has_ipv6 && <span style={{ color: 'var(--p-info)' }}>V6</span>}
                          {billingVisible && n.billing && <span style={{ color: 'var(--p-ok)' }}>{n.billing.display_label}</span>}
                          {billingVisible && showRemaining && n.billing?.remaining_label && (
                            <span style={{ color: 'var(--p-info)' }}>
                              {msg.remainingValShort} {n.billing.remaining_label}
                            </span>
                          )}
                        </div>
                      </div>
                    </div>
                  </td>

                  <td className="px-3 py-2.5 whitespace-nowrap">
                    <span
                      className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-[11px] font-semibold"
                      style={{
                        backgroundColor: `color-mix(in srgb, ${n.online ? 'var(--p-ok)' : 'var(--p-danger)'} 16%, transparent)`,
                        color: n.online ? 'var(--p-ok)' : 'var(--p-danger)',
                      }}
                    >
                      <span
                        className="w-1.5 h-1.5 rounded-full"
                        style={{ backgroundColor: n.online ? 'var(--p-ok)' : 'var(--p-danger)' }}
                      />
                      {n.online ? msg.online : msg.offline}
                    </span>
                  </td>

                  {showSpecs && (
                    <td className="px-3 py-2.5">
                      <div className="max-w-[155px] truncate text-[11px]">{n.os ? n.os.split(' ').slice(0, 2).join(' ') : '—'}</div>
                      <div className="font-mono text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                        {[
                          n.cpu_cores > 0 ? `${n.cpu_cores}C` : '',
                          n.arch || '',
                          n.virtualization || '',
                        ]
                          .filter(Boolean)
                          .join(' · ') || '—'}
                      </div>
                    </td>
                  )}

                  <td className="px-3 py-2.5 w-[108px]">
                    <div className="font-mono font-semibold text-[11.5px]">{n.cpu_percent.toFixed(1)}%</div>
                    <div className="h-1.5 rounded-full overflow-hidden mt-1" style={{ backgroundColor: 'var(--p-empty)' }}>
                      <div className="h-full rounded-full" style={{ width: `${Math.min(100, n.cpu_percent)}%`, backgroundColor: 'var(--p-info)' }} />
                    </div>
                  </td>

                  <td className="px-3 py-2.5 w-[124px]">
                    <div className="flex justify-between font-mono text-[11px]">
                      <span className="font-semibold">{ramPct.toFixed(1)}%</span>
                      <span style={{ color: 'var(--p-muted)' }}>{formatBytes(n.mem_total)}</span>
                    </div>
                    <div className="h-1.5 rounded-full overflow-hidden mt-1" style={{ backgroundColor: 'var(--p-empty)' }}>
                      <div className="h-full rounded-full" style={{ width: `${Math.min(100, ramPct)}%`, backgroundColor: 'var(--p-violet)' }} />
                    </div>
                  </td>

                  <td className="px-3 py-2.5 w-[112px]">
                    <div className="flex justify-between font-mono text-[11px]">
                      <span className="font-semibold">{diskPct.toFixed(1)}%</span>
                      <span style={{ color: 'var(--p-muted)' }}>{formatBytes(n.disk_total)}</span>
                    </div>
                    <div className="h-1.5 rounded-full overflow-hidden mt-1" style={{ backgroundColor: 'var(--p-empty)' }}>
                      <div className="h-full rounded-full" style={{ width: `${Math.min(100, diskPct)}%`, backgroundColor: 'var(--p-hot)' }} />
                    </div>
                  </td>

                  <td className="px-3 py-2.5 text-right font-mono whitespace-nowrap">
                    <div style={{ color: 'var(--p-warn)' }}>↑ {formatSpeed(n.net_up_bps)}</div>
                    <div style={{ color: 'var(--p-ok)' }}>↓ {formatSpeed(n.net_down_bps)}</div>
                  </td>

                  <td className="px-3 py-2.5 text-right font-mono whitespace-nowrap">
                    {showTraffic ? (
                      <>
                        <div>
                          {formatBytes(n.monthly_used_bytes)}
                          <span style={{ color: 'var(--p-muted)' }}> / {n.monthly_quota_bytes > 0 ? formatBytes(n.monthly_quota_bytes) : '∞'}</span>
                        </div>
                        {n.monthly_quota_bytes > 0 && (
                          <div className="h-1 rounded-full overflow-hidden mt-1 ml-auto w-24" style={{ backgroundColor: 'var(--p-empty)' }}>
                            <div
                              className="h-full rounded-full"
                              style={{
                                width: `${quotaPct}%`,
                                backgroundColor: quotaPct >= 90 ? 'var(--p-danger)' : quotaPct >= 75 ? 'var(--p-warn)' : 'var(--p-ok)',
                              }}
                            />
                          </div>
                        )}
                      </>
                    ) : (
                      <span style={{ color: 'var(--p-muted)' }}>—</span>
                    )}
                  </td>

                  <td className="px-3 py-2.5 text-right font-mono whitespace-nowrap">
                    <div>{n.load_1.toFixed(2)}</div>
                    <div className="text-[10.5px]" style={{ color: 'var(--p-muted)' }}>
                      T:{n.tcp_conns ?? 0} U:{n.udp_conns ?? 0}
                    </div>
                  </td>

                  <td className="px-3 py-2.5 text-right font-mono whitespace-nowrap">
                    <div style={{ color: 'var(--p-info)' }}>
                      {n.uptime_days}
                      {msg.days}
                    </div>
                    {showExpire && (
                      <div className="text-[10.5px]" style={{ color: 'var(--p-warn)' }}>
                        {isPermanent
                          ? msg.permanent
                          : n.expire_days !== undefined
                            ? `${n.expire_days}${msg.days}`
                            : '—'}
                      </div>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}
