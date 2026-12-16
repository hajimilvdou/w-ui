import { tr } from '../../shared/language.ts'
import { useOwner } from '@admin/adminRole'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  Bell,
  CornerDownLeft,
  Database,
  Moon,
  Package,
  Palette,
  Radio,
  Search,
  Server,
  Settings,
  Shield,
  Sliders,
  Sparkles,
  Sun,
  Users,
  X,
} from 'lucide-react'
import { NAV_GROUPS } from '../navigation'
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
  const owner = useOwner()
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
      ...NAV_GROUPS.flatMap(({ label: group, items }) => items.map(({ id, label, Icon, sublabel, keywords }) => ({
        id: `nav-${id}`,
        group,
        label, sublabel, keywords,
        icon: <Icon className="w-4 h-4" />,
        run: () => go({ nav: id }),
      }))),
      {
        id: 'nav-drool',
        group: tr('快捷操作', 'Quick actions'),
        label: tr('快速开通', 'Quick setup'),
        sublabel: tr('给自己或亲友开通订阅', 'Create subscriptions for yourself or others'),
        keywords: tr('drool wizard guide 流口水 向导 新手', 'drool wizard guide setup beginner'),
        icon: <Sparkles className="w-4 h-4" />,
        run: () => go({ nav: 'traffic', drool: true }),
      },
      {
        id: 'act-night',
        group: tr('快捷操作', 'Quick actions'),
        label: dark ? tr('切换至日间浅色模式', 'Switch to light mode') : tr('切换至夜间深色模式', 'Switch to dark mode'),
        sublabel: tr('即时切换当前皮肤的日夜主题', 'Toggle light and dark modes for this theme'),
        keywords: tr('dark light night theme 夜间 日间 深色 浅色', 'dark light night theme day'),
        icon: dark ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />,
        run: () => {
          onToggleNight()
          onClose()
        },
      },
      {
        id: 'set-probe',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 探针设置', 'Settings · Monitoring'),
        sublabel: tr('探针显示项、三网目标、流量与价值配置', 'Probe display, network targets, traffic and cost'),
        keywords: tr('settings probe 探针 延迟 价值', 'settings probe monitoring latency cost'),
        icon: <Settings className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'probe' }),
      },
      {
        id: 'set-skins',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 皮肤外观', 'Settings · Appearance'),
        sublabel: tr('8 套匠心皮肤与自定义探针皮肤包', 'Eight built-in themes and custom monitoring themes'),
        keywords: tr('settings skins theme 皮肤 主题 外观', 'settings skins theme appearance'),
        icon: <Palette className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'skins' }),
      },
      {
        id: 'set-alerts',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 通知告警', 'Settings · Alerts'),
        sublabel: tr('节点离线、资源过载与订阅到期/配额告警', 'Offline nodes, high resource usage, subscription expiry and quotas'),
        keywords: tr('settings alerts notify telegram 告警 通知 到期 配额', 'settings alerts notify telegram expiration quota'),
        icon: <Bell className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'alerts' }),
      },
      {
        id: 'set-security',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 安全设置与审计日志', 'Settings · Security and audit logs'),
        sublabel: tr('修改管理员密码、踢出所有会话、操作审计日志', 'Change admin password, end all sessions and review activity'),
        keywords: tr('settings security password audit session 安全 密码 审计 会话', 'settings security password audit session'),
        icon: <Shield className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'security' }),
      },
      {
        id: 'set-sub',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 订阅设置', 'Settings · Subscriptions'),
        sublabel: tr('全局订阅开关、浏览器拦截与过滤正则', 'Enable subscriptions, block browsers and filter with regular expressions'),
        keywords: tr('settings subscription 订阅 编译', 'settings subscription compilation'),
        icon: <Sliders className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'sub' }),
      },
      {
        id: 'set-backup',
        group: tr('系统设置', 'Settings'),
        label: tr('设置 · 数据备份与在线恢复', 'Settings · Backup and restore'),
        sublabel: tr('定时备份、迁移到新机或恢复数据库', 'Schedule backups, move to a new server or restore the database'),
        keywords: tr('settings backup restore sqlite 备份 恢复 迁移', 'settings backup restore sqlite migration'),
        icon: <Database className="w-4 h-4" />,
        run: () => go({ nav: 'settings', settingsTab: 'backup' }),
      },
    ]

    nodes.forEach((n) => {
      base.push({
        id: `node-${n.id}`,
        group: tr('服务器', 'Servers'),
        label: n.name,
        sublabel: `${n.region_code || 'AUTO'} · ${n.public_host || n.public_ipv4 || tr('未绑定地址', 'No address assigned')} · ${n.online ? tr('在线', 'Online') : tr('离线', 'Offline')}`,
        keywords: `${n.name} ${n.group_name} ${n.region_code} ${n.public_host} ${n.public_ipv4} server node`,
        icon: <Server className="w-4 h-4" />,
        run: () => go({ nav: 'servers' }),
      })
    })

    inbounds.forEach((inb) => {
      base.push({
        id: `inb-${inb.ID}`,
        group: tr('代理节点', 'Proxy node'),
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
        group: tr('好友用户', 'User'),
        label: u.username + (u.nickname ? ` (${u.nickname})` : ''),
        sublabel: `${u.plan_name || tr('无套餐', 'No plan')} · ${u.enabled ? tr('正常', 'Normal') : tr('已停用', 'Disabled')}`,
        keywords: `${u.username} ${u.nickname} ${u.remark} ${u.plan_name} user`,
        icon: <Users className="w-4 h-4" />,
        run: () => go({ nav: 'users' }),
      })
    })

    plans.forEach((p) => {
      base.push({
        id: `plan-${p.ID}`,
        group: tr('套餐', 'Plans'),
        label: p.Name,
        sublabel: p.Description || tr('查看套餐限速与配额策略', 'View plan speed limits and quotas'),
        keywords: `${p.Name} ${p.Description} plan`,
        icon: <Package className="w-4 h-4" />,
        run: () => go({ nav: 'plans' }),
      })
    })

    if (owner) return base
    return base.filter(item => item.group !== tr('系统设置', 'Settings') && item.id !== 'nav-certs')
      .map(item => item.id === 'nav-settings' ? { ...item, label: tr('账号安全', 'Account security'), sublabel: tr('修改密码与二步验证', 'Change password and two-step verification') } : item)
  }, [owner, nodes, inbounds, users, plans, dark, onClose, onNavigate, onToggleNight])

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
            placeholder={tr('快速跳转页面、设置项、服务器、节点或用户... (Esc 关闭)', 'Find pages, settings, servers, nodes or users… (Esc to close)')}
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
            <div className="py-10 text-center text-xs m-muted">{tr('未找到匹配的页面、资源或操作', 'No matching pages, resources or actions')}</div>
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
          <span>{tr('↑↓ 方向键选择 · Enter 立即跳转', '↑↓ to select · Enter to open')}</span>
          <span className="font-mono">Ctrl+K / ⌘K</span>
        </div>
      </div>
    </div>
  )
}
