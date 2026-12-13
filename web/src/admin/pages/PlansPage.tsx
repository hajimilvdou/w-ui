import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Check,
  Edit3,
  Package,
  Plus,
  Search,
  Trash2,
  X,
} from 'lucide-react'
import { apiFetch, formatBytes } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { CardGridSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { clearSwrCache, fetchSwr, readSwrCache } from '@shared/swrCache'
import { PlanModel, SubTemplateModel, ToastFn } from '../types'
import { changedFields, planCount, PlanCountError, planCountFields, planLimitDraft, planLimitFields, type PlanCountDraft } from './planLimits'
import { nodeRepairFields, planNodeDraft, planNodeFields, planNodeSummary, planPolicyView, setNodeMultiplier, validPlanCatalog } from './planNodes'
import type { CatalogNodeItem, NodeOverrideItem, PlanCatalog } from './planNodes'

interface AutoThrottleRule {
  threshold_mbps: number
  duration_sec: number
  limit_mbps: number
  penalty_min: number
}

interface ForwardQuotaSpec {
  enabled: boolean
  max_rules: number
  max_entry_ports: number
  speed_limit_mbps: number
  max_conns: number
  allowed_chain_ids: number[]
}

type SectionID = 'basic' | 'template' | 'cycle' | 'limits' | 'forward' | 'nodes'

const CALC_MODE_OPTIONS = [
  { value: 'both', label: '双向 (上行 + 下行)', description: '标准双向统计：上传与下载流量合并计入用户额度' },
  { value: 'double_2x', label: '双向双倍 (×2)', description: '双向模式下用户流量按 2 倍计费（适用于高成本双倍计费线路）' },
  { value: 'down_only', label: '单向 (仅计下行)', description: '仅统计下载流量，上传不计入用户额度' },
  { value: 'up_only', label: '单向 (仅计上行)', description: '仅统计上传流量，下载不计入用户额度' },
]

const EXPIRE_ACTION_OPTIONS = [
  { value: 'disable', label: '到期后停用', description: '到达过期时间立即阻断连接并暂停订阅' },
  { value: 'throttle', label: '到期后保留启用状态', description: '过期后暂停代理访问，保留账号启用状态，续期后恢复' },
  { value: 'auto_renew', label: '到期后自动续期重置', description: '到期自动顺延一个计量周期并清零已用流量' },
]

const OVER_LIMIT_OPTIONS = [
  { value: 'reject_new', label: '拒绝新连接', description: '超限时拒绝新入站会话，保留已有连接' },
  { value: 'kick_oldest', label: '踢掉最早连接', description: '允许新设备接入并断开最早的旧会话' },
  { value: 'warn_only', label: '仅告警不阻断', description: '仅在控制台仪表盘记录超限告警' },
]

const CLIENT_TEMPLATE_ROWS = [
  {
    key: 'clash',
    title: 'Clash / mihomo',
    ext: '.yaml',
    badge: '',
    desc: 'Clash Verge、mihomo、Stash 等使用 YAML 的客户端',
  },
  {
    key: 'singbox',
    title: 'sing-box',
    ext: '.json',
    badge: '',
    desc: 'sing-box、SFA / SFI / SFM / SFT',
  },
  {
    key: 'surge',
    title: 'Surge',
    ext: '.conf',
    badge: '',
    desc: 'Surge iOS / Mac 原生托管配置',
  },
  {
    key: 'loon',
    title: 'Loon',
    ext: '',
    badge: '兼容映射',
    desc: '仅在自动识别出可用配置格式时套用，不生成 .lcf 文件',
  },
  {
    key: 'quantumultx',
    title: 'Quantumult X',
    ext: '',
    badge: '兼容映射',
    desc: '仅在自动识别出可用配置格式时套用，不生成 .qx 文件',
  },
] as const

function safeParseJSON<T>(raw: string | undefined, fallback: T): T {
  if (!raw) return fallback
  try {
    return JSON.parse(raw) ?? fallback
  } catch {
    return fallback
  }
}

function calcModeShort(mode?: string) {
  if (mode === 'double_2x') return '双向×2'
  if (mode === 'down_only') return '仅下行'
  if (mode === 'up_only') return '仅上行'
  return '双向'
}

export const PlansPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const cachedCat = readSwrCache<PlanCatalog>('./api/plans/catalog')
  const [plans, setPlans] = useState<PlanModel[]>(() => readSwrCache<PlanModel[]>('./api/plans') || [])
  const [templates, setTemplates] = useState<SubTemplateModel[]>(() => readSwrCache<SubTemplateModel[]>('./api/templates') || [])
  const [catalog, setCatalog] = useState<PlanCatalog>(() => validPlanCatalog(cachedCat) ? cachedCat : { nodes: [], chains: [] })
  const { nodes: catalogNodes, chains } = catalog
  const catalogKeys = useMemo(() => new Set(catalogNodes.map((node) => node.key)), [catalogNodes])
  const [phase, setPhase] = useState<'loading' | 'ready' | 'failed'>('loading')
  const [editing, setEditing] = useState<PlanModel | null>(null)
  const [creating, setCreating] = useState(false)
  const activeLoad = useRef<AbortController | null>(null)

  // --- 缓存仅供展示，套餐、模板、目录全部刷新成功后再允许编辑 ---
  const load = async () => {
    activeLoad.current?.abort()
    const controller = new AbortController()
    activeLoad.current = controller
    const { signal } = controller
    setPhase('loading')
    try {
      const [ps, ts, cat] = await Promise.all([
        fetchSwr<PlanModel[]>('./api/plans', { signal }),
        fetchSwr<SubTemplateModel[]>('./api/templates', { signal }),
        fetchSwr<PlanCatalog>('./api/plans/catalog', { signal }),
      ])
      if (signal.aborted) return
      if (!Array.isArray(ps) || !Array.isArray(ts) || !validPlanCatalog(cat)) throw new Error('套餐数据不完整')
      setPlans(ps)
      setTemplates(ts)
      setCatalog(cat)
      setPhase('ready')
    } catch (err: any) {
      if (signal.aborted) return
      setPhase('failed')
      notify(err.message, 'err')
    }
  }

  useEffect(() => {
    void load()
    return () => activeLoad.current?.abort()
  }, [])

  const deletePlan = async (p: PlanModel) => {
    if (!(await confirm({ title: '删除套餐', message: `确认删除套餐「${p.Name}」？`, confirmLabel: '确认删除', danger: true }))) return
    try {
      const reply = await apiFetch<{ ok: boolean }>(`./api/plans/${p.ID}`, { method: 'DELETE' })
      if (reply?.ok !== true) throw new Error('未收到套餐删除确认，请刷新核对')
      clearSwrCache(['./api/plans'])
      notify('套餐已删除')
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="text-sm font-semibold">套餐模板管理</div>
          <div className="text-xs m-muted">
            统一配置流量额度与统计方式、分客户端订阅模板、周期与重置策略、限速/连接/自动降速规则、转发额度及精细化节点倍率权限
          </div>
        </div>
        <button
          type="button"
          data-plan-create="true"
          disabled={phase !== 'ready'}
          onClick={() => setCreating(true)}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium cursor-pointer disabled:opacity-50 disabled:cursor-wait"
        >
          <Plus className="w-3.5 h-3.5" />
          新建套餐模板
        </button>
      </div>

      {phase === 'failed' && (
        <div role="alert" className="m-card p-4 flex flex-wrap items-center justify-between gap-3 text-xs">
          <span>套餐或节点目录未能完整加载。请重新加载后再编辑。</span>
          <button type="button" className="m-cocoa px-3 py-1.5 rounded-full" onClick={load}>重新加载</button>
        </div>
      )}
      {phase === 'loading' && plans.length === 0 ? (
        <CardGridSkeleton count={3} cols={3} />
      ) : (
      <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
        {plans.length === 0 ? (
          phase === 'ready' && <div className="col-span-full m-card p-12 text-center text-xs m-muted">
            尚未创建任何套餐，点击「新建套餐模板」开始配置
          </div>
        ) : (
          plans.map((p) => {
            const { tags, overrides, issue } = planPolicyView(p)
            const fq = safeParseJSON<ForwardQuotaSpec>(p.ForwardQuotaJSON, {
              enabled: false,
              max_rules: 0,
              max_entry_ports: 0,
              speed_limit_mbps: 0,
              max_conns: 0,
              allowed_chain_ids: [],
            })
            const rules = safeParseJSON<AutoThrottleRule[]>(p.AutoThrottleRulesJSON, [])
            const { explicitNodes, selectedCount } = planNodeSummary(overrides, tags, catalogNodes, catalogKeys)

            return (
              <div key={p.ID} className="m-card p-5 space-y-3 flex flex-col justify-between">
                <div className="space-y-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <Package className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                      <div className="min-w-0">
                        <div className="text-sm font-semibold truncate">{p.Name}</div>
                        <div className="text-[11px] m-muted truncate">{p.Description || '标准拼车套餐模板'}</div>
                      </div>
                    </div>
                    <div className="flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        data-plan-edit={p.ID}
                        disabled={phase !== 'ready'}
                        onClick={() => setEditing(p)}
                        className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer disabled:opacity-50"
                        title="编辑套餐模板"
                      >
                        <Edit3 className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        onClick={() => deletePlan(p)}
                        disabled={phase !== 'ready'}
                        className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                        title="删除套餐"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>

                  <div className="rounded-xl m-subtle p-3 grid grid-cols-2 gap-2.5 text-[11px]">
                    <div>
                      <div className="m-muted">流量额度 ({calcModeShort(p.TrafficCalcMode)})</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {p.TrafficLimitBytes > 0 ? formatBytes(p.TrafficLimitBytes) : '不限流量'}
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">限速策略</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {p.SpeedLimitKbps > 0 ? `${p.SpeedLimitKbps / 1000} Mbps` : '不限速'}
                        {rules.length > 0 && <span className="ml-1 text-[10px] m-muted">+{rules.length} 规则</span>}
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">连接 / 在线 IP</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {p.MaxConnections || '∞'} 连 / {p.MaxOnlineIPs || '∞'} IP
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">周期与重置</div>
                      <div className="font-medium mt-0.5 truncate">
                        {p.DefaultExpireDays > 0 ? `${p.DefaultExpireDays}天` : '永久'} ·{' '}
                        {p.MonthlyResetEnabled === false
                          ? '不重置'
                          : p.ResetMode === 'bind_date'
                            ? '绑定日'
                            : `每月${p.ResetDay}日`}
                      </div>
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-center gap-1.5 pt-1">
                  {issue ? (
                    <button type="button" disabled={phase !== 'ready'} onClick={() => setEditing(p)}
                      className="px-2.5 py-1 rounded-lg text-xs m-amber-pill font-medium disabled:opacity-50">
                      {issue}异常 · 查看修复
                    </button>
                  ) : (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-teal-pill font-medium">
                      节点 {selectedCount} / {catalogNodes.length}
                    </span>
                  )}
                  {fq.enabled && (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-medium">
                      转发 {fq.max_rules} 条 · {(fq.allowed_chain_ids || []).length} 链
                    </span>
                  )}
                  {!explicitNodes && tags.length > 0 &&
                    tags.map((t) => (
                      <span key={t} className="px-2 py-0.5 rounded-full text-[10px] m-violet-pill">
                        标签: {t}
                      </span>
                    ))}
                </div>
              </div>
            )
          })
        )}
      </div>
      )}

      {(creating || editing) && (
        <PlanEditorModal
          plan={editing}
          templates={templates}
          catalogNodes={catalogNodes}
          chains={chains}
          notify={notify}
          onClose={() => {
            setCreating(false)
            setEditing(null)
          }}
          onSaved={() => {
            setCreating(false)
            setEditing(null)
            clearSwrCache(['./api/plans', './api/users'])
            load()
          }}
        />
      )}
    </div>
  )
}

const ToggleSwitch: React.FC<{ checked: boolean; onChange: (v: boolean) => void; ariaLabel?: string }> = ({
  checked,
  onChange,
  ariaLabel,
}) => (
  <button
    type="button"
    role="switch"
    aria-checked={checked}
    aria-label={ariaLabel}
    onClick={() => onChange(!checked)}
    className="relative inline-flex h-5 w-9 items-center rounded-full transition-colors cursor-pointer shrink-0 border m-border"
    style={{ background: checked ? 'var(--m-rose)' : 'var(--m-subtle-2, var(--m-border))' }}
  >
    <span
      className="inline-block h-3.5 w-3.5 rounded-full transition-transform shadow-sm"
      style={{
        background: checked ? 'var(--m-rose-fg, #ffffff)' : 'var(--m-card)',
        transform: checked ? 'translateX(17px)' : 'translateX(2px)',
      }}
    />
  </button>
)

interface PlanDraft extends PlanCountDraft {
  name: string
  desc: string
  quotaGB: string
  calcMode: string
  clientTemplates: Record<string, number>
  defaultTplID: number
  expireAction: string
  speedMbps: string
  overLimitAction: string
  autoThrottleRules: AutoThrottleRule[]
  forwardQuota: ForwardQuotaSpec
  usePlanNodeNames: boolean
  explicitNodeSelection: boolean
  selectedKeys: string[]
  nodeItems: Record<string, NodeOverrideItem>
  repairing: boolean
}

function buildInitialDraft(plan: PlanModel | null, catalogNodes: CatalogNodeItem[]): PlanDraft {
  const clientTemplates = safeParseJSON<Record<string, number>>(plan?.ClientTemplatesJSON, {})
  const autoThrottleRules = safeParseJSON<AutoThrottleRule[]>(plan?.AutoThrottleRulesJSON, [])
  const forwardQuota = safeParseJSON<ForwardQuotaSpec>(plan?.ForwardQuotaJSON, {
    enabled: false,
    max_rules: 1,
    max_entry_ports: 0,
    speed_limit_mbps: 0,
    max_conns: 0,
    allowed_chain_ids: [],
  })
  const { overrides, tags } = planPolicyView(plan)
  return {
    name: plan?.Name || '',
    desc: plan?.Description || '',
    ...(plan ? planLimitDraft(plan.TrafficLimitBytes, plan.SpeedLimitKbps) : { quotaGB: '300', speedMbps: '0' }),
    calcMode: plan?.TrafficCalcMode || 'both',
    clientTemplates,
    defaultTplID: plan?.DefaultTemplateID || 0,
    expireDays: String(plan?.DefaultExpireDays ?? 30),
    monthlyResetEnabled: plan ? plan.MonthlyResetEnabled !== false : true,
    resetMode: plan?.ResetMode || 'fixed_day',
    resetDay: String(plan?.ResetDay || 1),
    expireAction: plan?.ExpireAction || 'disable',
    maxConns: String(plan?.MaxConnections ?? 0),
    maxIPs: String(plan?.MaxOnlineIPs ?? 0),
    overLimitAction: plan?.OverLimitAction || 'reject_new',
    autoThrottleRules,
    forwardQuota: {
      enabled: Boolean(forwardQuota.enabled),
      max_rules: Number(forwardQuota.max_rules) || 0,
      max_entry_ports: Number(forwardQuota.max_entry_ports) || 0,
      speed_limit_mbps: Number(forwardQuota.speed_limit_mbps) || 0,
      max_conns: Number(forwardQuota.max_conns) || 0,
      allowed_chain_ids: Array.isArray(forwardQuota.allowed_chain_ids) ? forwardQuota.allowed_chain_ids : [],
    },
    usePlanNodeNames: Boolean(plan?.UsePlanNodeNames),
    ...planNodeDraft(overrides, tags, catalogNodes),
    repairing: false,
  }
}

const PlanEditorModal: React.FC<{
  plan: PlanModel | null
  templates: SubTemplateModel[]
  catalogNodes: CatalogNodeItem[]
  chains: PlanCatalog['chains']
  notify: ToastFn
  onClose: () => void
  onSaved: () => void
}> = ({ plan, templates, catalogNodes, chains, notify, onClose, onSaved }) => {
  const confirm = useConfirm()
  const [initialDraft] = useState(() => buildInitialDraft(plan, catalogNodes))
  const [draft, setDraft] = useState<PlanDraft>(initialDraft)
  const { issue, replaceSelection } = useMemo(() => planPolicyView(plan), [plan])
  const [section, setSection] = useState<SectionID>(issue ? 'nodes' : 'basic')
  const [saving, setSaving] = useState(false)
  const writing = useRef(false)

  // Node tab local UI state
  const [nodeSearch, setNodeSearch] = useState('')
  const [nodeGroupFilter, setNodeGroupFilter] = useState('ALL')
  const [sortMode, setSortMode] = useState(false)

  const patch = (partial: Partial<PlanDraft>) => setDraft((prev) => ({ ...prev, ...partial }))

  // Compute dirty sections for left sidebar dots & footer indicator
  const dirtySections = useMemo(() => {
    const out: Record<SectionID, boolean> = {
      basic:
        draft.name !== initialDraft.name ||
        draft.desc !== initialDraft.desc ||
        draft.quotaGB !== initialDraft.quotaGB ||
        draft.calcMode !== initialDraft.calcMode,
      template:
        JSON.stringify(draft.clientTemplates) !== JSON.stringify(initialDraft.clientTemplates) ||
        draft.defaultTplID !== initialDraft.defaultTplID,
      cycle:
        draft.expireDays !== initialDraft.expireDays ||
        draft.monthlyResetEnabled !== initialDraft.monthlyResetEnabled ||
        draft.resetMode !== initialDraft.resetMode ||
        (draft.monthlyResetEnabled && draft.resetMode === 'fixed_day' && draft.resetDay !== initialDraft.resetDay) ||
        draft.expireAction !== initialDraft.expireAction,
      limits:
        draft.speedMbps !== initialDraft.speedMbps ||
        draft.maxConns !== initialDraft.maxConns ||
        draft.maxIPs !== initialDraft.maxIPs ||
        draft.overLimitAction !== initialDraft.overLimitAction ||
        JSON.stringify(draft.autoThrottleRules) !== JSON.stringify(initialDraft.autoThrottleRules),
      forward: JSON.stringify(draft.forwardQuota) !== JSON.stringify(initialDraft.forwardQuota),
      nodes:
        draft.repairing ||
        draft.usePlanNodeNames !== initialDraft.usePlanNodeNames ||
        draft.explicitNodeSelection !== initialDraft.explicitNodeSelection ||
        JSON.stringify(draft.selectedKeys) !== JSON.stringify(initialDraft.selectedKeys) ||
        JSON.stringify(draft.nodeItems) !== JSON.stringify(initialDraft.nodeItems),
    }
    return out
  }, [draft, initialDraft])

  const dirtyLabels = useMemo(() => {
    const names: Record<SectionID, string> = {
      basic: '基本信息',
      template: '订阅模板',
      cycle: '周期与到期',
      limits: '限速与连接',
      forward: '转发额度',
      nodes: '节点',
    }
    return (Object.keys(dirtySections) as SectionID[]).filter((k) => dirtySections[k]).map((k) => names[k])
  }, [dirtySections])

  const handleClose = async () => {
    if (writing.current) return
    if (
      dirtyLabels.length > 0 &&
      !(await confirm({
        title: '放弃未保存的改动？',
        message: `当前有未保存的改动（${dirtyLabels.join('、')}），确认放弃并关闭？`,
        confirmLabel: '放弃并关闭',
        danger: true,
      }))
    ) {
      return
    }
    onClose()
  }

  const assignedTplCount = Object.values(draft.clientTemplates).filter((v) => Number(v) > 0).length
  const selection = useMemo(() => new Set(draft.selectedKeys), [draft.selectedKeys])
  const availableCount = useMemo(() => catalogNodes.filter((n) => selection.has(n.key)).length, [catalogNodes, selection])
  const missingCount = selection.size - availableCount
  const allSelected = availableCount === catalogNodes.length
  const expireLabel = EXPIRE_ACTION_OPTIONS.find(option => option.value === draft.expireAction)?.label ?? '未知到期策略'
  const expireDays = planCount(draft.expireDays)
  const maxConns = planCount(draft.maxConns)
  const maxIPs = planCount(draft.maxIPs)
  const resetDay = planCount(draft.resetDay)
  const resetLabel = !draft.monthlyResetEnabled
    ? '不按月重置'
    : draft.resetMode === 'bind_date'
      ? '按绑定日重置'
      : resetDay && resetDay <= 31 ? `每月 ${resetDay} 日重置` : '重置日待填写'

  const sections: Array<{ id: SectionID; label: string; sub: string; badge?: string }> = [
    {
      id: 'basic',
      label: '基本信息',
      sub: `${draft.name || '未命名'} · ${!draft.quotaGB ? '额度待填写' : Number(draft.quotaGB) === 0 ? '不限' : `${draft.quotaGB} GB`} · ${calcModeShort(draft.calcMode)}`,
    },
    {
      id: 'template',
      label: '订阅模板',
      sub: assignedTplCount > 0 ? `已定制 ${assignedTplCount} 类客户端模板` : '全部跟随系统默认',
    },
    {
      id: 'cycle',
      label: '周期与到期',
      sub: `${expireDays === null ? '有效期待填写' : expireDays === 0 ? '永久' : `${expireDays} 天`} · ${resetLabel} · ${expireLabel}`,
    },
    {
      id: 'limits',
      label: '限速与连接',
      sub: [
        !draft.speedMbps ? '限速待填写' : Number(draft.speedMbps) === 0 ? '不限速' : `${draft.speedMbps}M`,
        maxConns === null ? '连接数待填写' : maxConns === 0 ? '连接不限' : `${maxConns}连接`,
        maxIPs === null ? 'IP 数待填写' : maxIPs === 0 ? 'IP 不限' : `${maxIPs} IP`,
      ].join(' · '),
    },
    {
      id: 'forward',
      label: '转发额度',
      badge: 'Pro',
      sub: draft.forwardQuota.enabled
        ? `${draft.forwardQuota.max_rules} 条 · ${draft.forwardQuota.allowed_chain_ids.length} 条链`
        : '不含转发功能',
    },
    {
      id: 'nodes',
      label: '节点',
      sub: issue && !draft.repairing ? '权限异常，待修复' : `${availableCount} / ${catalogNodes.length} 个节点`,
    },
  ]

  // Node tab ordered catalog + filtering
  const nodeGroups = useMemo(() => {
    const s = new Set<string>()
    catalogNodes.forEach((n) => s.add(n.group || '默认'))
    return ['ALL', ...Array.from(s)]
  }, [catalogNodes])

  const orderedCatalog = useMemo(() => {
    const orderIdx = new Map<string, number>()
    draft.selectedKeys.forEach((k, i) => orderIdx.set(k, i))
    return [...catalogNodes].sort((a, b) => {
      const ia = orderIdx.has(a.key) ? orderIdx.get(a.key)! : 999999
      const ib = orderIdx.has(b.key) ? orderIdx.get(b.key)! : 999999
      return ia - ib
    })
  }, [catalogNodes, draft.selectedKeys])

  const filteredCatalog = useMemo(() => {
    const q = nodeSearch.trim().toLowerCase()
    return orderedCatalog.filter((n) => {
      if (nodeGroupFilter !== 'ALL' && (n.group || '默认') !== nodeGroupFilter) return false
      if (q && !n.name.toLowerCase().includes(q) && !n.protocol.toLowerCase().includes(q) && !n.server_name.toLowerCase().includes(q)) {
        return false
      }
      return true
    })
  }, [orderedCatalog, nodeSearch, nodeGroupFilter])

  const toggleNodeKey = (key: string) => {
    const exists = selection.has(key)
    const next = exists ? draft.selectedKeys.filter((k) => k !== key) : [...draft.selectedKeys, key]
    patch({ explicitNodeSelection: true, selectedKeys: next })
  }

  const moveSelectedKey = (key: string, dir: -1 | 1) => {
    const visibleSelected = filteredCatalog.map((n) => n.key).filter((k) => selection.has(k))
    const visIdx = visibleSelected.indexOf(key)
    if (visIdx < 0) return
    const visTarget = visIdx + dir
    if (visTarget < 0 || visTarget >= visibleSelected.length) return
    const swapKey = visibleSelected[visTarget]
    const idxA = draft.selectedKeys.indexOf(key)
    const idxB = draft.selectedKeys.indexOf(swapKey)
    if (idxA < 0 || idxB < 0) return
    const next = [...draft.selectedKeys]
    next[idxA] = swapKey
    next[idxB] = key
    patch({ explicitNodeSelection: true, selectedKeys: next })
  }

  const updateNodeItem = (key: string, partial: Partial<NodeOverrideItem>) => {
    patch({
      nodeItems: {
        ...draft.nodeItems,
        [key]: {
          ...(draft.nodeItems[key] || {}),
          ...partial,
        },
      },
    })
  }

  // --- 只对比草稿与打开时的快照，目录变化不能改写套餐权限 ---
  const planFields = (draft: PlanDraft) => {
    const cleanClientTpls: Record<string, number> = {}
    Object.entries(draft.clientTemplates).forEach(([k, v]) => {
      if (Number(v) > 0) cleanClientTpls[k] = Number(v)
    })

    return {
      Name: draft.name.trim(),
      Description: draft.desc.trim(),
      TrafficCalcMode: draft.calcMode,
      MonthlyResetEnabled: draft.monthlyResetEnabled,
      ResetMode: draft.resetMode,
      ExpireAction: draft.expireAction,
      OverLimitAction: draft.overLimitAction,
      AutoThrottleRulesJSON: JSON.stringify(draft.autoThrottleRules),
      ForwardQuotaJSON: JSON.stringify(draft.forwardQuota),
      UsePlanNodeNames: draft.usePlanNodeNames,
      DefaultTemplateID: Number(draft.defaultTplID) || 0,
      ClientTemplatesJSON: JSON.stringify(cleanClientTpls),
      NodeTagsJSON: plan?.NodeTagsJSON ?? '[]',
      NodeOverridesJSON: JSON.stringify(planNodeFields(draft)),
    }
  }

  const save = async () => {
    if (writing.current) return
    if (!draft.name.trim()) {
      setSection('basic')
      notify('套餐名称不能为空', 'err')
      return
    }
    writing.current = true
    setSaving(true)
    try {
      const fields = planFields(draft)
      const payload = {
        ...(plan ? changedFields(fields, planFields(initialDraft)) : fields),
        ...planCountFields(draft, plan ? initialDraft : undefined),
        ...planLimitFields(draft, plan ? initialDraft : undefined),
        ...(plan ? nodeRepairFields(plan, draft, draft.repairing) : {}),
      }
      const body = JSON.stringify(payload)
      if (body === '{}') {
        notify('当前套餐没有待保存的修改')
        return
      }
      if (draft.repairing && !(await confirm({
        title: '确认修复套餐节点权限？',
        message: `保存后按手选列表授权，可用节点 ${availableCount} 个${missingCount ? `，另有 ${missingCount} 个暂不可用` : ''}。此改动将影响套餐内所有用户。`,
        confirmLabel: '确认修复',
        danger: true,
      }))) return
      const reply = await apiFetch<{ ID?: number; ok?: boolean }>(plan ? `./api/plans/${plan.ID}` : './api/plans', {
        method: plan ? 'PUT' : 'POST',
        headers: draft.repairing ? { 'If-Match': JSON.stringify(plan?.NodeRepairVersion) } : undefined,
        body,
      })
      const confirmed = plan ? reply?.ok === true : Number.isSafeInteger(reply?.ID) && (reply.ID ?? 0) > 0
      if (!confirmed) {
        throw new Error('未收到套餐保存确认，请刷新核对')
      }
      notify(draft.repairing ? '套餐节点权限已修复' : plan ? '套餐模板已保存' : '套餐模板创建成功')
      onSaved()
    } catch (err: any) {
      if (err instanceof PlanCountError) setSection(err.section)
      notify(err.message, 'err')
    } finally {
      writing.current = false
      setSaving(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 bg-black/50 backdrop-blur-[2px] flex items-center justify-center p-3 sm:p-5">
      <div
        data-plan-editor-modal="true"
        inert={saving}
        className="m-card w-full max-w-5xl h-[min(86vh,760px)] flex flex-col overflow-hidden"
      >
        {/* Top Modal Header */}
        <div className="px-6 py-4 border-b m-border flex items-center justify-between shrink-0">
          <div>
            <div className="text-base font-bold tracking-tight">
              {plan ? '编辑套餐模板' : '新建套餐模板'}
            </div>
            <div className="text-xs m-muted mt-0.5">
              {plan ? `修改套餐模板配置 · ${plan.Name}` : '创建可复用的流量、模板、周期、流控、转发与节点权限套餐'}
            </div>
          </div>
          <button
            type="button"
            onClick={handleClose}
            className="p-1.5 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Main 2-Column Body */}
        <div className="flex-1 min-h-0 grid grid-cols-1 md:grid-cols-12 overflow-hidden text-[13px]">
          {/* Left 6-Section Sidebar */}
          <aside className="md:col-span-3 border-b md:border-b-0 md:border-r m-border p-3 flex md:flex-col gap-1 overflow-x-auto md:overflow-y-auto no-scrollbar shrink-0">
            {sections.map((s) => {
              const active = section === s.id
              const dirty = dirtySections[s.id]
              return (
                <button
                  key={s.id}
                  type="button"
                  data-plan-section={s.id}
                  onClick={() => setSection(s.id)}
                  className={`relative text-left pl-3.5 pr-3 py-2.5 rounded-xl transition cursor-pointer shrink-0 md:shrink min-w-[130px] md:min-w-0 ${
                    active ? 'm-subtle font-semibold' : 'hover:opacity-85'
                  }`}
                >
                  {active && (
                    <span
                      className="absolute left-1 top-2.5 bottom-2.5 w-[3px] rounded-full"
                      style={{ background: 'var(--m-cocoa)' }}
                    />
                  )}
                  <div className="flex items-center gap-1.5">
                    <span className={active ? '' : 'opacity-85'}>{s.label}</span>
                    {dirty && (
                      <span
                        className="w-1.5 h-1.5 rounded-full shrink-0"
                        style={{ background: 'var(--m-rose)' }}
                      />
                    )}
                    {s.badge && (
                      <span className="px-1.5 py-0.2 rounded text-[9px] font-mono m-subtle m-muted border m-border">
                        {s.badge}
                      </span>
                    )}
                  </div>
                  <div className="text-[10px] m-muted mt-0.5 truncate">{s.sub}</div>
                </button>
              )
            })}
          </aside>

          {/* Right Form Content Area */}
          <div
            data-plan-right-col="true"
            className="md:col-span-9 p-5 sm:p-6 overflow-y-auto no-scrollbar space-y-5 min-h-[430px]"
          >
            {/* ==================== 1. BASIC INFO ==================== */}
            {section === 'basic' && (
              <div className="space-y-4">
                <div className="text-sm font-bold">基本信息</div>

                <div>
                  <label className="block font-medium mb-1.5">套餐名称 *</label>
                  <input
                    data-plan-name-input="true"
                    className="m-input w-full"
                    value={draft.name}
                    onChange={(e) => patch({ name: e.target.value })}
                    placeholder="如: vmiss / 好友拼车 300G"
                  />
                </div>

                <div>
                  <label className="block font-medium mb-1.5">描述</label>
                  <textarea
                    rows={3}
                    className="m-input w-full"
                    value={draft.desc}
                    onChange={(e) => patch({ desc: e.target.value })}
                    placeholder="套餐说明（可选）"
                  />
                </div>

                <div>
                  <label className="block font-medium mb-1.5">流量额度 (GB) *</label>
                  <input
                    type="number"
                    min={0}
                    className="m-input w-full font-mono"
                    step="any"
                    value={draft.quotaGB}
                    onChange={(e) => patch({ quotaGB: e.target.value })}
                  />
                  <div className="text-[11px] m-muted mt-1">填 0 表示不限制月流量额度</div>
                </div>

                <div>
                  <label className="block font-medium mb-1.5">流量统计方式</label>
                  <SkinSelect
                    testId="plan-calc-mode"
                    className="w-full"
                    value={draft.calcMode}
                    onChange={(v) => patch({ calcMode: v })}
                    options={CALC_MODE_OPTIONS}
                  />
                  <div className="text-[11px] m-muted mt-1">
                    {CALC_MODE_OPTIONS.find((o) => o.value === draft.calcMode)?.description}
                  </div>
                </div>
              </div>
            )}

            {/* ==================== 2. SUBSCRIPTION TEMPLATES ==================== */}
            {section === 'template' && (
              <div className="space-y-4">
                <div>
                  <div className="text-sm font-bold">订阅模板</div>
                  <div className="text-[11px] m-muted mt-0.5">
                    订阅链接指定的格式优先，未指定时根据客户端自动识别。Base64 纯链接不使用分流模板。
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="text-xs font-medium">套餐默认模板</div>
                  <SkinSelect
                    testId="plan-tpl-default"
                    className="w-full"
                    value={draft.defaultTplID}
                    onChange={(v) => patch({ defaultTplID: Number(v) || 0 })}
                    options={[
                      { value: 0, label: '按客户端类型自动选择' },
                      ...templates.map((t) => ({ value: t.ID, label: t.Name, badge: t.ClientFamily || 'clash' })),
                    ]}
                  />
                </div>

                <div className="rounded-2xl border m-border divide-y divide-[var(--m-border)] overflow-hidden">
                  {CLIENT_TEMPLATE_ROWS.map((row) => {
                    const currentVal = draft.clientTemplates[row.key] || 0
                    const matching = templates.filter((t) => (t.ClientFamily?.trim().toLowerCase() || 'clash') === row.key)
                    const opts = [
                      { value: 0, label: '跟随套餐默认模板' },
                      ...matching.map((t) => ({
                        value: t.ID,
                        label: t.Name,
                        badge: t.ClientFamily || 'clash',
                      })),
                      ...templates
                        .filter((t) => !matching.some((m) => m.ID === t.ID))
                        .map((t) => ({
                          value: t.ID,
                          label: `${t.Name} (通用转化)`,
                          badge: t.ClientFamily || 'clash',
                        })),
                    ]
                    return (
                      <div
                        key={row.key}
                        className="p-3.5 flex flex-col sm:flex-row sm:items-center justify-between gap-3"
                      >
                        <div className="min-w-0 sm:w-5/12">
                          <div className="flex items-center gap-1.5">
                            <span className="font-semibold">{row.title}</span>
                            {row.badge && (
                              <span className="px-1.5 py-0.2 rounded text-[9px] font-semibold m-rose-pill">
                                {row.badge}
                              </span>
                            )}
                            <span className="font-mono text-[10px] m-muted">{row.ext}</span>
                          </div>
                          <div className="text-[11px] m-muted mt-0.5">{row.desc}</div>
                        </div>
                        <div className="sm:w-7/12 space-y-1">
                          <SkinSelect
                            testId={`plan-tpl-${row.key}`}
                            className="w-full"
                            value={currentVal}
                            onChange={(v) =>
                              patch({
                                clientTemplates: {
                                  ...draft.clientTemplates,
                                  [row.key]: Number(v) || 0,
                                },
                              })
                            }
                            options={opts}
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>

                <div className="p-3.5 rounded-2xl m-subtle border m-border space-y-1.5">
                  <div className="text-[11px] font-semibold">选用顺序</div>
                  <div className="flex flex-wrap items-center gap-1.5 text-[10px] m-muted">
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      用户指定的同类型模板
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      套餐的客户端专用模板
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      套餐默认模板
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      同类型最早的模板
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      模板库最早的模板
                    </span>
                  </div>
                </div>
              </div>
            )}

            {/* ==================== 3. CYCLE & EXPIRY ==================== */}
            {section === 'cycle' && (
              <div className="space-y-4">
                <div className="text-sm font-bold">周期与到期</div>

                <div>
                  <label className="block font-medium mb-1.5">默认有效期 (天) *</label>
                  <input
                    type="number"
                    min={0}
                    className="m-input w-full font-mono"
                    value={draft.expireDays}
                    onChange={(e) => patch({ expireDays: e.target.value })}
                  />
                  <div className="text-[11px] m-muted mt-1">新用户默认继承此天数，填 0 表示永久。已有用户的到期时间保持不变。</div>
                </div>

                <div className="p-4 rounded-2xl border m-border space-y-3.5">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <div className="font-semibold">按月重置套餐流量</div>
                      <div className="text-[11px] m-muted mt-0.5">
                        开启后，绑定此套餐的用户每月自动开始一个新的流量周期。
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={draft.monthlyResetEnabled}
                      onChange={(v) => patch({ monthlyResetEnabled: v })}
                      ariaLabel="按月重置套餐流量"
                    />
                  </div>

                  {draft.monthlyResetEnabled && (
                    <div className="space-y-3 pt-2 border-t m-border">
                      <label className="flex items-start gap-2.5 cursor-pointer">
                        <input
                          type="radio"
                          name="plan-reset-mode"
                          checked={draft.resetMode === 'bind_date'}
                          onChange={() => patch({ resetMode: 'bind_date' })}
                          className="mt-0.5"
                        />
                        <div>
                          <div className="font-medium">按绑定日期重置</div>
                          <div className="text-[11px] m-muted">
                            按账号开通时的 UTC 日期重置，更换套餐不会改变开通日。
                          </div>
                        </div>
                      </label>

                      <label className="flex items-start gap-2.5 cursor-pointer">
                        <input
                          type="radio"
                          name="plan-reset-mode"
                          checked={draft.resetMode !== 'bind_date'}
                          onChange={() => patch({ resetMode: 'fixed_day' })}
                          className="mt-0.5"
                        />
                        <div>
                          <div className="font-medium">固定每月同一天重置</div>
                          <div className="text-[11px] m-muted">新绑定的用户都在下面指定的日期重置。</div>
                        </div>
                      </label>

                      {draft.resetMode !== 'bind_date' && (
                        <div className="pl-6 space-y-1">
                          <label className="block font-medium">每月重置日期</label>
                          <input
                            type="number"
                            min={1}
                            max={31}
                            className="m-input w-full font-mono"
                            value={draft.resetDay}
                            onChange={(e) => patch({ resetDay: e.target.value })}
                          />
                          <div className="text-[10px] m-muted leading-relaxed">
                            范围 1–31；当月没有该日期时，在当月最后一天重置。修改日期后，仍按此套餐重置的已绑定用户会一并按新日期执行。
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                <div className="p-4 rounded-2xl border m-border space-y-2">
                  <label className="block font-semibold">到期处理</label>
                  <SkinSelect
                    testId="plan-expire-action"
                    className="w-full"
                    value={draft.expireAction}
                    onChange={(v) => patch({ expireAction: v })}
                    options={EXPIRE_ACTION_OPTIONS}
                  />
                  {draft.expireAction === 'auto_renew' && expireDays === 0 && (
                    <p className="text-[11px] m-muted">永久用户没有到期日。单独设置了到期日的用户到期后自动续期 30 天并清零已用流量。</p>
                  )}
                </div>
              </div>
            )}

            {/* ==================== 4. SPEED & CONNECTIONS ==================== */}
            {section === 'limits' && (
              <div className="space-y-4">
                <div className="text-sm font-bold">限速与连接</div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <label className="block font-medium mb-1">限速 (Mbps)</label>
                    <input
                      type="number"
                      min={0}
                      className="m-input w-full font-mono"
                      step="0.001"
                      value={draft.speedMbps}
                      onChange={(e) => patch({ speedMbps: e.target.value })}
                      placeholder="0 表示不限速"
                    />
                    <div className="text-[10px] m-muted mt-1">
                      每用户最大速率。换算：8 Mbps ≈ 1 MB/s，100 Mbps ≈ 12.5 MB/s，0 表示不限速。
                    </div>
                  </div>

                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <label className="font-medium">连接数限制</label>
                      <span className="px-1.5 py-0.2 rounded text-[9px] font-mono m-subtle m-muted border m-border">
                        Pro
                      </span>
                    </div>
                    <input
                      type="number"
                      min={0}
                      className="m-input w-full font-mono"
                      value={draft.maxConns}
                      onChange={(e) => patch({ maxConns: e.target.value })}
                      placeholder="0 表示不限制"
                    />
                    <div className="text-[10px] m-muted mt-1">
                      每用户最大并发连接数，0 表示不限制（并发连接数远大于设备数，建议 ≥ 100）。
                    </div>
                  </div>

                  <div>
                    <label className="block font-medium mb-1">同时在线 IP 数</label>
                    <input
                      type="number"
                      min={0}
                      className="m-input w-full font-mono"
                      value={draft.maxIPs}
                      onChange={(e) => patch({ maxIPs: e.target.value })}
                      placeholder="0 = 不限制"
                    />
                    <div className="text-[10px] m-muted mt-1">0 = 不限。每台服务器按 60 秒滑动窗口各自统计。</div>
                  </div>

                  <div>
                    <label className="block font-medium mb-1">超限时</label>
                    <SkinSelect
                      testId="plan-over-limit-action"
                      className="w-full"
                      disabled={maxConns === 0 && maxIPs === 0}
                      value={draft.overLimitAction}
                      onChange={(v) => patch({ overLimitAction: v })}
                      options={OVER_LIMIT_OPTIONS}
                    />
                    <div className="text-[10px] m-muted mt-1">连接数与在线 IP 上限均为 0 (不限) 时此选项不生效。</div>
                  </div>
                </div>

                {/* Auto Throttle Rules */}
                <div className="p-4 rounded-2xl border m-border space-y-3">
                  <div className="flex items-start justify-between gap-2">
                    <div>
                      <div className="font-semibold">自动限速规则</div>
                      <div className="text-[11px] m-muted mt-0.5">
                        用户速度持续达到阈值后自动降速一段时间，到期自动恢复原本限速值。
                      </div>
                    </div>
                    <button
                      type="button"
                      data-add-throttle-rule="true"
                      onClick={() =>
                        patch({
                          autoThrottleRules: [
                            ...draft.autoThrottleRules,
                            { threshold_mbps: 100, duration_sec: 30, limit_mbps: 20, penalty_min: 10 },
                          ],
                        })
                      }
                      className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium inline-flex items-center gap-1 cursor-pointer hover:opacity-85 shrink-0"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      添加规则
                    </button>
                  </div>

                  {draft.autoThrottleRules.length === 0 ? (
                    <div className="p-5 rounded-xl border border-dashed m-border text-center m-muted text-[11px]">
                      暂无规则。不配置 = 不自动限速。
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {draft.autoThrottleRules.map((rule, idx) => (
                        <div
                          key={idx}
                          className="p-3 rounded-xl m-subtle border m-border flex flex-wrap items-center gap-2 text-[11px]"
                        >
                          <span className="m-muted">速率 ≥</span>
                          <input
                            type="number"
                            min={1}
                            className="m-input w-20 font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={rule.threshold_mbps}
                            onChange={(e) => {
                              const next = [...draft.autoThrottleRules]
                              next[idx] = { ...rule, threshold_mbps: Math.max(1, Number(e.target.value)) }
                              patch({ autoThrottleRules: next })
                            }}
                          />
                          <span className="m-muted">Mbps 持续</span>
                          <input
                            type="number"
                            min={5}
                            className="m-input w-16 font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={rule.duration_sec}
                            onChange={(e) => {
                              const next = [...draft.autoThrottleRules]
                              next[idx] = { ...rule, duration_sec: Math.max(5, Number(e.target.value)) }
                              patch({ autoThrottleRules: next })
                            }}
                          />
                          <span className="m-muted">秒 → 降速至</span>
                          <input
                            type="number"
                            min={1}
                            className="m-input w-20 font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={rule.limit_mbps}
                            onChange={(e) => {
                              const next = [...draft.autoThrottleRules]
                              next[idx] = { ...rule, limit_mbps: Math.max(1, Number(e.target.value)) }
                              patch({ autoThrottleRules: next })
                            }}
                          />
                          <span className="m-muted">Mbps 持续</span>
                          <input
                            type="number"
                            min={1}
                            className="m-input w-16 font-mono"
                            style={{ background: 'var(--m-card)' }}
                            value={rule.penalty_min}
                            onChange={(e) => {
                              const next = [...draft.autoThrottleRules]
                              next[idx] = { ...rule, penalty_min: Math.max(1, Number(e.target.value)) }
                              patch({ autoThrottleRules: next })
                            }}
                          />
                          <span className="m-muted">分钟</span>
                          <button
                            type="button"
                            onClick={() =>
                              patch({
                                autoThrottleRules: draft.autoThrottleRules.filter((_, i) => i !== idx),
                              })
                            }
                            className="ml-auto p-1 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                          </button>
                        </div>
                      ))}
                    </div>
                  )}

                  <ul className="text-[10px] m-muted list-disc pl-4 space-y-0.5">
                    <li>限速状态仅存在于 Agent 内存中，Agent 重启后正在生效的惩罚会立即失效并重新开始判定。</li>
                    <li>判定精度受上报周期限制，建议持续时长 ≥ 5 秒。</li>
                  </ul>
                </div>
              </div>
            )}

            {/* ==================== 5. FORWARD QUOTA ==================== */}
            {section === 'forward' && (
              <div className="space-y-4">
                <div className="flex items-center gap-2">
                  <span className="text-sm font-bold">转发额度</span>
                  <span className="px-1.5 py-0.5 rounded text-[10px] font-mono m-subtle m-muted border m-border">
                    Pro
                  </span>
                </div>

                <div className="p-4 rounded-2xl border m-border space-y-4">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <div className="font-semibold">转发配额</div>
                      <div className="text-[11px] m-muted mt-0.5">
                        开启后本套餐用户可使用下方勾选的链式转发通道并按配额限制规则数与速率。
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={draft.forwardQuota.enabled}
                      onChange={(v) =>
                        patch({
                          forwardQuota: {
                            ...draft.forwardQuota,
                            enabled: v,
                            max_rules: v && draft.forwardQuota.max_rules === 0 ? 1 : draft.forwardQuota.max_rules,
                          },
                        })
                      }
                      ariaLabel="启用转发配额"
                    />
                  </div>

                  {draft.forwardQuota.enabled && (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5 pt-2 border-t m-border">
                      <div>
                        <label className="block m-muted mb-1">转发规则数 (0=不开放)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          value={draft.forwardQuota.max_rules}
                          onChange={(e) =>
                            patch({
                              forwardQuota: { ...draft.forwardQuota, max_rules: Math.max(0, Number(e.target.value)) },
                            })
                          }
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">入口端口数 (0=不限)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          value={draft.forwardQuota.max_entry_ports}
                          onChange={(e) =>
                            patch({
                              forwardQuota: {
                                ...draft.forwardQuota,
                                max_entry_ports: Math.max(0, Number(e.target.value)),
                              },
                            })
                          }
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">转发限速 Mbps (0=不限)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          value={draft.forwardQuota.speed_limit_mbps}
                          onChange={(e) =>
                            patch({
                              forwardQuota: {
                                ...draft.forwardQuota,
                                speed_limit_mbps: Math.max(0, Number(e.target.value)),
                              },
                            })
                          }
                        />
                      </div>
                      <div>
                        <label className="block m-muted mb-1">转发连接数 (0=不限)</label>
                        <input
                          type="number"
                          min={0}
                          className="m-input w-full font-mono"
                          value={draft.forwardQuota.max_conns}
                          onChange={(e) =>
                            patch({
                              forwardQuota: { ...draft.forwardQuota, max_conns: Math.max(0, Number(e.target.value)) },
                            })
                          }
                        />
                      </div>
                    </div>
                  )}
                </div>

                <div className="space-y-2.5">
                  <div className="flex items-center justify-between">
                    <span className="font-semibold">允许使用的转发链</span>
                    <span className="font-mono m-muted">
                      {draft.forwardQuota.allowed_chain_ids.length}/{chains.length}
                    </span>
                  </div>
                  {chains.length === 0 ? (
                    <div className="p-4 rounded-2xl m-subtle border m-border text-[11px] m-muted">
                      还没有转发链。先到「转发管理」建一条，再回来分配给套餐。不勾选 = 一条都不给。
                    </div>
                  ) : (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      {chains.map((ch) => {
                        const checked = draft.forwardQuota.allowed_chain_ids.includes(ch.ID)
                        return (
                          <button
                            key={ch.ID}
                            type="button"
                            onClick={() => {
                              const ids = checked
                                ? draft.forwardQuota.allowed_chain_ids.filter((id) => id !== ch.ID)
                                : [...draft.forwardQuota.allowed_chain_ids, ch.ID]
                              patch({ forwardQuota: { ...draft.forwardQuota, allowed_chain_ids: ids } })
                            }}
                            className="p-3 rounded-xl border text-left flex items-center justify-between gap-2 cursor-pointer transition"
                            style={{
                              background: checked ? 'var(--m-subtle)' : 'transparent',
                              borderColor: checked ? 'var(--m-cocoa)' : 'var(--m-border)',
                            }}
                          >
                            <div className="min-w-0">
                              <div className="font-semibold truncate">{ch.Name}</div>
                              <div className="text-[10px] m-muted font-mono">
                                {ch.ChainType} · {ch.DeliveryMode === 'client_dialer' ? '客户端接力' : '服务端隐形合成'}
                              </div>
                            </div>
                            <span
                              className="w-4 h-4 rounded flex items-center justify-center shrink-0 border"
                              style={{
                                background: checked ? 'var(--m-cocoa)' : 'transparent',
                                color: checked ? 'var(--m-cocoa-fg)' : 'transparent',
                                borderColor: checked ? 'var(--m-cocoa)' : 'var(--m-border)',
                              }}
                            >
                              <Check className="w-3 h-3" />
                            </span>
                          </button>
                        )
                      })}
                    </div>
                  )}
                </div>
              </div>
            )}

            {/* ==================== 6. NODES PERMISSION & OVERRIDES ==================== */}
            {section === 'nodes' && (
              <>
                {issue && (
                  <div className="m-amber-pill rounded-xl p-3 mb-3 space-y-1.5 text-xs" role="alert">
                    <div className="font-semibold">{issue}异常，当前套餐无法使用节点。</div>
                    <p>{replaceSelection ? '请重新选择允许使用的节点。未勾选时不授权任何节点。' : '修复将清空损坏的标签，保留原手选列表及节点设置。'}</p>
                    {plan?.InvalidNodeOverrides && <p>损坏的选择规则及其中的别名、倍率等设置将被替换。</p>}
                    {!draft.repairing && (
                      <button type="button" className="underline font-medium" onClick={() => patch({ repairing: true })}>
                        开始修复
                      </button>
                    )}
                  </div>
                )}
              <fieldset className="space-y-3.5 min-w-0 disabled:opacity-60" disabled={Boolean(issue && !draft.repairing)}>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="text-sm font-bold">节点</div>
                  <div className="flex flex-wrap items-center gap-3">
                    <label className="inline-flex items-center gap-2 cursor-pointer">
                      <ToggleSwitch
                        checked={draft.usePlanNodeNames}
                        onChange={(v) => patch({ usePlanNodeNames: v })}
                        ariaLabel="启用套餐内节点名称覆写"
                      />
                      <span className="font-medium">套餐内节点名称</span>
                    </label>
                    <span className="font-mono m-muted">
                      {availableCount}/{catalogNodes.length}
                    </span>
                    <button
                      type="button"
                      onClick={() => {
                        if (allSelected) {
                          patch({ explicitNodeSelection: true, selectedKeys: [] })
                        } else {
                          patch({ explicitNodeSelection: true, selectedKeys: [...new Set([...selection, ...catalogNodes.map((n) => n.key)])] })
                        }
                      }}
                      className="px-2.5 py-1 rounded-lg m-subtle border m-border font-medium cursor-pointer hover:opacity-85"
                    >
                      {allSelected ? '全不选' : '全选'}
                    </button>
                  </div>
                </div>

                {missingCount > 0 && (
                  <div className="m-subtle p-3 rounded-xl text-xs flex flex-wrap items-center justify-between gap-2">
                    <span>另有 {missingCount} 个已选节点暂不在目录中，保存时会保留。全不选会一并移除。</span>
                    <button type="button" className="underline" onClick={() => {
                      const current = new Set(catalogNodes.map((n) => n.key))
                      patch({ selectedKeys: draft.selectedKeys.filter((key) => current.has(key)) })
                    }}>移除不可用节点</button>
                  </div>
                )}

                {/* Search + Selected Count + Sort Mode */}
                <div className="flex flex-wrap items-center gap-2">
                  <div className="relative flex-1 min-w-[200px]">
                    <Search className="w-3.5 h-3.5 m-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
                    <input
                      className="m-input w-full pl-8"
                      value={nodeSearch}
                      onChange={(e) => setNodeSearch(e.target.value)}
                      placeholder="搜索节点名称或协议..."
                    />
                  </div>
                  <span className="px-3 py-1.5 rounded-xl m-subtle border m-border font-medium">
                    已选 {availableCount}
                  </span>
                  <button
                    type="button"
                    onClick={() => setSortMode((v) => !v)}
                    className={`px-3 py-1.5 rounded-xl border font-medium inline-flex items-center gap-1.5 cursor-pointer transition ${
                      sortMode ? 'm-cocoa border-transparent' : 'm-subtle m-border'
                    }`}
                  >
                    <ArrowUpDown className="w-3.5 h-3.5" />
                    排序模式
                  </button>
                </div>

                {/* Group Filter Chips */}
                <div className="flex flex-wrap items-center gap-1.5">
                  {nodeGroups.map((g) => {
                    const active = nodeGroupFilter === g
                    return (
                      <button
                        key={g}
                        type="button"
                        onClick={() => setNodeGroupFilter(g)}
                        className={`px-3 py-1 rounded-full text-[11px] font-medium cursor-pointer transition ${
                          active ? 'm-cocoa' : 'm-subtle m-muted hover:opacity-85'
                        }`}
                      >
                        {g === 'ALL' ? '全部' : g}
                      </button>
                    )
                  })}
                </div>

                <div className="text-[11px] m-muted space-y-1">
                  <p>倍率留空沿用服务器设置，填 0 表示免费。外部节点的倍率仅用于订阅展示。</p>
                  <p>节点级限速、连接数和流量额度目前仅保存设置，实际执行用户和套餐的整体限制。</p>
                </div>
                <div className="rounded-2xl border m-border overflow-x-auto">
                  <table className="w-full text-[11px] min-w-[620px]">
                    <thead>
                      <tr className="border-b m-border m-muted text-left" style={{ background: 'var(--m-subtle)' }}>
                        <th className="py-2 px-3 font-medium">
                          {draft.usePlanNodeNames ? '套餐内节点名称 (留空用原名)' : '原节点名称'}
                        </th>
                        <th className="py-2 px-2 font-medium w-24">倍率</th>
                        <th className="py-2 px-2 font-medium w-24">限速 Mbps</th>
                        <th className="py-2 px-2 font-medium w-20">连接数</th>
                        <th className="py-2 px-2 font-medium w-28">节点流量 (GB)</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--m-border)]">
                      {filteredCatalog.length === 0 ? (
                        <tr>
                          <td colSpan={5} className="py-8 text-center m-muted">
                            没有匹配的节点，请先在「节点管理」创建或导入节点
                          </td>
                        </tr>
                      ) : (
                        filteredCatalog.map((item) => {
                          const selected = selection.has(item.key)
                          const ov = draft.nodeItems[item.key] || {}
                          return (
                            <tr
                              key={item.key}
                              style={selected ? { background: 'color-mix(in srgb, var(--m-rose) 6%, transparent)' } : undefined}
                            >
                              <td className="py-2 px-3">
                                <div className="flex items-center gap-2">
                                  {sortMode && selected && (
                                    <div className="inline-flex flex-col gap-0.5 shrink-0">
                                      <button
                                        type="button"
                                        onClick={() => moveSelectedKey(item.key, -1)}
                                        className="p-0.5 rounded m-subtle hover:opacity-80 cursor-pointer"
                                        title="上移"
                                      >
                                        <ArrowUp className="w-2.5 h-2.5" />
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => moveSelectedKey(item.key, 1)}
                                        className="p-0.5 rounded m-subtle hover:opacity-80 cursor-pointer"
                                        title="下移"
                                      >
                                        <ArrowDown className="w-2.5 h-2.5" />
                                      </button>
                                    </div>
                                  )}
                                  <button
                                    type="button"
                                    onClick={() => toggleNodeKey(item.key)}
                                    className="w-4 h-4 rounded-full flex items-center justify-center shrink-0 border cursor-pointer"
                                    style={{
                                      background: selected ? 'var(--m-rose)' : 'transparent',
                                      color: selected ? 'var(--m-rose-fg, #fff)' : 'transparent',
                                      borderColor: selected ? 'var(--m-rose)' : 'var(--m-border)',
                                    }}
                                  >
                                    <Check className="w-2.5 h-2.5" />
                                  </button>
                                  <span
                                    className={`px-1.5 py-0.2 rounded text-[9px] font-semibold shrink-0 ${
                                      item.source === 'self' ? 'm-rose-pill' : 'm-amber-pill'
                                    }`}
                                  >
                                    {item.source === 'self' ? '自建' : '外链'}
                                  </span>
                                  <span className="px-1.5 py-0.2 rounded text-[9px] font-mono m-violet-pill shrink-0">
                                    {item.protocol}
                                  </span>
                                  <div className="min-w-0 flex-1">
                                    {draft.usePlanNodeNames ? (
                                      <input
                                        className="m-input w-full py-1 px-2 text-[11px]"
                                        value={ov.alias ?? ''}
                                        placeholder={item.name}
                                        onChange={(e) => updateNodeItem(item.key, { alias: e.target.value })}
                                      />
                                    ) : (
                                      <span className="font-medium truncate block">{item.name}</span>
                                    )}
                                  </div>
                                </div>
                              </td>
                              <td className="py-2 px-2">
                                <div className="flex items-center gap-1">
                                  <input
                                    type="number"
                                    step="any"
                                    min="0"
                                    className="m-input w-16 py-1 px-2 text-center font-mono text-[11px]"
                                    value={ov.multiplier ?? ''}
                                    placeholder={String(item.multiplier)}
                                    aria-label={`${item.name} 倍率，默认 ${item.multiplier}`}
                                    onChange={(e) => {
                                      const { value, validity } = e.currentTarget
                                      if (validity.badInput) return
                                      patch({ nodeItems: setNodeMultiplier(draft.nodeItems, item.key, value) })
                                    }}
                                  />
                                  <span className="m-muted font-mono">×</span>
                                </div>
                              </td>
                              <td className="py-2 px-2">
                                <input
                                  type="number"
                                  min="0"
                                  className="m-input w-20 py-1 px-2 text-center font-mono text-[11px]"
                                  value={ov.speed_mbps || ''}
                                  placeholder="∞"
                                  onChange={(e) =>
                                    updateNodeItem(item.key, { speed_mbps: Math.max(0, Number(e.target.value) || 0) })
                                  }
                                />
                              </td>
                              <td className="py-2 px-2">
                                <input
                                  type="number"
                                  min="0"
                                  className="m-input w-16 py-1 px-2 text-center font-mono text-[11px]"
                                  value={ov.max_conns || ''}
                                  placeholder="∞"
                                  onChange={(e) =>
                                    updateNodeItem(item.key, { max_conns: Math.max(0, Number(e.target.value) || 0) })
                                  }
                                />
                              </td>
                              <td className="py-2 px-2">
                                <input
                                  type="number"
                                  min="0"
                                  className="m-input w-24 py-1 px-2 text-center font-mono text-[11px]"
                                  value={ov.quota_gb || ''}
                                  placeholder="∞"
                                  onChange={(e) =>
                                    updateNodeItem(item.key, { quota_gb: Math.max(0, Number(e.target.value) || 0) })
                                  }
                                />
                              </td>
                            </tr>
                          )
                        })
                      )}
                    </tbody>
                  </table>
                </div>
                <div className="text-[11px] m-muted">
                  自建节点与外部节点可以混排，排序模式决定订阅下发顺序。
                </div>
              </fieldset>
              </>
            )}
          </div>
        </div>

        {/* Bottom Sticky Footer matching Screenshot 3–8 */}
        <div className="px-6 py-3.5 border-t m-border flex flex-wrap items-center justify-between gap-2 text-xs shrink-0">
          <div className="m-muted text-[11px]">
            {dirtyLabels.length === 0 ? '没有未保存的改动' : `未保存: ${dirtyLabels.join('、')}`}
          </div>
          <div className="flex items-center gap-2">
            {dirtyLabels.length > 0 && (
              <button
                type="button"
                onClick={() => setDraft(initialDraft)}
                className="px-3.5 py-1.5 rounded-xl m-muted hover:opacity-80 cursor-pointer"
              >
                撤销
              </button>
            )}
            <button
              type="button"
              onClick={handleClose}
              className="px-4 py-1.5 rounded-xl m-subtle border m-border font-medium cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={saving}
              data-plan-save="true"
              onClick={save}
              className="px-5 py-1.5 rounded-xl m-cocoa font-semibold cursor-pointer disabled:opacity-50"
            >
              {saving ? '保存中...' : draft.repairing ? '保存并修复' : '保存'}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}
