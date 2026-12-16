import { tr } from '../shared/language.ts'
import { Activity, Layers, Radar, Server, Radio, Package, Users, ShieldCheck, GitFork, FileCode2, Settings } from 'lucide-react'

// --- 顶栏与快捷搜索使用同一份页面顺序和名称 ---
export const NAV_GROUPS = [
  { label: tr('流量与探针', 'Traffic & monitoring'), items: [
    { id: 'traffic', label: tr('流量信息', 'Traffic'), Icon: Activity,
      sublabel: tr('全局速率、在线节点与拓扑总览', 'Overall speed, online nodes and network map'), keywords: tr('流量信息 traffic dashboard home 流量 首页 概览', 'traffic dashboard home overview') },
    { id: 'detail', label: tr('流量明细', 'Usage'), Icon: Layers,
      sublabel: tr('按用户/节点查看实时与周期流量', 'Live and period traffic by user or node'), keywords: tr('流量明细 detail usage 流量明细 统计', 'usage detail statistics traffic') },
    { id: 'probe', label: tr('探针', 'Monitor'), Icon: Radar,
      sublabel: tr('管理公开状态页和线路延迟检测', 'Public status page and latency checks'), keywords: tr('探针设置 监控 状态页 延迟 probe', 'probe monitoring status page latency') },
  ] },
  { label: tr('服务器与线路', 'Servers & routes'), items: [
    { id: 'servers', label: tr('服务器', 'Servers'), Icon: Server,
      sublabel: tr('VPS 服务器、探针 Agent 与硬件指标', 'VPS, monitoring agents and hardware metrics'), keywords: tr('服务管理 servers vps agent 服务器 探针 机器', 'servers vps agent monitoring hosts') },
    { id: 'nodes', label: tr('节点', 'Nodes'), Icon: Radio,
      sublabel: tr('VLESS / AnyTLS / Hysteria2 / 外部订阅节点', 'VLESS / AnyTLS / Hysteria2 / External subscriptions'), keywords: tr('节点管理 nodes inbound proxy 节点 入站 vless anytls hy2', 'nodes inbound proxy vless anytls hy2') },
    { id: 'chains', label: tr('转发', 'Forwarding'), Icon: GitFork,
      sublabel: tr('两机中转、落地代理与链式路由', 'Relay servers, exit proxies and route chains'), keywords: tr('转发管理 chains relay transit 转发 链式 中转', 'forwarding chains relay transit') },
  ] },
  { label: tr('用户与套餐', 'Users & plans'), items: [
    { id: 'plans', label: tr('套餐', 'Plans'), Icon: Package,
      sublabel: tr('配额、限速、月重置与节点分组', 'Quotas, speed limits, monthly resets and node groups'), keywords: tr('套餐管理 plans quota 套餐 配额 限速', 'plans quota speed limit') },
    { id: 'users', label: tr('用户', 'Users'), Icon: Users,
      sublabel: tr('订阅二维码、换套餐与续期', 'Subscription QR codes, plan changes and renewals'), keywords: tr('用户管理 users friends 用户 订阅 链接 二维码 扫码 换套餐 续期 批量', 'users friends subscriptions links QR code scan change plans renew bulk') },
    { id: 'templates', label: tr('模板', 'Templates'), Icon: FileCode2,
      sublabel: tr('Clash / sing-box / Surge 分流规则模板', 'Routing rules for Clash, sing-box and Surge'), keywords: tr('模板管理 templates clash singbox surge 模板 规则', 'templates clash singbox surge rules') },
  ] },
  { label: tr('系统与安全', 'System & security'), items: [
    { id: 'certs', label: tr('证书', 'Certificates'), Icon: ShieldCheck,
      sublabel: tr('ACME 自动续签、DNS 提供商与 HTTPS 接入', 'Automatic ACME renewal, DNS providers and HTTPS'), keywords: tr('证书管理 certs ssl tls acme https 域名 证书', 'certificates certs ssl tls acme https domain') },
    { id: 'settings', label: tr('系统设置', 'Settings'), Icon: Settings,
      sublabel: tr('面板外观、登录安全与通知', 'Panel appearance, sign-in security and notifications'), keywords: tr('系统设置 settings 系统 设置', 'system settings') },
  ] },
] as const

export const NAV_ITEMS = NAV_GROUPS.flatMap(group => [...group.items])

export type NavID = typeof NAV_ITEMS[number]['id']
const settingsTabs = ['skins', 'alerts', 'security', 'sub', 'backup', 'update'] as const
export type SettingsSubTab = typeof settingsTabs[number]

/** 探针独立后，保留旧书签入口。系统设置默认打开第一项「皮肤外观」。 */
export function parseAdminHash(hash: string) {
  const [head, sub] = hash.replace(/^#\/?/, '').trim().split('/')
  const page = head === 'settings' && sub === 'probe' ? 'probe' : head
  const nav = NAV_ITEMS.find(item => item.id === page)?.id ?? 'traffic'
  const settingsTab = (page === 'settings' && settingsTabs.find(tab => tab === sub)) || settingsTabs[0]
  return { nav, settingsTab, drool: head === 'drool' }
}

/** 生成当前管理页面可收藏的地址。 */
export function buildAdminHash(nav: NavID, settingsTab: SettingsSubTab, drool: boolean): string {
  if (drool) return '#drool'
  if (nav === 'settings' && settingsTab !== settingsTabs[0]) return `#settings/${settingsTab}`
  return `#${nav}`
}
