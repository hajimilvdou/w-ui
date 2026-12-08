// Shared API DTO types & UI callback interfaces across Admin, Probe, and User Portal.

export interface ToastAction {
  label: string
  onClick: () => void | Promise<void>
}

export interface ToastFn {
  (msg: string, kind?: 'ok' | 'err', action?: ToastAction): void
}

export interface AuditLogItem {
  id: number
  actor: string
  role: string
  action: string
  target: string
  detail: string
  client_ip: string
  status?: string
  created_at: string
}

export interface AuditLogResponse {
  items: AuditLogItem[]
  total: number
  limit: number
  offset: number
}

export interface BackupRestoreResponse {
  ok: boolean
  pre_restore_backup?: string
  admin_path?: string
  message?: string
}

export interface BatchUserActionResponse {
  ok: boolean
  affected: number
}

export interface UserAlertItem {
  id: string
  level: 'warning' | 'critical' | 'info'
  code: string
  title: string
  detail: string
}

export interface UserTemplateOption {
  id: number
  name: string
  client_family: string
  rule_source: string
  is_builtin: boolean
}

export interface UserMeResponse {
  username: string
  nickname: string
  plan_name: string
  plan_description: string
  traffic_used_bytes: number
  traffic_limit_bytes: number
  speed_limit_kbps: number
  max_connections: number
  max_online_ips: number
  expire_at: string | null
  enabled: boolean
  sub_enabled: boolean
  sub_token: string
  sub_urls: {
    auto: string
    clash: string
    singbox: string
    surge: string
    uri: string
  }
  preferred_template_id: number
  templates: UserTemplateOption[]
  node_count: number
  nodes_preview: {
    name: string
    protocol: string
    region: string
    mult: number
  }[]
  monthly_reset_enabled: boolean
  reset_day: number
  days_until_reset: number
  alerts: UserAlertItem[]
}
