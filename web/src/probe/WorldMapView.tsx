import React, { useMemo, useState } from 'react'
import { Globe, Maximize2 } from 'lucide-react'
import { RegionFlag } from '@shared/Flags'
import { formatBytes, formatSpeed } from '@shared/format'
import { ProbeMessages } from './i18n'
import { ProbeNode } from './types'

interface RegionGeo {
  lat: number
  lon: number
  zh: string
  en: string
}

const REGION_COORDS: Record<string, RegionGeo> = {
  US: { lat: 38.5, lon: -98.0, zh: '美国', en: 'United States' },
  CA: { lat: 56.1, lon: -106.3, zh: '加拿大', en: 'Canada' },
  MX: { lat: 23.6, lon: -102.5, zh: '墨西哥', en: 'Mexico' },
  BR: { lat: -14.2, lon: -51.9, zh: '巴西', en: 'Brazil' },
  AR: { lat: -38.4, lon: -63.6, zh: '阿根廷', en: 'Argentina' },
  GB: { lat: 54.0, lon: -2.0, zh: '英国', en: 'United Kingdom' },
  UK: { lat: 54.0, lon: -2.0, zh: '英国', en: 'United Kingdom' },
  IE: { lat: 53.4, lon: -8.2, zh: '爱尔兰', en: 'Ireland' },
  FR: { lat: 46.2, lon: 2.2, zh: '法国', en: 'France' },
  DE: { lat: 51.1, lon: 10.4, zh: '德国', en: 'Germany' },
  NL: { lat: 52.1, lon: 5.3, zh: '荷兰', en: 'Netherlands' },
  BE: { lat: 50.5, lon: 4.5, zh: '比利时', en: 'Belgium' },
  LU: { lat: 49.8, lon: 6.1, zh: '卢森堡', en: 'Luxembourg' },
  CH: { lat: 46.8, lon: 8.2, zh: '瑞士', en: 'Switzerland' },
  AT: { lat: 47.5, lon: 14.5, zh: '奥地利', en: 'Austria' },
  SE: { lat: 60.1, lon: 18.6, zh: '瑞典', en: 'Sweden' },
  NO: { lat: 60.5, lon: 8.5, zh: '挪威', en: 'Norway' },
  FI: { lat: 61.9, lon: 25.7, zh: '芬兰', en: 'Finland' },
  PL: { lat: 51.9, lon: 19.1, zh: '波兰', en: 'Poland' },
  CZ: { lat: 49.8, lon: 15.5, zh: '捷克', en: 'Czechia' },
  ES: { lat: 40.4, lon: -3.7, zh: '西班牙', en: 'Spain' },
  IT: { lat: 41.9, lon: 12.6, zh: '意大利', en: 'Italy' },
  RU: { lat: 56.0, lon: 62.0, zh: '俄罗斯', en: 'Russia' },
  TR: { lat: 39.0, lon: 35.2, zh: '土耳其', en: 'Turkey' },
  IL: { lat: 31.0, lon: 34.8, zh: '以色列', en: 'Israel' },
  AE: { lat: 24.4, lon: 54.4, zh: '阿联酋', en: 'UAE' },
  ZA: { lat: -30.5, lon: 22.9, zh: '南非', en: 'South Africa' },
  IN: { lat: 20.6, lon: 78.9, zh: '印度', en: 'India' },
  SG: { lat: 1.35, lon: 103.8, zh: '新加坡', en: 'Singapore' },
  MY: { lat: 4.2, lon: 101.9, zh: '马来西亚', en: 'Malaysia' },
  TH: { lat: 15.8, lon: 100.9, zh: '泰国', en: 'Thailand' },
  VN: { lat: 14.0, lon: 108.2, zh: '越南', en: 'Vietnam' },
  ID: { lat: -2.5, lon: 118.0, zh: '印尼', en: 'Indonesia' },
  PH: { lat: 12.8, lon: 121.8, zh: '菲律宾', en: 'Philippines' },
  HK: { lat: 22.3, lon: 114.2, zh: '香港', en: 'Hong Kong' },
  TW: { lat: 23.7, lon: 121.0, zh: '台湾', en: 'Taiwan' },
  CN: { lat: 35.8, lon: 104.2, zh: '中国', en: 'China' },
  JP: { lat: 36.2, lon: 138.2, zh: '日本', en: 'Japan' },
  KR: { lat: 36.5, lon: 127.8, zh: '韩国', en: 'South Korea' },
  AU: { lat: -25.3, lon: 133.8, zh: '澳大利亚', en: 'Australia' },
  NZ: { lat: -41.5, lon: 172.8, zh: '新西兰', en: 'New Zealand' },
}

// Clean simplified Natural-Earth-style world landmass polygons in equirectangular 1000x500 space.
const CONTINENT_PATHS: string[] = [
  // North America
  'M 52,72 L 95,55 L 155,58 L 222,74 L 278,96 L 315,126 L 296,158 L 262,175 L 236,198 L 214,218 L 212,240 L 182,226 L 164,198 L 146,162 L 122,130 L 80,108 Z',
  // Greenland
  'M 342,36 L 406,28 L 434,58 L 408,95 L 368,94 L 348,66 Z',
  // South America
  'M 268,246 L 310,256 L 366,286 L 378,325 L 352,374 L 322,424 L 300,456 L 288,430 L 286,368 L 266,310 L 258,272 Z',
  // Europe (Western + Central + Southern)
  'M 468,144 L 492,126 L 526,112 L 568,116 L 584,142 L 562,162 L 534,166 L 516,154 L 496,164 L 474,158 Z',
  // Scandinavia
  'M 516,74 L 552,60 L 578,82 L 556,110 L 522,108 L 512,92 Z',
  // UK & Ireland
  'M 468,114 L 484,112 L 486,132 L 472,134 Z',
  // Africa
  'M 466,184 L 516,176 L 574,186 L 606,216 L 634,252 L 606,304 L 582,364 L 548,396 L 520,368 L 512,308 L 482,272 L 456,238 Z',
  // Madagascar
  'M 618,324 L 628,322 L 626,356 L 614,354 Z',
  // Russia & Northern/Central/East Asia
  'M 566,112 L 616,78 L 712,62 L 826,64 L 916,80 L 928,108 L 876,128 L 866,162 L 836,182 L 818,214 L 786,232 L 758,224 L 728,256 L 704,226 L 672,218 L 636,236 L 606,210 L 586,172 L 564,148 Z',
  // Southeast Asia & Maritime Archipelago
  'M 762,226 L 786,234 L 794,264 L 774,274 L 760,252 Z',
  'M 780,278 L 824,284 L 848,296 L 810,300 L 778,290 Z',
  // Japan
  'M 874,148 L 892,158 L 882,184 L 866,176 Z',
  // Taiwan
  'M 836,212 L 842,214 L 839,224 L 834,221 Z',
  // Australia
  'M 812,332 L 878,326 L 918,356 L 910,404 L 868,412 L 816,392 L 804,362 Z',
  // New Zealand
  'M 952,414 L 966,422 L 954,448 L 944,440 Z',
]

function project(lat: number, lon: number): { x: number; y: number } {
  return {
    x: ((lon + 180) / 360) * 1000,
    y: ((90 - lat) / 180) * 500,
  }
}

interface WorldMapViewProps {
  nodes: ProbeNode[]
  showTraffic: boolean
  lang: 'zh' | 'en'
  msg: ProbeMessages
  onSelectNode: (id: number) => void
}

export const WorldMapView: React.FC<WorldMapViewProps> = ({ nodes, showTraffic, lang, msg, onSelectNode }) => {
  const clusters = useMemo(() => {
    const map = new Map<string, ProbeNode[]>()
    nodes.forEach((n) => {
      const raw = (n.region_code || 'AUTO').toUpperCase()
      const code = raw || 'AUTO'
      const list = map.get(code) || []
      list.push(n)
      map.set(code, list)
    })
    return Array.from(map.entries()).map(([code, list]) => {
      const geo = REGION_COORDS[code] || null
      const pos = geo ? project(geo.lat, geo.lon) : null
      const onlineCnt = list.filter((x) => x.online).length
      const totalUp = list.reduce((a, b) => a + (b.online ? b.net_up_bps : 0), 0)
      const totalDown = list.reduce((a, b) => a + (b.online ? b.net_down_bps : 0), 0)
      const fallbackLabel =
        code === 'AUTO'
          ? lang === 'en'
            ? 'Unassigned / Auto'
            : '待识别 / 自动'
          : code
      return {
        code,
        label: geo ? (lang === 'en' ? geo.en : geo.zh) : fallbackLabel,
        hasCoords: geo !== null,
        x: pos ? pos.x : 0,
        y: pos ? pos.y : 0,
        nodes: list,
        onlineCnt,
        totalUp,
        totalDown,
      }
    })
  }, [nodes, lang])

  const mappedClusters = useMemo(() => clusters.filter((c) => c.hasCoords), [clusters])

  const [selectedCode, setSelectedCode] = useState<string | null>(() => clusters[0]?.code || null)
  const activeCluster = useMemo(
    () => clusters.find((c) => c.code === selectedCode) || clusters[0] || null,
    [clusters, selectedCode],
  )

  return (
    <section className="space-y-4 text-xs" data-probe-view="map">
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
        {/* Interactive Inline SVG World Map */}
        <div className="xl:col-span-8 p-card p-4 sm:p-5 flex flex-col justify-between gap-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <Globe size={16} style={{ color: 'var(--p-accent)' }} />
              <span className="text-sm font-bold">{msg.mapTitle}</span>
            </div>
            <span className="px-2.5 py-0.5 rounded-full p-subtle font-mono text-[11px]" style={{ color: 'var(--p-muted)' }}>
              {clusters.length} {msg.mapRegions} · {nodes.filter((n) => n.online).length}/{nodes.length} {msg.online}
            </span>
          </div>

          <div
            className="relative rounded-2xl overflow-hidden border"
            style={{
              borderColor: 'var(--p-border)',
              backgroundColor: 'var(--p-subtle)',
            }}
          >
            <svg viewBox="0 0 1000 480" className="w-full h-auto block select-none" role="img" aria-label={msg.mapTitle}>
              {/* Subtle Latitude / Longitude Technical Grid */}
              {[90, 170, 250, 330, 410].map((gy) => (
                <line key={`h-${gy}`} x1="0" y1={gy} x2="1000" y2={gy} stroke="var(--p-border)" strokeWidth="0.7" opacity="0.5" strokeDasharray="4 4" />
              ))}
              {[125, 250, 375, 500, 625, 750, 875].map((gx) => (
                <line key={`v-${gx}`} x1={gx} y1="0" x2={gx} y2="480" stroke="var(--p-border)" strokeWidth="0.7" opacity="0.5" strokeDasharray="4 4" />
              ))}

              {/* Continent Polygons */}
              <g>
                {CONTINENT_PATHS.map((d, idx) => (
                  <path
                    key={idx}
                    d={d}
                    fill="color-mix(in srgb, var(--p-text) 9%, var(--p-card))"
                    stroke="var(--p-border)"
                    strokeWidth="1.4"
                    opacity="0.96"
                  />
                ))}
              </g>

              {/* Cluster Connection Arcs (only between mapped geo clusters) */}
              {mappedClusters.length > 1 &&
                mappedClusters.slice(0, -1).map((c, idx) => {
                  const next = mappedClusters[idx + 1]
                  const mx = (c.x + next.x) / 2
                  const my = Math.min(c.y, next.y) - 34
                  return (
                    <path
                      key={`arc-${c.code}-${next.code}`}
                      d={`M ${c.x} ${c.y} Q ${mx} ${my} ${next.x} ${next.y}`}
                      fill="none"
                      stroke="var(--p-accent)"
                      strokeWidth="1.1"
                      strokeDasharray="4 4"
                      opacity="0.34"
                    />
                  )
                })}

              {/* Interactive Region Markers (only geo-located regions; AUTO stays in region pills & sidebar) */}
              {mappedClusters.map((c) => {
                const isSelected = activeCluster?.code === c.code
                const statusColor =
                  c.onlineCnt === c.nodes.length
                    ? 'var(--p-ok)'
                    : c.onlineCnt > 0
                      ? 'var(--p-warn)'
                      : 'var(--p-danger)'
                const badgeText = `${c.code} · ${c.onlineCnt}/${c.nodes.length}`
                const badgeW = Math.max(66, Math.round(badgeText.length * 7.6 + 16))
                // Flip label left when marker sits near right edge of map (e.g. NZ/AU/JP)
                const flipLeft = c.x > 840
                const labelX = flipLeft ? -(badgeW + 12) : 12
                return (
                  <g
                    key={c.code}
                    transform={`translate(${c.x}, ${c.y})`}
                    className="cursor-pointer"
                    data-map-marker={c.code}
                    onClick={() => setSelectedCode(c.code)}
                  >
                    {c.onlineCnt > 0 && (
                      <circle
                        r={isSelected ? 17 : 13}
                        fill={statusColor}
                        className="map-pulse-ring"
                      />
                    )}
                    <circle
                      r={isSelected ? 9.5 : 7.5}
                      fill={statusColor}
                      stroke="var(--p-card)"
                      strokeWidth="2.4"
                    />
                    <g transform={`translate(${labelX}, -10)`}>
                      <rect
                        x="0"
                        y="-9"
                        rx="6"
                        width={badgeW}
                        height="20"
                        fill="var(--p-card)"
                        stroke={isSelected ? statusColor : 'var(--p-border)'}
                        strokeWidth={isSelected ? '1.6' : '1'}
                      />
                      <text
                        x={badgeW / 2}
                        y="4.5"
                        textAnchor="middle"
                        fontSize="10.5"
                        fontWeight="700"
                        fontFamily="ui-monospace, SFMono-Regular, Menlo, monospace"
                        fill="var(--p-text)"
                      >
                        {badgeText}
                      </text>
                    </g>
                  </g>
                )
              })}
            </svg>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]" style={{ color: 'var(--p-muted)' }}>
            <span>{msg.mapSubtitle}</span>
            <div className="flex flex-wrap gap-1.5">
              {clusters.map((c) => {
                const isSel = activeCluster?.code === c.code
                return (
                  <button
                    key={c.code}
                    type="button"
                    onClick={() => setSelectedCode(c.code)}
                    className={`px-2 py-0.5 p-pill inline-flex items-center gap-1.5 cursor-pointer border ${
                      isSel ? 'p-pill-active' : ''
                    }`}
                    style={isSel ? { borderColor: 'transparent' } : { borderColor: 'var(--p-border)' }}
                  >
                    <RegionFlag code={c.code} />
                    <span>{c.label}</span>
                    <span className="font-mono opacity-80">
                      {c.onlineCnt}/{c.nodes.length}
                    </span>
                  </button>
                )
              })}
            </div>
          </div>
        </div>

        {/* Selected Region Live Inspector Sidebar */}
        <div className="xl:col-span-4 p-card p-4 sm:p-5 flex flex-col gap-3">
          {activeCluster ? (
            <>
              <div className="flex items-center justify-between pb-2.5 border-b" style={{ borderColor: 'var(--p-border)' }}>
                <div className="flex items-center gap-2">
                  <RegionFlag code={activeCluster.code} />
                  <div>
                    <div className="text-sm font-bold">
                      {activeCluster.label} ({activeCluster.code})
                    </div>
                    <div className="text-[11px] font-mono" style={{ color: 'var(--p-muted)' }}>
                      ↑ {formatSpeed(activeCluster.totalUp)} · ↓ {formatSpeed(activeCluster.totalDown)}
                    </div>
                  </div>
                </div>
                <span
                  className="px-2 py-0.5 rounded-full font-mono font-semibold text-[11px]"
                  style={{
                    backgroundColor: `color-mix(in srgb, ${activeCluster.onlineCnt > 0 ? 'var(--p-ok)' : 'var(--p-danger)'} 16%, transparent)`,
                    color: activeCluster.onlineCnt > 0 ? 'var(--p-ok)' : 'var(--p-danger)',
                  }}
                >
                  {activeCluster.onlineCnt}/{activeCluster.nodes.length} {msg.online}
                </span>
              </div>

              <div className="space-y-2.5 flex-1 overflow-y-auto max-h-[420px] pr-0.5">
                {activeCluster.nodes.map((n) => {
                  const ramPct = n.mem_total > 0 ? (n.mem_used / n.mem_total) * 100 : 0
                  const diskPct = n.disk_total > 0 ? (n.disk_used / n.disk_total) * 100 : 0
                  return (
                    <div
                      key={n.id}
                      onClick={() => onSelectNode(n.id)}
                      className="p-3 rounded-xl p-subtle border cursor-pointer hover:opacity-95 transition space-y-2"
                      style={{ borderColor: 'var(--p-border)' }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-2 min-w-0">
                          <span
                            className="w-2 h-2 rounded-full shrink-0"
                            style={{ backgroundColor: n.online ? 'var(--p-ok)' : 'var(--p-danger)' }}
                          />
                          <span className="font-bold text-[13px] truncate">{n.alias}</span>
                        </div>
                        <button
                          type="button"
                          onClick={(e) => {
                            e.stopPropagation()
                            onSelectNode(n.id)
                          }}
                          className="p-btn px-2 py-0.5 text-[11px] inline-flex items-center gap-1 cursor-pointer shrink-0"
                        >
                          <Maximize2 size={10} />
                          <span>{msg.detail}</span>
                        </button>
                      </div>

                      <div className="grid grid-cols-3 gap-2 font-mono text-[11px]">
                        <div>
                          <div style={{ color: 'var(--p-muted)' }}>{msg.cpu}</div>
                          <div className="font-semibold">{n.cpu_percent.toFixed(1)}%</div>
                        </div>
                        <div>
                          <div style={{ color: 'var(--p-muted)' }}>{msg.mem}</div>
                          <div className="font-semibold">{ramPct.toFixed(1)}%</div>
                        </div>
                        <div>
                          <div style={{ color: 'var(--p-muted)' }}>{msg.disk}</div>
                          <div className="font-semibold">{diskPct.toFixed(1)}%</div>
                        </div>
                      </div>

                      <div className="flex items-center justify-between font-mono text-[11px] pt-1.5 border-t" style={{ borderColor: 'var(--p-border)' }}>
                        <span style={{ color: 'var(--p-warn)' }}>↑ {formatSpeed(n.net_up_bps)}</span>
                        <span style={{ color: 'var(--p-ok)' }}>↓ {formatSpeed(n.net_down_bps)}</span>
                        {showTraffic && (
                          <span style={{ color: 'var(--p-muted)' }}>
                            {n.monthly_quota_bytes > 0 ? `${formatBytes(n.monthly_used_bytes)}/${formatBytes(n.monthly_quota_bytes)}` : formatBytes(n.monthly_used_bytes)}
                          </span>
                        )}
                      </div>
                    </div>
                  )
                })}
              </div>
            </>
          ) : (
            <div className="flex-1 flex items-center justify-center text-center p-6" style={{ color: 'var(--p-muted)' }}>
              {msg.mapSelectHint}
            </div>
          )}
        </div>
      </div>
    </section>
  )
}
