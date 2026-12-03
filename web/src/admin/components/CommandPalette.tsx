import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity,
  Bell,
  CornerDownLeft,
  Database,
  FileCode2,
  GitFork,
  Layers,
  Moon,
  Package,
  Palette,
  Radio,
  Search,
  Server,
  Settings,
  Shield,
  ShieldCheck,
  Sliders,
  Sparkles,
  Sun,
  Users,
  X,
} from 'lucide-react'
import { apiFetch } from '@shared/format'
import { InboundModel, NodeSummary, PlanModel, UserSummary } from '../types'

export interface CommandPaletteTarget {
  nav: string
  settingsTab?: string
  drool?: boolean
}

interface CommandItem {
  id: string
  group: string
  label: string
  sublabel?: string
  keywords: string
  icon: React.ReactNode
  run: () => void
}

interface CommandPaletteProps {
  open: boolean
  onClose: () => void
  onNavigate: (target: CommandPaletteTarget) => void
  dark: boolean
  onToggleNight: () => void
}

export const CommandPalette: React.FC<CommandPaletteProps> = ({
  open,
  onClose,
  onNavigate,
  dark,
  onToggleNight,
}) => {
  const [query, setQuery] = useState('')
  const [activeIdx, setActiveIdx] = useState(0)
  const [nodes, setNodes] = useState<NodeSummary[]>([])
  const [inbounds, setInbounds] = useState<InboundModel[]>([])
  const [users, setUsers] = useState<UserSummary[]>([])
  const [plans, setPlans] = useState<PlanModel[]>([])
  const [loaded, setLoaded] = useState(false)
  const inputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    if (!open) {
      setQuery('')
      setActiveIdx(0)
      return
    }
    const timer = window.setTimeout(() => inputRef.current?.focus(), 10)
    if (!loaded) {
      Promise.all([
        apiFetch<NodeSummary[]>('./api/nodes').catch(() => []),
        apiFetch<InboundModel[]>('./api/inbounds').catch(() => []),
        apiFetch<UserSummary[]>('./api/users').catch(() => []),
        apiFetch<PlanModel[]>('./api/plans').catch(() => []),
      ]).then(([ns, inbs, us, ps]) => {
        setNodes(ns || [])
        setInbounds(inbs || [])
        setUsers(us || [])
        setPlans(ps || [])
        setLoaded(true)
      })
    }
    return () => window.clearTimeout(timer)
  }, [open, loaded])

  const allItems = useMemo<CommandItem[]>(() => {
    const go = (target: CommandPaletteTarget) => {
      onClose()
      onNavigate(target)
    }

    const base: CommandItem[] = [
      {
        id: 'nav-traffic',
        group: '控制台页面',
        label: '流量信息',
        sublabel: '全局速率、在线节点与拓扑总览',
        keywords: 'traffic dashboard home 流量 首页 概览',
        icon: <Activity className="w-4 h-4" />,
        run: () => go({ nav: 'traffic' }),
      },
      {
        id: 'nav-detail',
        group: '控制台页面',
        label: '流量明细',
        sublabel: '按用户/节点查看实时与周期流量',
        keywords: 'detail usage 流量明细 统计',
        icon: <Layers className="w-4 h-4" />,
        run: () => go({ nav: 'detail' }),
      },
      {
        id: 'nav-nodes',
        group: '控制台页面',
        label: '节点管理',
        sublabel: 'VLESS / AnyTLS / Hysteria2 / 外部订阅节点',
        keywords: 'nodes inbound proxy 节点 入站 vless anytls hy2',
        icon: <Radio className="w-4 h-4" />,
        run: () => go({ nav: 'nodes' }),
      },
      {
        id: 'nav-servers',
        group: '控制台页面',
        label: '服务管理',
        sublabel: 'VPS 服务器、探针 Agent 与硬件指标',
        keywords: 'servers vps agent 服务器 探针 机器',
        icon: <Server className="w-4 h-4" />,
        run: () => go({ nav: 'servers' }),
      },
      {
        id: 'nav-users',
        group: '控制台页面',
        label: '用户管理',
        sublabel: '好友账号、批量续期与订阅 Token',
        keywords: 'users friends 订阅 用户 续期 批量',
        icon: <Users className="w-4 h-4" />,
        run: () => go({ nav: 'users' }),
      },
      {
        id: 'nav-plans',
        group: '控制台页面',
        label: '套餐管理',
        sublabel: '配额、限速、月重置与节点分组',
        keywords: 'plans quota 套餐 配额 限速',
        icon: <Package className="w-4 h-4" />,
        run: () => go({ nav: 'plans' }),
      },
      {
        id: 'nav-certs',
        group: '控制台页面',
        label: '证书管理',
        sublabel: 'ACME 自动续签、DNS 提供商与 HTTPS 接入',
        keywords: 'certs ssl tls acme https 域名 证书',
        icon: <ShieldCheck className="w-4 h-4" />,
        run: () => go({ nav: 'certs' }),
      },
      {
        id: 'nav-chains',
        group: '控制台页面',
        label: '转发管理',
        sublabel: '两机中转、落地代理与链式路由',
        keywords: 'chains relay transit 转发 链式 中转',
        icon: <GitFork className="w-4 h-4" />,
        run: () => go({ nav: 'chains' }),
      },
      {
        id: 'nav-templates',
        group: '控制台页面',
        label: '模板管理',
        sublabel: 'Clash / sing-box / Surge 分流规则模板',
        keywords: 'templates clash singbox surge 模板 规则',
        icon: <FileCode2 className="w-4 h-4" />,
        run: () => go({ nav: 'templates' }),
      },
      {
        id: 'nav-drool',
        group: '快捷操作',
        label: '进入流口水模式',
        sublabel: '一键傻瓜引导出订阅与多机中转',
        keywords: 'drool wizard guide 流口水 向导 新手',
        icon: <Sparkles className="w-4 h-4" />,
        run: () => go({ nav: 'traffic', drool: true }),
      },
      {
        id: 'act-night',
        group: '快捷操作',
        label: dark ? '切换至日间浅色模式' : '切换至夜间深色模式',
        sublabel: '即时切换当前皮肤的日夜主题',
        keywords: 'dark light night theme 夜间 日间 深色 浅色',
        icon: dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />,
        run: () => {
          onToggleNight()
          onClose()
        },
      },
      {
        id: 'set-probe',
        group: '系统设置',
        label: '设置 · 探针设置',
        sublabel: '探针显示项、三网目标、流量与价值配置',
        keywords: 'settings probe 探针 延迟 价值',
        icon: <Settings className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'probe' }),
      },
      {
        id: 'set-skins',
        group: '系统设置',
        label: '设置 · 皮肤外观',
        sublabel: '8 套匠心皮肤与自定义探针皮肤包',
        keywords: 'settings skins theme 皮肤 主题 外观',
        icon: <Palette className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'skins' }),
      },
      {
        id: 'set-alerts',
        group: '系统设置',
        label: '设置 · 通知告警',
        sublabel: '节点离线、资源过载与订阅到期/配额告警',
        keywords: 'settings alerts notify telegram 告警 通知 到期 配额',
        icon: <Bell className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'alerts' }),
      },
      {
        id: 'set-security',
        group: '系统设置',
        label: '设置 · 安全设置与审计日志',
        sublabel: '修改管理员密码、踢出所有会话、操作审计日志',
        keywords: 'settings security password audit session 安全 密码 审计 会话',
        icon: <Shield className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'security' }),
      },
      {
        id: 'set-sub',
        group: '系统设置',
        label: '设置 · 订阅设置',
        sublabel: '全局订阅开关、浏览器拦截与过滤正则',
        keywords: 'settings subscription 订阅 编译',
        icon: <Sliders className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'sub' }),
      },
      {
        id: 'set-backup',
        group: '系统设置',
        label: '设置 · 数据备份与在线恢复',
        sublabel: '下载 SQLite 备份或上传 .db 原子恢复',
        keywords: 'settings backup restore sqlite 备份 恢复 迁移',
        icon: <Database className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'backup' }),
      },
    ]

    nodes.forEach((n) => {
      base.push({
        id: `node-${n.id}`,
        group: '服务器',
        label: n.name,
        sublabel: `${n.region_code || 'AUTO'} · ${n.public_host || n.public_ipv4 || '未绑定地址'} · ${n.online ? '在线' : '离线'}`,
        keywords: `${n.name} ${n.group_name} ${n.region_code} ${n.public_host} ${n.public_ipv4} server node`,
        icon: <Server className="w-4 h-4" />,
        run: () => go({ nav: 'servers' }),
      })
    })

    inbounds.forEach((inb) => {
      base.push({
        id: `inb-${inb.ID}`,
        group: '代理节点',
        label: inb.Name || inb.Tag,
        sublabel: `${inb.Protocol.toUpperCase()} :${inb.ListenPort} · ${inb.TLSMode}`,
        keywords: `${inb.Name} ${inb.Tag} ${inb.Protocol} ${inb.ListenPort} ${inb.SNIOrDomain}`,
        icon: <Radio className="w-4 h-4" />,
        run: () => go({ nav: 'nodes' }),
      })
    })

    users.forEach((u) => {
      base.push({
        id: `user-${u.id}`,
        group: '好友用户',
        label: u.username + (u.nickname ? ` (${u.nickname})` : ''),
        sublabel: `${u.plan_name || '无套餐'} · ${u.enabled ? '正常' : '已停用'}`,
        keywords: `${u.username} ${u.nickname} ${u.remark} ${u.plan_name} user`,
        icon: <Users className="w-4 h-4" />,
        run: () => go({ nav: 'users' }),
      })
    })

    plans.forEach((p) => {
      base.push({
        id: `plan-${p.ID}`,
        group: '套餐',
        label: p.Name,
        sublabel: p.Description || '查看套餐限速与配额策略',
        keywords: `${p.Name} ${p.Description} plan`,
        icon: <Package className="w-4 h-4" />,
        run: () => go({ nav: 'plans' }),
      })
    })

    return base
  }, [nodes, inbounds, users, plans, dark, onClose, onNavigate, onToggleNight])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return allItems.slice(0, 14)
    const terms = q.split(/\s+/).filter(Boolean)
    return allItems
      .filter((item) => {
        const hay = `${item.label} ${item.sublabel || ''} ${item.group} ${item.keywords}`.toLowerCase()
        return terms.every((t) => hay.includes(t))
      })
      .slice(0, 20)
  }, [allItems, query])

  useEffect(() => {
    setActiveIdx(0)
  }, [query])

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        onClose()
      } else if (e.key === 'ArrowDown') {
        e.preventDefault()
        setActiveIdx((i) => (filtered.length > 0 ? (i + 1) % filtered.length : 0))
      } else if (e.key === 'ArrowUp') {
        e.preventDefault()
        setActiveIdx((i) => (filtered.length > 0 ? (i - 1 + filtered.length) % filtered.length : 0))
      } else if (e.key === 'Enter' && filtered[activeIdx]) {
        e.preventDefault()
        filtered[activeIdx].run()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, filtered, activeIdx, onClose])

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-[100] flex items-start justify-center pt-[12vh] px-4 bg-black/45 backdrop-blur-sm"
      role="dialog"
      aria-modal="true"
      data-command-palette="true"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose()
      }}
    >
      <div
        className="m-card w-full max-w-xl overflow-hidden shadow-2xl border"
        style={{ borderColor: 'var(--m-border)' }}
        onMouseDown={(e) => e.stopPropagation()}
      >
        <div
          className="flex items-center gap-2.5 px-4 py-3 border-b"
          style={{ borderColor: 'var(--m-border)' }}
        >
          <Search className="w-4 h-4 m-muted shrink-0" />
          <input
            ref={inputRef}
            data-command-palette-input="true"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="快速跳转页面、设置项、服务器、节点或用户... (Esc 关闭)"
            className="w-full bg-transparent outline-none text-sm"
          />
          <button
            type="button"
            onClick={onClose}
            className="p-1 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>

        <div className="max-h-[55vh] overflow-y-auto p-2 space-y-1">
          {filtered.length === 0 ? (
            <div className="py-10 text-center text-xs m-muted">未找到匹配的页面、资源或操作</div>
          ) : (
            filtered.map((item, idx) => {
              const active = idx === activeIdx
              return (
                <button
                  key={item.id}
                  type="button"
                  data-command-item={item.id}
                  onMouseEnter={() => setActiveIdx(idx)}
                  onClick={() => item.run()}
                  className={`w-full flex items-center justify-between gap-3 px-3 py-2.5 rounded-xl text-left transition cursor-pointer ${
                    active ? 'm-cocoa shadow-sm' : 'hover:opacity-85'
                  }`}
                >
                  <div className="flex items-center gap-3 min-w-0">
                    <span className={active ? 'opacity-95' : 'm-muted'}>{item.icon}</span>
                    <div className="min-w-0">
                      <div className="text-xs font-semibold truncate">{item.label}</div>
                      {item.sublabel && (
                        <div className={`text-[11px] truncate ${active ? 'opacity-80' : 'm-muted'}`}>
                          {item.sublabel}
                        </div>
                      )}
                    </div>
                  </div>
                  <div className="flex items-center gap-2 shrink-0">
                    <span
                      className={`text-[10px] px-2 py-0.5 rounded-full ${
                        active ? 'bg-white/20' : 'm-subtle m-muted'
                      }`}
                    >
                      {item.group}
                    </span>
                    {active && <CornerDownLeft className="w-3.5 h-3.5 opacity-80" />}
                  </div>
                </button>
              )
            })
          )}
        </div>

        <div
          className="px-4 py-2 border-t flex items-center justify-between text-[11px] m-muted"
          style={{ borderColor: 'var(--m-border)' }}
        >
          <span>↑↓ 方向键选择 · Enter 立即跳转</span>
          <span className="font-mono">Ctrl+K / ⌘K</span>
        </div>
      </div>
    </div>
  )
}
