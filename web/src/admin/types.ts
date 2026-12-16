export interface AdminAuthStatus {
  owner?: boolean
  access?: import('./permissions').Access | null
  initialized: boolean
  authed: boolean
  username: string
  panel_theme?: string
  panel_night?: boolean
}

export interface NodeSummary {
  id: number
  name: string
  group_name: string
  region_code: string
  sort_order?: number
  public_host: string
  public_ipv4: string
  public_ipv6: string
  has_ipv4: boolean
  has_ipv6: boolean
  nic_interface?: string
  traffic_multiplier: number
  monthly_quota_bytes: number
  traffic_calc_mode?: string
  traffic_offset_rx?: number
  traffic_offset_tx?: number
  quota_reset_day: number
  cycle_start_date?: string
  monthly_used_bytes?: number
  monthly_rx_bytes?: number
  monthly_tx_bytes?: number
  raw_monthly_rx_bytes?: number
  raw_monthly_tx_bytes?: number
  billing_currency: string
  billing_amount: number
  billing_cycle: string
  billing_expire_at: string | null
  billing_auto_renew?: boolean
  monthly_cny?: number
  yearly_cny?: number
  remaining_cny?: number
  effective_expire_date?: string
  expire_days?: number | null
  tags_json?: string
  remark?: string
  monitor_only?: boolean
  firewall_mode?: '' | 'on' | 'off'
  auto_firewall: boolean
  auto_firewall_default: boolean
  telemetry_sec?: number
  report_sec?: number
  ping_mode?: string
  custom_targets_json?: string
  brutal_config_json?: string
  os_info?: string
  cpu_model?: string
  arch?: string
  kernel_version?: string
  virtualization?: string
  public_visible: boolean
  is_standalone: boolean
  online: boolean
  inbound_count: number
  live_up_bps: number
  live_down_bps: number
  agent_version: string
  config_version?: number
  applied_config_version?: number
  last_config_error?: string
  last_seen_at: string | null
}

export interface InboundModel {
  ID: number
  NodeID: number
  Tag: string
  Name: string
  Protocol: string
  ListenPort: number
  PortHopRange: string
  TLSMode: string
  SNIOrDomain: string
  EntryIPMode: string
  ExitIPMode: string
  TagsJSON: string
  SettingsJSON: string
  EditVersion?: string
  SortOrder: number
  Enabled: boolean
}

export interface BrutalInboundItem {
  ID: number
  NodeID: number
  Tag: string
  Name: string
  Protocol: string
  ListenPort: number
  Enabled: boolean
  tcpBrutal: InboundBrutalSpec
}

export interface ChainRouteModel {
  ID: number
  Name: string
  ChainType: 'node_to_node' | 'node_to_socks5' | 'node_to_http' | string
  DeliveryMode: 'server_xray' | 'client_dialer' | string
  TransitNodeID: number
  TransitInboundID: number
  LandingNodeID: number
  LandingInboundID: number
  ExitHost: string
  ExitPort: number
  HasAuth: boolean
  HideLandingNode: boolean
  Enabled: boolean
}

export interface ExternalSubModel {
  ID: number
  Name: string
  SourceType: string
  ParsedCount: number | null
}

export interface PlanModel {
  ID: number
  Name: string
  Description: string
  TrafficLimitBytes: number
  TrafficCalcMode?: string
  MonthlyResetEnabled?: boolean
  ResetMode: string
  ResetDay: number
  ExpireAction?: string
  SpeedLimitKbps: number
  MaxConnections: number
  MaxOnlineIPs: number
  OverLimitAction?: string
  EnforceRules: boolean
  AutoThrottleRulesJSON?: string
  ForwardQuotaJSON?: string
  UsePlanNodeNames?: boolean
  DefaultExpireDays: number
  DefaultTemplateID: number
  ClientTemplatesJSON: string
  NodeTagsJSON: string
  NodeOverridesJSON: string
  InvalidNodeTags?: boolean
  InvalidNodeOverrides?: boolean
  NodeRepairVersion?: string
  NodePolicyVersion?: string
}

export interface UserSummary {
  id: number
  username: string
  nickname: string
  remark: string
  uuid: string
  sub_token: string
  sub_url: string
  sub_transport_allowed: boolean
  portal_access: number
  user_portal_url: string
  plan_id: number
  plan_name: string
  plan_expiries?: Record<number, string | null> | null
  traffic_used_bytes: number
  quota_reset_version?: string
  traffic_limit_bytes: number
  speed_limit_kbps: number
  traffic_limit_override: number | null
  speed_limit_override: number | null
  max_connections: number
  max_online_ips: number
  over_limit_action?: string
  expire_at: string | null
  enabled: boolean
  sub_enabled: boolean
  preferred_template_id: number
  live_up_bps: number
  live_down_bps: number
  active_conns: number
  online_ips: number
}

export interface GroupSpec {
  name: string
  type: 'select' | 'url-test' | 'fallback' | 'load-balance'
  include_all: boolean
  only_self_host?: boolean
  only_external?: boolean
  filter?: string
  exclude_filter?: string
  include_type?: string
  proxies?: string[]
  url?: string
  interval?: number
  tolerance?: number
}

export interface CustomRuleProvider {
  name: string
  url: string
  behavior: 'domain' | 'ipcidr' | 'classical' | string
  format: 'mrs' | 'yaml' | 'text' | string
  target_group: string
  interval?: number
}

export interface RuleSourceInfo {
  id: string
  name: string
  repo: string
  repo_url: string
  singbox_repo: string
  format_label: string
  update_freq: string
  description: string
  rule_count: number
}

export interface SubTemplateModel {
  ID: number
  Name: string
  ClientFamily: string
  RuleSource: string
  CDNMirror: string
  IsBuiltin: boolean
  UserVisible: boolean
  GroupsSpecJSON: string
  CustomRulesJSON: string
  RawOverrideBody: string
}

export interface ProbeTargetModel {
  ID: number
  Name: string
  HostPort: string
  ProbeType: string
  IntervalSec: number
  SortOrder: number
  Enabled: boolean
}

export interface ProbeSkinModel {
  ID: string
  Name: string
  Kind: string
  DirPath: string
  SizeBytes: number
  Active: boolean
  CreatedAt: string
}

export interface CustomBrutalPort {
  id: string
  name: string
  enabled: boolean
  listen_port: number
  target_addr: string
  engine?: '' | 'brutal'
  strategy?: '' | 'smart_auto' | 'global_pool' | 'active_fair' | 'extreme_auto'
  rate_mbps?: number
  cwnd_gain?: number
  proxy_protocol?: boolean
}

export interface NodeBrutalConfig {
  enabled: boolean
  default_engine?: 'brutal'
  strategy?: 'smart_auto' | 'global_pool' | 'active_fair' | 'extreme_auto'
  auto_protect?: boolean
  rate_configured?: boolean
  total_rate_mbps: number
  per_client_max_mbps?: number
  cwnd_gain: number
  overbook_pct?: number
  kernel_profile?: 'standard' | 'extreme'
  first_packet_redundancy?: boolean
  custom_ports?: CustomBrutalPort[]
}

export interface InboundBrutalSpec {
  enabled: boolean
  engine?: '' | 'brutal'
  strategy?: '' | 'smart_auto' | 'global_pool' | 'active_fair' | 'extreme_auto'
  rate_mbps?: number
  cwnd_gain?: number
}

export interface BrutalInstallTask {
  task_id?: string
  engine?: 'brutal' | string
  op?: 'install' | 'uninstall' | 'configure' | string
  profile?: string
  status: 'idle' | 'running' | 'done' | 'error'
  stage?: string
  progress_pct?: number
  logs?: string[]
  error?: string
  started_at?: string
  finished_at?: string
}

export interface BrutalPortMetric {
  key: string
  kind: 'inbound' | 'custom' | string
  name: string
  listen_port: number
  target_addr?: string
  engine_requested: string
  engine_active: 'brutal' | 'mixed' | 'fallback' | string
  strategy: string
  custom_pool?: boolean
  configured_rate_mbps?: number
  configured_gain?: number
  active_conns: number
  brutal_conns?: number
  fallback_conns: number
  loopback_conns?: number
  active_groups: number
  target_rate_mbps: number
  delivery_rate_mbps: number
  avg_rtt_ms: number
  min_rtt_ms: number
  retrans_sampled?: boolean
  retrans_pct: number
  last_error?: string
}

export interface BrutalRuntimeSnapshot {
  sample?: {
    session: string
    policy: number
    elapsed_ms: number
    acked_bytes: number
    sent_bytes: number
    retrans_bytes: number
    sharing: { sources: number; min_mbps: number; max_mbps: number; fairness_pct: number }
  }
  first_packet_stats_ready?: boolean
  unverified_param_writes?: number
  group_floor_overbooked?: boolean
  group_floor_sum_mbps?: number
  strategy: string
  auto_protect: boolean
  configured_total_mbps: number
  effective_pool_mbps: number
  effective_cwnd_gain: number
  current_tick_ms?: number
  total_conns: number
  active_conns: number
  active_groups: number
  demanding_groups?: number
  app_limited_groups?: number
  aggregate_delivery_mbps: number
  avg_rtt_ms: number
  avg_min_rtt_ms: number
  retrans_sampled?: boolean
  avg_retrans_pct: number
  anti_collapse_count: number
  anti_collapse_hit_count?: number
  guard_state: 'idle' | 'aggressive' | 'protecting' | 'recovering' | string
  first_packet_active?: boolean
  first_packet_degraded?: boolean
  first_packet_active_ports?: number
  first_packet_cloned_pkts?: number
  first_packet_cloned_bytes?: number
  first_packet_clone_errors?: number
  first_packet_budget_skipped?: number
  first_packet_len_skipped?: number
  first_packet_parse_skipped?: number
  first_packet_attached_at?: string
  ports: BrutalPortMetric[]
}

export interface BrutalHostStatus {
  external_skyline_detected?: boolean
  os: string
  arch?: string
  kernel_version: string
  kernel_major: number
  kernel_minor: number
  virt_type: string
  is_container: boolean
  is_root: boolean
  has_headers: boolean
  default_cc: string
  available_cc: string[]
  active_qdisc: string
  qdisc_is_fq: boolean
  brutal_supported: boolean
  brutal_unsupported_reason?: string
  brutal_loaded: boolean
  brutal_v2: boolean
  brutal_version?: string
  brutal_profile?: 'standard' | 'extreme' | string
  brutal_min_ack_pct?: number
  first_packet_supported?: boolean
  first_packet_active?: boolean
  first_packet_degraded?: boolean
  first_packet_ifaces?: string[]
  first_packet_active_ports?: number
  first_packet_cloned_pkts?: number
  first_packet_cloned_bytes?: number
  first_packet_clone_errors?: number
  first_packet_budget_skipped?: number
  first_packet_len_skipped?: number
  first_packet_parse_skipped?: number
  first_packet_attached_at?: string
  first_packet_error?: string
  suggested_rate_mbps?: number
  suggested_rate_source?: string
  config?: NodeBrutalConfig
  active_task?: BrutalInstallTask
  runtime: BrutalRuntimeSnapshot
}

export type { ToastAction, ToastFn } from '@shared/apiTypes'

