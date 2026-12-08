export type ProbeViewMode = 'grid' | 'wide' | 'ring' | 'table' | 'map'
export type ProbeLang = 'zh' | 'en'
export type ProbeStatusFilter = 'all' | 'online' | 'offline'
export type ProbeSortKey = 'default' | 'cpu' | 'mem' | 'speed' | 'traffic'
export type HistoryRange = '1h' | '6h' | '12h' | '24h' | '7d'

export interface ProbeBilling {
  currency: string
  amount: number
  cycle: string
  auto_renew?: boolean
  display_label: string
  expire_days?: number
  expire_date?: string
  remaining_value?: number
  remaining_label?: string
}

export interface ProbeCarrier {
  target_id?: number
  name: string
  latest_ms: number | null
  loss_rate: number
  history_ms: number[]
  history_ts?: number[]
  interval_sec?: number
}

export interface ProbeNode {
  id: number
  alias: string
  group_name: string
  region_code: string
  sort_order?: number
  tags?: string[]
  online: boolean
  has_ipv4: boolean
  has_ipv6: boolean
  os?: string
  arch?: string
  kernel?: string
  cpu_model?: string
  virtualization?: string
  cpu_percent: number
  cpu_cores: number
  mem_used: number
  mem_total: number
  swap_used?: number
  swap_total?: number
  disk_used: number
  disk_total: number
  disk_read_bps?: number
  disk_write_bps?: number
  disk_read_iops?: number
  disk_write_iops?: number
  disk_util_pct?: number
  load_1: number
  load_5: number
  load_15: number
  net_up_bps: number
  net_down_bps: number
  net_out_total: number
  net_in_total: number
  tcp_conns?: number
  udp_conns?: number
  processes?: number
  gpu_name?: string
  gpu_util_pct?: number
  gpu_mem_used?: number
  gpu_mem_total?: number
  gpu_temp_c?: number
  monthly_quota_bytes: number
  monthly_used_bytes: number
  monthly_rx_bytes?: number
  monthly_tx_bytes?: number
  traffic_calc_mode?: string
  traffic_reset_day?: number
  uptime_days: number
  uptime_24h_pct?: number
  expire_days?: number
  expire_date?: string
  billing?: ProbeBilling
  carriers?: ProbeCarrier[]
}

export interface ProbeSnapshot {
  site_title: string
  subtitle?: string
  favicon_url?: string
  footer_text?: string
  builtin_theme?: string
  builtin_night?: boolean
  default_view?: ProbeViewMode | string
  default_lang?: ProbeLang | string
  default_sort?: ProbeSortKey | string
  show_specs?: boolean
  show_ip_flags?: boolean
  show_traffic?: boolean
  show_expire?: boolean
  show_carriers?: boolean
  show_remaining_value?: boolean
  asset_currency?: string
  asset_symbol?: string
  asset_period?: 'monthly' | 'yearly' | 'remaining' | string
  announcement?: string
  billing_visible: boolean
  total_asset_cny?: number
  total_monthly_asset?: number
  total_yearly_asset?: number
  total_remaining_value?: number
  online_count: number
  total_count: number
  total_up_bps: number
  total_down_bps: number
  total_out_bytes: number
  total_in_bytes: number
  generated_at: number
  nodes: ProbeNode[]
}

export interface ProbeHistoryPoint {
  ts: number
  cpu_pct: number
  mem_pct: number
  swap_pct: number
  disk_pct: number
  load_1: number
  net_up_bps: number
  net_down_bps: number
  disk_read_bps: number
  disk_write_bps: number
  tcp_conns: number
  udp_conns: number
  processes: number
}

export interface ProbeLatencySeries {
  name: string
  probe_type: string
  ts: number[]
  avg_ms: number[]
  loss_pct: number[]
  avg_ms_overall?: number
  p95_ms?: number
  jitter_ms?: number
  loss_pct_overall?: number
}

export interface ProbeSLAStats {
  uptime_24h_pct: number
  uptime_7d_pct: number
  samples_24h: number
  samples_7d: number
}

export interface ProbeHistoryResponse {
  node_id: number
  range: string
  points: ProbeHistoryPoint[]
  carriers: ProbeLatencySeries[]
  sla?: ProbeSLAStats
}
