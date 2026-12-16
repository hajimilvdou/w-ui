import { Activity, Layers, Server, Radio, Package, Users, ShieldCheck, GitFork, FileCode2, Settings } from 'lucide-react'

// --- 顶栏与快捷搜索使用同一份页面顺序和名称 ---
export const NAV_GROUPS = [
  { label: '流量概览', items: [
    { id: 'traffic', label: '流量信息', Icon: Activity,
      sublabel: '全局速率、在线节点与拓扑总览', keywords: '流量信息 traffic dashboard home 流量 首页 概览' },
    { id: 'detail', label: '流量明细', Icon: Layers,
      sublabel: '按用户/节点查看实时与周期流量', keywords: '流量明细 detail usage 流量明细 统计' },
  ] },
  { label: '服务器与线路', items: [
    { id: 'servers', label: '服务器', Icon: Server,
      sublabel: 'VPS 服务器、探针 Agent 与硬件指标', keywords: '服务管理 servers vps agent 服务器 探针 机器' },
    { id: 'nodes', label: '节点', Icon: Radio,
      sublabel: 'VLESS / AnyTLS / Hysteria2 / 外部订阅节点', keywords: '节点管理 nodes inbound proxy 节点 入站 vless anytls hy2' },
    { id: 'chains', label: '转发', Icon: GitFork,
      sublabel: '两机中转、落地代理与链式路由', keywords: '转发管理 chains relay transit 转发 链式 中转' },
  ] },
  { label: '用户与套餐', items: [
    { id: 'plans', label: '套餐', Icon: Package,
      sublabel: '配额、限速、月重置与节点分组', keywords: '套餐管理 plans quota 套餐 配额 限速' },
    { id: 'users', label: '用户', Icon: Users,
      sublabel: '订阅二维码、换套餐与续期', keywords: '用户管理 users friends 用户 订阅 链接 二维码 扫码 换套餐 续期 批量' },
    { id: 'templates', label: '模板', Icon: FileCode2,
      sublabel: 'Clash / sing-box / Surge 分流规则模板', keywords: '模板管理 templates clash singbox surge 模板 规则' },
  ] },
  { label: '系统与安全', items: [
    { id: 'certs', label: '证书', Icon: ShieldCheck,
      sublabel: 'ACME 自动续签、DNS 提供商与 HTTPS 接入', keywords: '证书管理 certs ssl tls acme https 域名 证书' },
    { id: 'settings', label: '系统设置', Icon: Settings,
      sublabel: '面板外观、登录安全与通知', keywords: '系统设置 settings 系统 设置' },
  ] },
] as const

export const NAV_ITEMS = NAV_GROUPS.flatMap(group => [...group.items])

export type NavID = typeof NAV_ITEMS[number]['id']
