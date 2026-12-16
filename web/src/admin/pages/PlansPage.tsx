import { tr } from '../../shared/language.ts'
import { lineSummary, type PlanImpact } from '@shared/SubscriptionAvailability'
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
import { ApiHTTPError, apiFetch, calcModeShort, formatBytes, formatLimitSpeed } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { CardGridSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { clearSwrCache, fetchSwr, readSwrCache } from '@shared/swrCache'
import { PlanModel, SubTemplateModel, ToastFn } from '../types'
import { changedFields, planCount, PlanInputError, planCountFields, planLimitDraft, planLimitFields, type PlanCountDraft } from './planLimits'
import {
  canonicalClientTemplateKey, forwardInputs, forwardSelection, parsePlanClientTemplates, planExtraFields,
  readForwardQuota, readPlanExtras, serializePlanClientTemplates, throttleInputs, type PlanExtras,
} from './planExtras'
import {
  NodeInputError, nodeEditHeaders, nodeNumberFields, nodeRepairFields, nodeSelectionChange,
  planNodeDraft, planNodeFields, planNodeSelection, planNodeSummary, planPolicyView, validPlanCatalog,
} from './planNodes'
import type { CatalogNodeItem, NodeOverrideDraft, PlanCatalog } from './planNodes'

type SectionID = 'basic' | 'template' | 'cycle' | 'limits' | 'forward' | 'nodes'

const CALC_MODE_OPTIONS = [
  { value: 'both', label: tr('双向 (上行 + 下行)', 'Both (upload + download)'), description: tr('标准双向统计：上传与下载流量合并计入用户额度', 'Both uploads and downloads count toward the user\'s allowance') },
  { value: 'double_2x', label: tr('双向双倍 (×2)', 'Both at double rate (×2)'), description: tr('双向模式下用户流量按 2 倍计费（适用于高成本双倍计费线路）', 'Count twice the uploaded and downloaded data for high-cost routes') },
  { value: 'down_only', label: tr('单向 (仅计下行)', 'Downloads only'), description: tr('仅统计下载流量，上传不计入用户额度', 'Only downloads count toward the user\'s allowance') },
  { value: 'up_only', label: tr('单向 (仅计上行)', 'Uploads only'), description: tr('仅统计上传流量，下载不计入用户额度', 'Only uploads count toward the user\'s allowance') },
]

const EXPIRE_ACTION_OPTIONS = [
  { value: 'disable', label: tr('到期后停用', 'Disable on expiry'), description: tr('到达过期时间立即阻断连接并暂停订阅', 'Block connections and pause subscriptions immediately on expiry') },
  { value: 'throttle', label: tr('到期后保留启用状态', 'Keep account enabled on expiry'), description: tr('过期后暂停代理访问，保留账号启用状态，续期后恢复', 'Pause proxy access on expiry while keeping the account enabled. Renewal restores access.') },
  { value: 'auto_renew', label: tr('到期后自动续期重置', 'Auto-renew and reset on expiry'), description: tr('从巡检处理时起按套餐默认天数续期，并清零已用流量', 'Renew for the plan\'s default term from the next scheduled check and reset data usage') },
]

const OVER_LIMIT_OPTIONS = [
  { value: 'reject_new', label: tr('拒绝新连接', 'Reject new connections'), description: tr('超限时拒绝新入站会话，保留已有连接', 'Reject new inbound sessions at the limit and keep existing connections') },
  { value: 'kick_oldest', label: tr('踢掉最早连接', 'Disconnect oldest'), description: tr('允许新设备接入并断开最早的旧会话', 'Allow the new device and end the oldest session') },
  { value: 'warn_only', label: tr('允许超限', 'Allow over limit'), description: tr('连接数或在线 IP 超限时仍允许接入，当前版本不会生成超限告警', 'Allow connections even if connection or IP limits are exceeded. This version doesn\'t send alerts for excess use.') },
]

const CLIENT_TEMPLATE_ROWS = [
  {
    key: 'clash',
    title: 'Clash / mihomo',
    ext: '.yaml',
    badge: '',
    desc: tr('Clash Verge、mihomo、Stash 等使用 YAML 的客户端', 'YAML clients such as Clash Verge, mihomo and Stash'),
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
    desc: tr('Surge iOS / Mac 原生托管配置', 'Native managed profiles for Surge on iOS / Mac'),
  },
  {
    key: 'loon',
    title: 'Loon',
    ext: '',
    badge: tr('兼容映射', 'Compatibility mapping'),
    desc: tr('仅在自动识别出可用配置格式时套用，不生成 .lcf 文件', 'Applied only when a supported format is detected. No .lcf file is created.'),
  },
  {
    key: 'quantumultx',
    title: 'Quantumult X',
    ext: '',
    badge: tr('兼容映射', 'Compatibility mapping'),
    desc: tr('仅在自动识别出可用配置格式时套用，不生成 .qx 文件', 'Applied only when a supported format is detected. No .qx file is created.'),
  },
] as const

export const PlansPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const cachedCat = readSwrCache<PlanCatalog>('./api/plans/catalog')
  const [plans, setPlans] = useState<PlanModel[]>(() => readSwrCache<PlanModel[]>('./api/plans') || [])
  const [templates, setTemplates] = useState<SubTemplateModel[]>(() => readSwrCache<SubTemplateModel[]>('./api/templates') || [])
  const [catalog, setCatalog] = useState<PlanCatalog>(() => validPlanCatalog(cachedCat) ? cachedCat : { nodes: [], chains: [] })
  const { nodes: catalogNodes, chains } = catalog
  const catalogIndex = useMemo(() => new Map(catalogNodes.map(node => [node.key, node])), [catalogNodes])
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
      if (!Array.isArray(ps) || !Array.isArray(ts) || !validPlanCatalog(cat)) throw new Error(tr('套餐数据不完整', 'Incomplete plan data'))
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
    if (!(await confirm({ title: tr('删除套餐', 'Delete plan'), message: tr('确认删除套餐「{0}」？', 'Delete plan “{0}”?', p.Name), confirmLabel: tr('确认删除', 'Delete'), danger: true }))) return
    try {
      const reply = await apiFetch<{ ok: boolean }>(`./api/plans/${p.ID}`, { method: 'DELETE' })
      if (reply?.ok !== true) throw new Error(tr('未收到套餐删除确认，请刷新核对', 'Deletion not confirmed. Refresh to check.'))
      clearSwrCache(['./api/plans'])
      notify(tr('套餐已删除', 'Plan deleted'))
      load()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="text-sm font-semibold">{tr('套餐模板管理', 'Plans')}</div>
          <div className="text-xs m-muted">
            {tr('管理流量额度、周期与重置策略、限速、连接数、订阅模板和节点权限。新建套餐保存即生效，已有套餐可先预览再启用。', 'Manage data, resets, speed, connections, subscription templates and node access. New plans take effect when saved. Preview existing plans before activating.')}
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
          {tr('新建套餐模板', 'Create plan')}
        </button>
      </div>

      {phase === 'failed' && (
        <div role="alert" className="m-card p-4 flex flex-wrap items-center justify-between gap-3 text-xs">
          <span>{tr('套餐或节点目录未能完整加载。请重新加载后再编辑。', 'Plans or the node catalog didn\'t fully load. Reload before editing.')}</span>
          <button type="button" className="m-cocoa px-3 py-1.5 rounded-full" onClick={load}>{tr('重新加载', 'Reload')}</button>
        </div>
      )}
      {phase === 'loading' && plans.length === 0 ? (
        <CardGridSkeleton count={3} cols={3} />
      ) : (
      <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
        {plans.length === 0 ? (
          phase === 'ready' && <div className="col-span-full m-card p-12 text-center text-xs m-muted">
            {tr('尚未创建任何套餐，点击「新建套餐模板」开始配置', 'No plans yet. Select Create plan to get started.')}
          </div>
        ) : (
          plans.map((p) => {
            const { tags, overrides, issue } = planPolicyView(p)
            const { forwardQuota: fq, autoThrottleRules: rules } = readPlanExtras(p)
            const { explicitNodes, selectedCount, blockedCount } = planNodeSummary(overrides, tags, catalogNodes, catalogIndex)

            return (
              <div key={p.ID} className="m-card p-5 space-y-3 flex flex-col justify-between">
                <div className="space-y-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <Package className="w-4 h-4 shrink-0" style={{ color: 'var(--m-rose)' }} />
                      <div className="min-w-0">
                        <div className="text-sm font-semibold truncate">{p.Name}</div>
                        <div className="text-[11px] m-muted truncate">{p.Description || tr('标准拼车套餐模板', 'Standard shared plan')}</div>
                      </div>
                    </div>
                    <div className="flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        data-plan-edit={p.ID}
                        disabled={phase !== 'ready'}
                        onClick={() => setEditing(p)}
                        className="p-1.5 rounded-lg m-subtle hover:opacity-80 cursor-pointer disabled:opacity-50"
                        title={tr('编辑套餐模板', 'Edit plan')}
                      >
                        <Edit3 className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        onClick={() => deletePlan(p)}
                        disabled={phase !== 'ready'}
                        className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                        title={tr('删除套餐', 'Delete plan')}
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>

                  <div className="rounded-xl m-subtle p-3 grid grid-cols-2 gap-2.5 text-[11px]">
                    <div>
                      <div className="m-muted">{tr('流量额度 (', 'Data allowance (')}{calcModeShort(p.TrafficCalcMode)})</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {p.TrafficLimitBytes > 0 ? formatBytes(p.TrafficLimitBytes) : tr('不限流量', 'Unlimited traffic')}
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">{tr('每节点限速', 'Speed per node')}</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {formatLimitSpeed(p.SpeedLimitKbps)}
                        {rules && rules.length > 0 && <span className="ml-1 text-[10px] m-muted">{rules.length} {tr('条自动降速 ·', 'throttling rules ·')} {p.EnforceRules ? tr('已启用', 'Enabled') : tr('待启用', 'Pending activation')}</span>}
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">{tr('每节点连接 / 在线 IP', 'Connections / IPs per node')}</div>
                      <div className="font-mono font-semibold mt-0.5">
                        {p.MaxConnections || '∞'} {tr('连 /', 'connections /')} {p.MaxOnlineIPs || '∞'} IP
                        {p.OverLimitAction === 'warn_only' && tr('（允许超限）', '(overages allowed)')}
                      </div>
                    </div>
                    <div>
                      <div className="m-muted">{tr('周期与重置', 'Cycle and reset')}</div>
                      <div className="font-medium mt-0.5 truncate">
                        {p.DefaultExpireDays > 0 ? tr('{0}天', '{0} days', p.DefaultExpireDays) : tr('永久', 'Permanent')} ·{' '}
                        {p.MonthlyResetEnabled === false
                          ? tr('不重置', 'No reset')
                          : p.ResetMode === 'bind_date'
                            ? tr('绑定日', 'Assignment date')
                            : tr('每月{0}日', 'Day {0} of each month', p.ResetDay)}
                      </div>
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-center gap-1.5 pt-1">
                  {issue ? (
                    <button type="button" disabled={phase !== 'ready'} onClick={() => setEditing(p)}
                      className="px-2.5 py-1 rounded-lg text-xs m-amber-pill font-medium disabled:opacity-50">
                      {tr('{0}异常 · 查看修复', 'Check {0} · Review fix', issue)}
                    </button>
                  ) : (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-teal-pill font-medium">
                      {tr('已选节点', 'Selected nodes')} {selectedCount} / {catalogNodes.length}
                    </span>
                  )}
                  {!issue && blockedCount > 0 && (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill">{blockedCount} {tr('个节点缺少前置', 'nodes missing prerequisites')}</span>
                  )}
                  {(!fq || !rules) && (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill">{tr('限速或转发配置异常', 'Invalid speed or forwarding settings')}</span>
                  )}
                  {fq?.enabled && (
                    <span className="px-2 py-0.5 rounded-full text-[10px] m-amber-pill font-medium">
                      {p.EnforceRules ? tr('转发授权', 'Forwarding access') : tr('转发待启用', 'Forwarding pending')} · {fq.allowed_chain_ids.length} {tr('条链', 'chains')}
                    </span>
                  )}
                  {!explicitNodes && tags.length > 0 &&
                    tags.map((t) => (
                      <span key={t} className="px-2 py-0.5 rounded-full text-[10px] m-violet-pill">
                        {tr('标签:', 'Tags:')} {t}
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
          catalogIndex={catalogIndex}
          chains={chains}
          notify={notify}
          onClose={() => {
            setCreating(false)
            setEditing(null)
          }}
          onReload={() => {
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

function UnreadableExtra({ name, onReset }: { name: string; onReset: () => void }) {
  const confirm = useConfirm()
  const reset = async () => {
    if (await confirm({
      title: tr('重置{0}？', 'Reset {0}?', name),
      message: tr('保存套餐后，原配置会被替换。取消编辑可保留原配置。', 'Saving the plan replaces the original settings. Cancel editing to keep them.'),
      confirmLabel: tr('重置并编辑', 'Reset and edit'),
      danger: true,
    })) onReset()
  }
  return (
    <div role="alert" className="m-amber-pill rounded-xl p-3 text-xs">
      {tr('{0}无法完整读取，保存其他设置会保留原配置。', 'Could not read {0}. Saving other settings will keep the original values.', name)}
      <button type="button" className="ml-2 underline cursor-pointer" onClick={reset}>{tr('重置并编辑', 'Reset and edit')}</button>
    </div>
  )
}

interface PlanDraft extends PlanCountDraft, PlanExtras {
  name: string
  desc: string
  quotaGB: string
  calcMode: string
  clientTemplates: Record<string, number>
  clientTemplateConflicts: Record<string, { key: string; id: number }[]>
  unknownClientKeys: { key: string; id: number }[]
  clientTemplatesCorrupt: boolean
  defaultTplID: number
  expireAction: string
  speedMbps: string
  overLimitAction: string
  usePlanNodeNames: boolean
  explicitNodeSelection: boolean
  selectedKeys: string[]
  nodeItems: Record<string, NodeOverrideDraft>
  repairing: boolean
}

function buildInitialDraft(plan: PlanModel | null, catalogNodes: CatalogNodeItem[]): PlanDraft {
  const parsedClientTpls = parsePlanClientTemplates(plan?.ClientTemplatesJSON)
  const { overrides, tags } = planPolicyView(plan)
  return {
    name: plan?.Name || '',
    desc: plan?.Description || '',
    ...(plan ? planLimitDraft(plan.TrafficLimitBytes, plan.SpeedLimitKbps) : { quotaGB: '300', speedMbps: '0' }),
    calcMode: plan?.TrafficCalcMode || 'both',
    clientTemplates: parsedClientTpls.templates,
    clientTemplateConflicts: parsedClientTpls.conflicts,
    unknownClientKeys: parsedClientTpls.unknownKeys,
    clientTemplatesCorrupt: parsedClientTpls.corrupt,
    defaultTplID: plan?.DefaultTemplateID || 0,
    expireDays: String(plan?.DefaultExpireDays ?? 30),
    monthlyResetEnabled: plan ? plan.MonthlyResetEnabled !== false : true,
    resetMode: plan?.ResetMode || 'fixed_day',
    resetDay: String(plan?.ResetDay || 1),
    expireAction: plan?.ExpireAction || 'disable',
    maxConns: String(plan?.MaxConnections ?? 0),
    maxIPs: String(plan?.MaxOnlineIPs ?? 0),
    overLimitAction: plan?.OverLimitAction || 'reject_new',
    ...readPlanExtras(plan),
    usePlanNodeNames: Boolean(plan?.UsePlanNodeNames),
    ...planNodeDraft(overrides, tags, catalogNodes),
    repairing: false,
  }
}

const PlanEditorModal: React.FC<{
  plan: PlanModel | null
  templates: SubTemplateModel[]
  catalogNodes: CatalogNodeItem[]
  catalogIndex: ReadonlyMap<string, CatalogNodeItem>
  chains: PlanCatalog['chains']
  notify: ToastFn
  onClose: () => void
  onReload: () => void
}> = ({ plan, templates, catalogNodes, catalogIndex, chains, notify, onClose, onReload }) => {
  const confirm = useConfirm()
  const [initialDraft] = useState(() => buildInitialDraft(plan, catalogNodes))
  const [draft, setDraft] = useState<PlanDraft>(initialDraft)
  const { autoThrottleRules: rules, forwardQuota: quota } = draft
  const { issue, replaceSelection } = useMemo(() => planPolicyView(plan), [plan])
  const [section, setSection] = useState<SectionID>(issue ? 'nodes' : 'basic')
  const [saving, setSaving] = useState(false)
  const [conflict, setConflict] = useState(false)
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
        JSON.stringify(draft.clientTemplateConflicts) !== JSON.stringify(initialDraft.clientTemplateConflicts) ||
        JSON.stringify(draft.unknownClientKeys) !== JSON.stringify(initialDraft.unknownClientKeys) ||
        draft.clientTemplatesCorrupt !== initialDraft.clientTemplatesCorrupt ||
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
      basic: tr('基本信息', 'Basics'),
      template: tr('订阅模板', 'Subscription templates'),
      cycle: tr('周期与到期', 'Cycle and expiry'),
      limits: tr('限速与连接', 'Speed and connections'),
      forward: tr('转发额度', 'Forwarding limits'),
      nodes: tr('节点', 'Nodes'),
    }
    return (Object.keys(dirtySections) as SectionID[]).filter((k) => dirtySections[k]).map((k) => names[k])
  }, [dirtySections])

  const handleClose = async () => {
    if (writing.current) return
    if (
      dirtyLabels.length > 0 &&
      !(await confirm({
        title: tr('放弃未保存的改动？', 'Discard unsaved changes?'),
        message: tr('当前有未保存的改动（{0}），确认放弃并关闭？', 'You have unsaved changes ({0}). Discard them and close?', dirtyLabels.join('、')),
        confirmLabel: tr('放弃并关闭', 'Discard and close'),
        danger: true,
      }))
    ) {
      return
    }
    onClose()
  }

  const assignedTplCount = Object.values(draft.clientTemplates).filter((v) => Number(v) > 0).length
  const chainSelection = useMemo(() => forwardSelection(quota?.allowed_chain_ids, chains), [quota?.allowed_chain_ids, chains])
  const selection = useMemo(() => new Set(draft.selectedKeys), [draft.selectedKeys])
  const { selectedCount, missingCount, blocked, readyCount } = useMemo(
    () => planNodeSelection(selection, catalogIndex), [selection, catalogIndex],
  )
  const allSelected = selectedCount === catalogNodes.length
  const { switching, warning } = useMemo(() => nodeSelectionChange(initialDraft, draft, catalogIndex, draft.repairing),
    [initialDraft, draft.explicitNodeSelection, draft.selectedKeys, draft.repairing, catalogIndex])
  const expireLabel = EXPIRE_ACTION_OPTIONS.find(option => option.value === draft.expireAction)?.label ?? tr('未知到期策略', 'Unknown expiry policy')
  const expireDays = planCount(draft.expireDays)
  const maxConns = planCount(draft.maxConns)
  const maxIPs = planCount(draft.maxIPs)
  const resetDay = planCount(draft.resetDay)
  const resetLabel = !draft.monthlyResetEnabled
    ? tr('不按月重置', 'No monthly reset')
    : draft.resetMode === 'bind_date'
      ? tr('按绑定日重置', 'Reset on assignment date')
      : resetDay && resetDay <= 31 ? tr('每月 {0} 日重置', 'Reset on day {0} each month', resetDay) : tr('重置日待填写', 'Reset day required')

  const sections: Array<{ id: SectionID; label: string; sub: string; badge?: string }> = [
    {
      id: 'basic',
      label: tr('基本信息', 'Basics'),
      sub: `${draft.name || tr('未命名', 'Unnamed')} · ${!draft.quotaGB ? tr('额度待填写', 'Allowance required') : Number(draft.quotaGB) === 0 ? tr('不限', 'Unlimited') : `${draft.quotaGB} GB`} · ${calcModeShort(draft.calcMode)}`,
    },
    {
      id: 'template',
      label: tr('订阅模板', 'Subscription templates'),
      sub: assignedTplCount > 0 ? tr('已定制 {0} 类客户端模板', 'Custom templates for {0} client types', assignedTplCount) : tr('全部跟随系统默认', 'All use system defaults'),
    },
    {
      id: 'cycle',
      label: tr('周期与到期', 'Cycle and expiry'),
      sub: `${expireDays === null ? tr('有效期待填写', 'Validity required') : expireDays === 0 ? tr('永久', 'Permanent') : tr('{0} 天', '{0} days', expireDays)} · ${resetLabel} · ${expireLabel}`,
    },
    {
      id: 'limits',
      label: tr('限速与连接', 'Speed and connections'),
      sub: [
        !draft.speedMbps ? tr('限速待填写', 'Speed limit required') : Number(draft.speedMbps) === 0 ? tr('不限速', 'No speed limit') : `${draft.speedMbps}M`,
        maxConns === null ? tr('连接数待填写', 'Connection limit required') : maxConns === 0 ? tr('连接不限', 'Unlimited connections') : tr('{0}连接', '{0} connections', maxConns),
        maxIPs === null ? tr('IP 数待填写', 'IP limit required') : maxIPs === 0 ? tr('IP 不限', 'Unlimited IPs') : `${maxIPs} IP`,
      ].join(' · '),
    },
    {
      id: 'forward',
      label: tr('转发额度', 'Forwarding limits'),
      badge: plan && !plan.EnforceRules ? tr('待启用', 'Pending activation') : quota?.enabled ? tr('已开启', 'On') : tr('已关闭', 'Off'),
      sub: !quota ? tr('原配置无法读取', 'Could not read original settings') : quota.enabled
        ? tr('{0} 条规则 · 已选 {1} 条链', '{0} rules · {1} chains selected', quota.max_rules || tr('待填写', 'Required'), chainSelection.count)
        : tr('未启用配额设置', 'Quotas disabled'),
    },
    {
      id: 'nodes',
      label: tr('节点', 'Nodes'),
      sub: issue && !draft.repairing ? tr('权限异常，待修复', 'Access settings need repair') : blocked.size
        ? tr('已选 {0}，缺前置 {1}', '{0} selected, {1} missing prerequisites', selectedCount, blocked.size)
        : tr('已选 {0} / {1}', '{0} of {1} selected', selectedCount, catalogNodes.length),
    },
  ]

  // Node tab ordered catalog + filtering
  const nodeGroups = useMemo(() => {
    const s = new Set<string>()
    catalogNodes.forEach((n) => s.add(n.group || tr('默认', 'Default')))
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
    const exact = catalogIndex.get(nodeSearch.trim())
    if (exact && nodeGroupFilter === 'ALL') return [exact]
    const q = nodeSearch.trim().toLowerCase()
    return orderedCatalog.filter((n) => {
      if (nodeGroupFilter !== 'ALL' && (n.group || tr('默认', 'Default')) !== nodeGroupFilter) return false
      if (q && n.key.toLowerCase() !== q && !n.name.toLowerCase().includes(q) && !n.protocol.toLowerCase().includes(q) && !n.server_name.toLowerCase().includes(q)) {
        return false
      }
      return true
    })
  }, [orderedCatalog, catalogIndex, nodeSearch, nodeGroupFilter])

  const locateNode = (key: string) => {
    setNodeGroupFilter('ALL')
    setNodeSearch(key)
  }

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

  const updateNodeItem = (key: string, partial: NodeOverrideDraft) => {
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
    const cleanClientTpls = serializePlanClientTemplates(draft.clientTemplates, draft.unknownClientKeys)

    return {
      Name: draft.name.trim(),
      Description: draft.desc.trim(),
      TrafficCalcMode: draft.calcMode,
      MonthlyResetEnabled: draft.monthlyResetEnabled,
      ResetMode: draft.resetMode,
      ExpireAction: draft.expireAction,
      OverLimitAction: draft.overLimitAction,
      UsePlanNodeNames: draft.usePlanNodeNames,
      DefaultTemplateID: Number(draft.defaultTplID) || 0,
      ClientTemplatesJSON: JSON.stringify(cleanClientTpls),
      NodeTagsJSON: plan?.NodeTagsJSON ?? '[]',
      NodeOverridesJSON: JSON.stringify(planNodeFields(draft)),
    }
  }

  const pendingRules = plan && !plan.EnforceRules
  const save = async (activate = false) => {
    if (writing.current) return
    if (!draft.name.trim()) {
      setSection('basic')
      notify(tr('套餐名称不能为空', 'Enter a plan name'), 'err')
      return
    }
    writing.current = true
    setSaving(true)
    try {
      const fields = planFields(draft)
      const clientMetaChanged =
        JSON.stringify(draft.clientTemplateConflicts) !== JSON.stringify(initialDraft.clientTemplateConflicts) ||
        JSON.stringify(draft.unknownClientKeys) !== JSON.stringify(initialDraft.unknownClientKeys) ||
        draft.clientTemplatesCorrupt !== initialDraft.clientTemplatesCorrupt
      const payload = {
        ...(activate ? { EnforceRules: true } : {}),
        ...(plan ? changedFields(fields, planFields(initialDraft)) : fields),
        ...(clientMetaChanged ? { ClientTemplatesJSON: fields.ClientTemplatesJSON } : {}),
        ...planCountFields(draft, plan ? initialDraft : undefined),
        ...planExtraFields(draft, plan ? initialDraft : undefined),
        ...planLimitFields(draft, plan ? initialDraft : undefined),
        ...(plan ? nodeRepairFields(plan, draft, draft.repairing) : {}),
      }
      if (payload.ClientTemplatesJSON !== undefined && (draft.clientTemplatesCorrupt || Object.keys(draft.clientTemplateConflicts).length > 0)) {
        setSection('template')
        notify(
          draft.clientTemplatesCorrupt
            ? tr('客户端模板配置格式损坏，请先点击“重置客户端模板映射”后再保存', 'Invalid client template settings. Select Reset client template mapping before saving.')
            : tr('请先重新选择所有存在旧别名冲突的客户端模板后再保存', 'Reselect templates with conflicting legacy aliases before saving.'),
          'err',
        )
        return
      }
      const body = JSON.stringify(payload)
      if (body === '{}') {
        notify(tr('当前套餐没有待保存的修改', 'No pending changes to this plan'))
        return
      }
      const headers = nodeEditHeaders(plan, payload)
      if (draft.repairing || (plan && switching) || warning) {
        const impact = switching ? tr('保存后将固定当前名单，不再按标签或来源自动加入新节点。', 'Saving locks the current list. New nodes won\'t be added automatically by tag or source.') : ''
        const counts = tr('{0} 个节点的前置条件已满足{1}{2}。', '{0} nodes meet the prerequisites{1}{2}.', readyCount, blocked.size ? tr('，{0} 个缺少前置', ', {0} missing prerequisites', blocked.size) : '', missingCount ? tr('，另有 {0} 个不在目录中', ', {0} more missing from catalog', missingCount) : '')
        if (!(await confirm({
          title: draft.repairing ? tr('确认修复套餐节点权限？', 'Repair node access for this plan?') : tr('确认手动分配节点？', 'Assign nodes manually?'),
          message: impact + warning + counts + (plan ? tr('此改动将影响套餐内所有用户。', 'This affects everyone on this plan.') : ''),
          confirmLabel: draft.repairing ? tr('确认修复', 'Repair') : tr('确认分配', 'Assign'),
          danger: true,
        }))) return
      }
      if (activate && plan) {
        const impact = await apiFetch<PlanImpact>(`./api/plans/${plan.ID}/preview-rules`, { method: 'POST', body })
        const changes = [
          tr('影响 {0} 个账号，启用后套餐共有 {1} 条线路。', 'Affects {0} accounts. The plan will have {1} routes after activation.', impact.members ?? 0, impact.total),
          impact.removed?.length && tr('移除线路　', 'Removed routes　') + impact.removed.join('、'),
          impact.added?.length && tr('新增线路　', 'Added routes　') + impact.added.join('、'),
          impact.limited?.length && tr('单线限制　', 'Per-route limits　') + lineSummary(impact),
          ...(rules ?? []).map(row => tr('持续 {0} 秒达到 {1} Mbps，降至 {2} Mbps，持续 {3} 分钟。', 'After {0} seconds at {1} Mbps, limit to {2} Mbps for {3} minutes.', row.duration_sec, row.threshold_mbps, row.limit_mbps, row.penalty_min)),
          quota?.enabled && Number(quota.max_rules) > 0
            ? tr('转发授权 {0} 条，每台服务器合计 {1}，{2}。', '{0} authorized chains. Totals per server: {1}, {2}.', quota.allowed_chain_ids.length, Number(quota.speed_limit_mbps) ? quota.speed_limit_mbps + ' Mbps' : tr('不限速', 'No speed limit'), Number(quota.max_conns) ? quota.max_conns + tr(' 个连接', ' connections') : tr('不限连接数', 'Unlimited connections'))
            : tr('此套餐将不再提供转发入口。', 'This plan will no longer offer forwarding entries.'),
          tr('已用流量保留。确认后立即按新规则执行。', 'Current usage will be kept. New rules take effect when confirmed.'),
        ]
        if (!(await confirm({ title: tr('预览并启用套餐规则', 'Preview and activate plan rules'), message: changes.filter(Boolean).join('\n'), confirmLabel: tr('确认保存并启用', 'Save and activate'), danger: true }))) return
      }
      const reply = await apiFetch<{ ID?: number; ok?: boolean }>(plan ? `./api/plans/${plan.ID}` : './api/plans', {
        method: plan ? 'PUT' : 'POST',
        headers,
        body,
      })
      const confirmed = plan ? reply?.ok === true : Number.isSafeInteger(reply?.ID) && (reply.ID ?? 0) > 0
      if (!confirmed) {
        throw new Error(tr('未收到套餐保存确认，请刷新核对', 'Save not confirmed. Refresh to check.'))
      }
      notify(draft.repairing ? tr('套餐节点权限已修复', 'Node access repaired') : plan ? tr('套餐模板已保存', 'Plan saved') : tr('套餐模板创建成功', 'Plan created'))
      onReload()
    } catch (err: any) {
      if (err instanceof ApiHTTPError && err.status === 412) {
        setConflict(true)
        return
      }
      if (err instanceof PlanInputError) setSection(err.section)
      if (err instanceof NodeInputError) locateNode(err.key)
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
              {plan ? tr('编辑套餐模板', 'Edit plan') : tr('新建套餐模板', 'Create plan')}
            </div>
            <div className="text-xs m-muted mt-0.5">
              {plan ? tr('修改套餐模板配置 · {0}', 'Edit plan · {0}', plan.Name) : tr('创建可复用的流量、模板、周期、流控、转发与节点权限套餐', 'Create a reusable plan with data, templates, billing cycles, limits, forwarding and node access')}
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
                <div className="text-sm font-bold">{tr('基本信息', 'Basics')}</div>

                <div>
                  <label className="block font-medium mb-1.5">{tr('套餐名称 *', 'Plan name *')}</label>
                  <input
                    data-plan-name-input="true"
                    className="m-input w-full"
                    value={draft.name}
                    onChange={(e) => patch({ name: e.target.value })}
                    placeholder={tr('如: vmiss / 好友拼车 300G', 'e.g. vmiss / Shared 300 GB')}
                  />
                </div>

                <div>
                  <label className="block font-medium mb-1.5">{tr('描述', 'Description')}</label>
                  <textarea
                    rows={3}
                    className="m-input w-full"
                    value={draft.desc}
                    onChange={(e) => patch({ desc: e.target.value })}
                    placeholder={tr('套餐说明（可选）', 'Plan description (optional)')}
                  />
                </div>

                <div>
                  <label className="block font-medium mb-1.5">{tr('流量额度 (GB) *', 'Data allowance (GB) *')}</label>
                  <input
                    type="number"
                    min={0}
                    className="m-input w-full font-mono"
                    step="any"
                    value={draft.quotaGB}
                    onChange={(e) => patch({ quotaGB: e.target.value })}
                  />
                  <div className="text-[11px] m-muted mt-1">{tr('填 0 表示不限制月流量额度', 'Enter 0 for unlimited monthly data')}</div>
                </div>

                <div>
                  <label className="block font-medium mb-1.5">{tr('流量统计方式', 'Data counting method')}</label>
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
                  <div className="text-sm font-bold">{tr('订阅模板', 'Subscription templates')}</div>
                  <div className="text-[11px] m-muted mt-0.5">
                    {tr('订阅链接指定的格式优先，未指定时根据客户端自动识别。Base64 纯链接不使用分流模板。', 'The format in the subscription URL takes priority. Otherwise, the client is detected automatically. Base64 links don\'t use routing templates.')}
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="text-xs font-medium">{tr('套餐默认模板', 'Default plan template')}</div>
                  <SkinSelect
                    testId="plan-tpl-default"
                    className="w-full"
                    value={draft.defaultTplID}
                    onChange={(v) => patch({ defaultTplID: Number(v) || 0 })}
                    options={[
                      { value: 0, label: tr('按客户端类型自动选择', 'Select by client type') },
                      ...templates.map((t) => ({ value: t.ID, label: t.Name, badge: t.ClientFamily || 'clash' })),
                    ]}
                  />
                </div>

                {(draft.clientTemplatesCorrupt || draft.unknownClientKeys.length > 0) && (
                  <div role="alert" className="m-amber-pill rounded-xl p-3 text-xs space-y-1.5">
                    {draft.clientTemplatesCorrupt ? (
                      <div>
                        {tr('原客户端模板映射 JSON 损坏或包含非整数值，保存其他字段时会保留原值；如需修复请先重置后再重新选择。', 'Existing client mappings contain invalid JSON or non-integer values. Other changes preserve them. Reset and reselect to repair.')}
                        <button
                          type="button"
                          className="ml-2 underline cursor-pointer font-semibold"
                          onClick={() => patch({ clientTemplates: {}, clientTemplateConflicts: {}, unknownClientKeys: [], clientTemplatesCorrupt: false })}
                        >
                          {tr('重置客户端模板映射', 'Reset client template mapping')}
                        </button>
                      </div>
                    ) : (
                      <div>
                        {tr('检测到未识别的历史客户端键（', 'Unknown legacy client keys (')}{draft.unknownClientKeys.map((u) => `${u.key}=#${u.id}`).join('、')}{tr('），清理后保存将仅保留下方标准客户端映射。', '). Clear them and save to keep only the standard mappings below.')}
                        <button
                          type="button"
                          className="ml-2 underline cursor-pointer font-semibold"
                          onClick={() => patch({ unknownClientKeys: [] })}
                        >
                          {tr('清除未识别键', 'Clear unknown keys')}
                        </button>
                      </div>
                    )}
                  </div>
                )}

                <div className="rounded-2xl border m-border divide-y divide-[var(--m-border)] overflow-hidden">
                  {CLIENT_TEMPLATE_ROWS.map((row) => {
                    const currentVal = draft.clientTemplates[row.key] || 0
                    const matching = templates.filter((t) => canonicalClientTemplateKey(t.ClientFamily || 'clash') === row.key)
                    const opts = [
                      { value: 0, label: tr('跟随套餐默认模板', 'Use plan default') },
                      ...matching.map((t) => ({
                        value: t.ID,
                        label: t.Name,
                        badge: t.ClientFamily || 'clash',
                      })),
                      ...templates
                        .filter((t) => !matching.some((m) => m.ID === t.ID))
                        .map((t) => ({
                          value: t.ID,
                          label: tr('{0} (通用转化)', '{0} (generic conversion)', t.Name),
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
                            onChange={(v) => {
                              const nextConflicts = { ...draft.clientTemplateConflicts }
                              delete nextConflicts[row.key]
                              patch({
                                clientTemplates: {
                                  ...draft.clientTemplates,
                                  [row.key]: Number(v) || 0,
                                },
                                clientTemplateConflicts: nextConflicts,
                              })
                            }}
                            options={opts}
                          />
                          {draft.clientTemplateConflicts[row.key] && (
                            <div className="text-[11px] px-2.5 py-1 rounded-lg m-amber-pill">
                              {tr('旧别名冲突（', 'Conflicting aliases (')}
                              {draft.clientTemplateConflicts[row.key].map((c) => `${c.key}=#${c.id}`).join('、')}
                              {tr('），请重新选择模板后保存以消除冲突', '). Reselect the template and save to resolve.')}
                            </div>
                          )}
                        </div>
                      </div>
                    )
                  })}
                </div>

                <div className="p-3.5 rounded-2xl m-subtle border m-border space-y-1.5">
                  <div className="text-[11px] font-semibold">{tr('选用顺序', 'Selection priority')}</div>
                  <div className="flex flex-wrap items-center gap-1.5 text-[10px] m-muted">
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      {tr('用户指定的同类型模板', 'User\'s template of the same type')}
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      {tr('套餐的客户端专用模板', 'Plan\'s client-specific template')}
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      {tr('套餐默认模板', 'Default plan template')}
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      {tr('同类型最早的模板', 'Oldest template of the same type')}
                    </span>
                    <span>→</span>
                    <span className="px-2 py-0.5 rounded-md border m-border" style={{ background: 'var(--m-card)' }}>
                      {tr('模板库最早的模板', 'Oldest template in the library')}
                    </span>
                  </div>
                </div>
              </div>
            )}

            {/* ==================== 3. CYCLE & EXPIRY ==================== */}
            {section === 'cycle' && (
              <div className="space-y-4">
                <div className="text-sm font-bold">{tr('周期与到期', 'Cycle and expiry')}</div>

                <div>
                  <label className="block font-medium mb-1.5">{tr('默认有效期 (天) *', 'Default validity (days) *')}</label>
                  <input
                    type="number"
                    min={0}
                    className="m-input w-full font-mono"
                    value={draft.expireDays}
                    onChange={(e) => patch({ expireDays: e.target.value })}
                  />
                  <div className="text-[11px] m-muted mt-1">{tr('新用户默认继承此天数，填 0 表示永久。已有用户的到期时间保持不变。', 'New users inherit this term. Enter 0 for no expiry. Existing expiry dates stay unchanged.')}</div>
                </div>

                <div className="p-4 rounded-2xl border m-border space-y-3.5">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <div className="font-semibold">{tr('按月重置套餐流量', 'Reset plan usage monthly')}</div>
                      <div className="text-[11px] m-muted mt-0.5">
                        {tr('开启后，绑定此套餐的用户每月自动开始一个新的流量周期。', 'Start a new data cycle every month for users on this plan.')}
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={draft.monthlyResetEnabled}
                      onChange={(v) => patch({ monthlyResetEnabled: v })}
                      ariaLabel={tr('按月重置套餐流量', 'Reset plan usage monthly')}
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
                          <div className="font-medium">{tr('按绑定日期重置', 'Reset on account creation date')}</div>
                          <div className="text-[11px] m-muted">
                            {tr('按账号开通时的 UTC 日期重置，更换套餐不会改变开通日。', 'Use the UTC day of account creation. Changing plans won\'t change this date.')}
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
                          <div className="font-medium">{tr('固定每月同一天重置', 'Reset on a fixed day each month')}</div>
                          <div className="text-[11px] m-muted">{tr('新绑定的用户都在下面指定的日期重置。', 'New users assigned to this plan reset on the day below.')}</div>
                        </div>
                      </label>

                      {draft.resetMode !== 'bind_date' && (
                        <div className="pl-6 space-y-1">
                          <label className="block font-medium">{tr('每月重置日期', 'Monthly reset day')}</label>
                          <input
                            type="number"
                            min={1}
                            max={31}
                            className="m-input w-full font-mono"
                            value={draft.resetDay}
                            onChange={(e) => patch({ resetDay: e.target.value })}
                          />
                          <div className="text-[10px] m-muted leading-relaxed">
                            {tr('范围 1–31；当月没有该日期时，在当月最后一天重置。修改日期后，仍按此套餐重置的已绑定用户会一并按新日期执行。', 'Choose 1–31. Shorter months use the last day. Changes also apply to existing users who follow this plan\'s reset schedule.')}
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                <div className="p-4 rounded-2xl border m-border space-y-2">
                  <label className="block font-semibold">{tr('到期处理', 'On expiry')}</label>
                  <SkinSelect
                    testId="plan-expire-action"
                    className="w-full"
                    value={draft.expireAction}
                    onChange={(v) => patch({ expireAction: v })}
                    options={EXPIRE_ACTION_OPTIONS}
                  />
                  {draft.expireAction === 'auto_renew' && expireDays === 0 && (
                    <p className="text-[11px] m-muted">{tr('永久用户没有到期日。单独设置了到期日的用户到期后自动续期 30 天并清零已用流量。', 'Permanent accounts never expire. Accounts with an individual expiry date renew for 30 days and reset usage on expiry.')}</p>
                  )}
                </div>
              </div>
            )}

            {/* ==================== 4. SPEED & CONNECTIONS ==================== */}
            {section === 'limits' && (
              <div className="space-y-4">
                <div className="text-sm font-bold">{tr('限速与连接', 'Speed and connections')}</div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <label className="block font-medium mb-1">{tr('限速 (Mbps)', 'Speed limit (Mbps)')}</label>
                    <input
                      type="number"
                      min={0}
                      className="m-input w-full font-mono"
                      step="0.001"
                      value={draft.speedMbps}
                      onChange={(e) => patch({ speedMbps: e.target.value })}
                      placeholder={tr('0 表示不限速', '0 means unlimited speed')}
                    />
                    <div className="text-[10px] m-muted mt-1">
                      {tr('每用户最大速率。换算：8 Mbps ≈ 1 MB/s，100 Mbps ≈ 12.5 MB/s，0 表示不限速。', 'Max speed per user. 8 Mbps ≈ 1 MB/s, 100 Mbps ≈ 12.5 MB/s. Enter 0 for unlimited.')}
                    </div>
                  </div>

                  <div>
                    <div className="flex items-center justify-between mb-1">
                      <label className="font-medium">{tr('连接数限制', 'Connection limit')}</label>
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
                      placeholder={tr('0 表示不限制', '0 means unlimited')}
                    />
                    <div className="text-[10px] m-muted mt-1">
                      {tr('每用户最大并发连接数，0 表示不限制（并发连接数远大于设备数，建议 ≥ 100）。', 'Max simultaneous connections per user. Use 0 for unlimited. Devices use many connections, so 100 or more is recommended.')}
                    </div>
                  </div>

                  <div>
                    <label className="block font-medium mb-1">{tr('同时在线 IP 数', 'Concurrent IPs')}</label>
                    <input
                      type="number"
                      min={0}
                      className="m-input w-full font-mono"
                      value={draft.maxIPs}
                      onChange={(e) => patch({ maxIPs: e.target.value })}
                      placeholder={tr('0 = 不限制', '0 = unlimited')}
                    />
                    <div className="text-[10px] m-muted mt-1">{tr('0 = 不限。每台服务器按 60 秒滑动窗口各自统计。', '0 = unlimited. Each server uses its own rolling 60-second window.')}</div>
                  </div>

                  <div>
                    <label className="block font-medium mb-1">{tr('超限时', 'When over limit')}</label>
                    <SkinSelect
                      testId="plan-over-limit-action"
                      className="w-full"
                      disabled={maxConns === 0 && maxIPs === 0}
                      value={draft.overLimitAction}
                      onChange={(v) => patch({ overLimitAction: v })}
                      options={OVER_LIMIT_OPTIONS}
                    />
                    <div className="text-[10px] m-muted mt-1">
                      {maxConns === 0 && maxIPs === 0
                        ? tr('连接数与在线 IP 上限均为 0 (不限) 时此选项不生效。', 'Ignored when both connection and concurrent IP limits are 0 (unlimited).')
                        : OVER_LIMIT_OPTIONS.find((o) => o.value === draft.overLimitAction)?.description}
                    </div>
                  </div>
                </div>

                {/* --- 自动降速与固定限速同时生效，采用更低的速度 --- */}
                <div className="p-4 rounded-2xl border m-border space-y-3">
                  <div className="flex items-center justify-between gap-2">
                    <div>
                      <div className="font-semibold">{tr('自动限速规则', 'Automatic throttling rules')}</div>
                      <p className="text-[11px] m-muted mt-0.5">{tr('在同一台服务器上，用户上传和下载的总速度持续达到阈值后，临时降速。时间到了自动恢复。多条规则同时触发时取最低速度。', 'Temporarily slow a user when their combined upload and download speed on a server stays above the threshold. Speed resets automatically. The lowest matching limit wins.')}</p>
                    </div>
                    {rules && (
                      <button
                        type="button"
                        data-add-throttle-rule="true"
                        onClick={() => patch({ autoThrottleRules: [
                          ...rules, { threshold_mbps: '100', duration_sec: '30', limit_mbps: '20', penalty_min: '10' },
                        ] })}
                        className="px-3 py-1.5 rounded-xl m-subtle border m-border inline-flex items-center gap-1 cursor-pointer shrink-0"
                      >
                        <Plus className="w-3.5 h-3.5" />
                        {tr('添加规则', 'Add rule')}
                      </button>
                    )}
                  </div>
                  {!rules ? (
                    <UnreadableExtra name={tr('自动限速规则', 'Automatic throttling rules')} onReset={() => patch({ autoThrottleRules: [] })} />
                  ) : rules.length === 0 ? (
                    <div className="p-5 rounded-xl border border-dashed m-border text-center m-muted text-[11px]">{tr('暂无规则', 'No rules')}</div>
                  ) : rules.map((rule, idx) => (
                    <div key={idx} className="p-3 rounded-xl m-subtle border m-border flex items-center gap-2 text-[11px]">
                      <div className="grid grid-cols-2 sm:grid-cols-4 gap-2 min-w-0">
                        {throttleInputs.map(field => (
                          <label key={field.key} className="min-w-0">
                            <span className="block m-muted mb-1">{field.label}</span>
                            <input
                              type="number"
                              min={field.min}
                              step={field.integer ? 1 : 'any'}
                              className="m-input w-full font-mono"
                              value={rule[field.key]}
                              onChange={e => {
                                const next = [...rules]
                                next[idx] = { ...rule, [field.key]: e.target.value }
                                patch({ autoThrottleRules: next })
                              }}
                            />
                          </label>
                        ))}
                      </div>
                      <button
                        type="button"
                        aria-label={tr('移除第 {0} 条限速规则', 'Remove throttling rule {0}', idx + 1)}
                        onClick={() => patch({ autoThrottleRules: rules.filter((_, i) => i !== idx) })}
                        className="ml-auto p-1 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {/* --- 转发额度独立编辑，切换开关不重写零额度或链列表 --- */}
            {section === 'forward' && (
              <div className="space-y-4">
                <div>
                  <div className="text-sm font-bold">{tr('转发额度', 'Forwarding limits')}</div>
                  <p className="text-[11px] m-muted mt-1">{tr('启用后，用户只能使用下方勾选且已分配入口的转发链。每台服务器上，同一用户的转发共用速度和连接数。关闭或链数填 0 会停用全部转发入口。', 'Users can only use selected chains with assigned entries. Forwarding speed and connections are shared per user on each server. Turning this off or setting the chain limit to 0 disables all forwarding entries.')}</p>
                </div>
                {!quota ? (
                  <UnreadableExtra name={tr('转发额度', 'Forwarding limits')} onReset={() => patch({ forwardQuota: readForwardQuota('{}') })} />
                ) : (
                  <>
                    <div className="p-4 rounded-2xl border m-border space-y-4">
                      <div className="flex items-center justify-between gap-3">
                        <span className="font-semibold">{tr('启用转发配额设置', 'Enable forwarding limit settings')}</span>
                        <ToggleSwitch
                          checked={quota.enabled}
                          onChange={enabled => patch({ forwardQuota: { ...quota, enabled } })}
                          ariaLabel={tr('启用转发配额', 'Enable forwarding limits')}
                        />
                      </div>
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5 pt-2 border-t m-border">
                        {forwardInputs.map(field => (
                          <label key={field.key} className="min-w-0">
                            <span className="block m-muted mb-1">{field.label}</span>
                            <input
                              type="number"
                              min={field.min}
                              step={field.integer ? 1 : 'any'}
                              className="m-input w-full font-mono"
                              value={quota[field.key]}
                              onChange={e => patch({ forwardQuota: { ...quota, [field.key]: e.target.value } })}
                            />
                          </label>
                        ))}
                      </div>
                    </div>
                    <div className="space-y-2.5">
                      <div className="flex items-center justify-between">
                        <span className="font-semibold">{tr('已选转发链', 'Selected chains')}</span>
                        <span className="font-mono m-muted">
                          {chainSelection.count}/{chains.length}
                        </span>
                      </div>
                      {chainSelection.missing.length > 0 && (
                        <div className="m-amber-pill p-3 rounded-xl text-xs">
                          {tr('另有', 'Another')} {chainSelection.missing.length} {tr('条链已不在目录中，请移除后再启用转发。', 'chains are missing from the catalog. Remove them before enabling forwarding.')}
                          <button
                            type="button"
                            className="ml-2 underline cursor-pointer"
                            onClick={() => {
                              const missing = new Set(chainSelection.missing)
                              patch({ forwardQuota: { ...quota, allowed_chain_ids: quota.allowed_chain_ids.filter(id => !missing.has(id)) } })
                            }}
                          >
                            {tr('从草稿移除缺失的链', 'Remove missing chains from draft')}
                          </button>
                        </div>
                      )}
                      {chains.length === 0 ? (
                        <div className="p-4 rounded-2xl m-subtle border m-border text-[11px] m-muted">
                          {tr('当前没有可选转发链。', 'No forwarding chains available.')}
                        </div>
                      ) : (
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                          {chains.map((ch) => {
                            const checked = chainSelection.selected.has(ch.ID)
                            const entry = catalogIndex.get('inb:' + ch.TransitInboundID)
                            const unavailable = !ch.Enabled || !entry
                            return (
                              <button
                                key={ch.ID}
                                type="button"
                                aria-pressed={checked}
                                disabled={unavailable && !checked}
                                onClick={() => {
                                  const ids = checked
                                    ? quota.allowed_chain_ids.filter((id) => id !== ch.ID)
                                    : [...quota.allowed_chain_ids, ch.ID]
                                  patch({ forwardQuota: { ...quota, allowed_chain_ids: ids } })
                                }}
                                className="p-3 rounded-xl border text-left flex items-center justify-between gap-2 cursor-pointer transition"
                                style={{
                                  background: checked ? 'var(--m-subtle)' : 'transparent',
                                  borderColor: checked ? 'var(--m-cocoa)' : 'var(--m-border)',
                                }}
                              >
                                <div className="min-w-0">
                                  <div className="font-semibold truncate">{ch.Name}</div>
                                  <div className="text-xs m-muted">
                                    {ch.DeliveryMode === 'client_dialer' ? tr('客户端接力', 'Client relay') : tr('服务器转发', 'Server forwarding')} · {entry?.name ?? tr('入口不可用', 'Entry unavailable')}
                                  </div>
                                  {unavailable ? <span className="text-xs m-amber-pill">{tr('已停用，不能分配', 'Disabled, can\'t assign')}</span>
                                    : checked && !selection.has(entry.key) && <span className="text-xs m-amber-pill">{tr('请在节点权限中分配该入口', 'Assign this entry under Node access')}</span>}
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
                  </>
                )}
              </div>
            )}

            {/* ==================== 6. NODES PERMISSION & OVERRIDES ==================== */}
            {section === 'nodes' && (
              <>
                {issue && (
                  <div className="m-amber-pill rounded-xl p-3 mb-3 space-y-1.5 text-xs" role="alert">
                    <div className="font-semibold">{tr('{0}异常，当前套餐无法使用节点。', 'Check {0}. Nodes are unavailable on this plan.', issue)}</div>
                    <p>{replaceSelection ? tr('请重新选择允许使用的节点。未勾选时不授权任何节点。', 'Select which nodes to allow. Leaving all unchecked grants access to none.') : tr('修复将清空损坏的标签，保留原手选列表及节点设置。', 'Repair clears damaged tags but keeps your manually selected nodes and settings.')}</p>
                    {plan?.InvalidNodeOverrides && <p>{tr('损坏的选择规则及其中的别名、倍率等设置将被替换。', 'Invalid selection rules will be replaced, including aliases and multipliers.')}</p>}
                    {!draft.repairing && (
                      <button type="button" className="underline font-medium" onClick={() => patch({ repairing: true })}>
                        {tr('开始修复', 'Start repair')}
                      </button>
                    )}
                  </div>
                )}
              <fieldset className="space-y-3.5 min-w-0 disabled:opacity-60" disabled={Boolean(issue && !draft.repairing)}>
                <div className="text-xs space-y-1" role="status">
                  {switching ? (
                    <div className="m-amber-pill rounded-xl p-3 flex flex-wrap items-center justify-between gap-2">
                      <span>{tr('已切换为手选，保存后新节点不会自动加入。', 'Manual selection on. New nodes won\'t be added automatically after saving.')}</span>
                      <button type="button" className="underline" onClick={() => patch({
                        explicitNodeSelection: false, selectedKeys: initialDraft.selectedKeys,
                      })}>{tr('恢复自动分配', 'Restore automatic assignment')}</button>
                    </div>
                  ) : (
                    <p className="m-muted">{draft.explicitNodeSelection
                      ? tr('手动分配，按勾选名单及顺序下发。', 'Manual assignment follows the selected nodes and their order.')
                      : tr('自动分配，勾选或调整顺序将切换为手选。只改别名或倍率会保留自动分配。', 'Auto assignment is on. Selecting or reordering nodes switches to manual. Changing only aliases or multipliers keeps it automatic.')}</p>
                  )}
                  {warning && <p className="m-amber-pill rounded-xl p-3">{warning}</p>}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="text-sm font-bold">{tr('节点', 'Nodes')}</div>
                  <div className="flex flex-wrap items-center gap-3">
                    <label className="inline-flex items-center gap-2 cursor-pointer">
                      <ToggleSwitch
                        checked={draft.usePlanNodeNames}
                        onChange={(v) => patch({ usePlanNodeNames: v })}
                        ariaLabel={tr('启用套餐内节点名称覆写', 'Override node names in this plan')}
                      />
                      <span className="font-medium">{tr('套餐内节点名称', 'Node name in plan')}</span>
                    </label>
                    <span className="font-mono m-muted">
                      {tr('已选', 'Selected')} {selectedCount}/{catalogNodes.length}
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
                      {allSelected ? tr('全不选', 'Deselect all') : tr('全选', 'Select all')}
                    </button>
                  </div>
                </div>

                {blocked.size > 0 && (
                  <div role="status" className="m-amber-pill p-3 rounded-xl text-xs">
                    {tr('已选节点中有', 'Of the selected nodes,')} {blocked.size} {tr('个缺少前置，订阅会跳过这些节点。点击节点下方的提示可定位缺少的前置，请按需手动勾选。', 'are missing prerequisites and will be skipped in subscriptions. Click the hint under each node to locate and select the missing ones.')}
                  </div>
                )}
                {missingCount > 0 && (
                  <div className="m-subtle p-3 rounded-xl text-xs flex flex-wrap items-center justify-between gap-2">
                    <span>{tr('另有', 'Another')} {missingCount} {tr('个已选节点暂不在目录中，保存时会保留。全不选会一并移除。', 'selected nodes are missing from the catalog. Saving keeps them. Deselect all removes them too.')}</span>
                    <button type="button" className="underline" onClick={() => {
                      patch({ selectedKeys: draft.selectedKeys.filter(key => catalogIndex.has(key)) })
                    }}>{tr('移除不可用节点', 'Remove unavailable nodes')}</button>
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
                      placeholder={tr('搜索节点名称或协议...', 'Search node names or protocols…')}
                    />
                  </div>
                  {nodeSearch && (
                    <button type="button" className="text-xs underline" onClick={() => setNodeSearch('')}>{tr('清除搜索', 'Clear search')}</button>
                  )}
                  <button
                    type="button"
                    onClick={() => setSortMode((v) => !v)}
                    className={`px-3 py-1.5 rounded-xl border font-medium inline-flex items-center gap-1.5 cursor-pointer transition ${
                      sortMode ? 'm-cocoa border-transparent' : 'm-subtle m-border'
                    }`}
                  >
                    <ArrowUpDown className="w-3.5 h-3.5" />
                    {tr('排序模式', 'Reorder')}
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
                        {g === 'ALL' ? tr('全部', 'All') : g}
                      </button>
                    )
                  })}
                </div>

                <div className="text-[11px] m-muted space-y-1">
                  <p>{tr('倍率留空沿用服务器设置，填 0 表示免费。外部节点的倍率仅用于订阅展示。', 'Leave the multiplier blank to use the server setting, or enter 0 for free data. Multipliers for external nodes are for display only.')}</p>
                  <p>{tr('自管线路可以单独限速、限制连接数和每周期用量。总额度用完会停用全部自管线路，单线用完只停该线路。外部线路由提供方管理。', 'Self-hosted routes can have individual limits on speed, connections and data per cycle. Reaching a route\'s cap disables only that route. Reaching the total cap disables all self-hosted routes. Providers manage external routes.')}</p>
                </div>
                <div className="rounded-2xl border m-border overflow-x-auto">
                  <table className="w-full text-[11px] min-w-[620px]">
                    <thead>
                      <tr className="border-b m-border m-muted text-left" style={{ background: 'var(--m-subtle)' }}>
                        <th className="py-2 px-3 font-medium">
                          {draft.usePlanNodeNames ? tr('套餐内节点名称 (留空用原名)', 'Node name in plan (blank keeps original)') : tr('原节点名称', 'Original node name')}
                        </th>
                        {nodeNumberFields.map(([field, label]) => (
                          <th key={field} className="py-2 px-2 font-medium w-24">{label}</th>
                        ))}
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--m-border)]">
                      {filteredCatalog.length === 0 ? (
                        <tr>
                          <td colSpan={5} className="py-8 text-center m-muted">
                            {tr('没有匹配的节点，请先在「节点管理」创建或导入节点', 'No matching nodes. Create or import nodes under Nodes first.')}
                          </td>
                        </tr>
                      ) : (
                        filteredCatalog.map((item) => {
                          const selected = selection.has(item.key)
                          const required = blocked.get(item.key)
                          const parent = required ?? (item.dialer_key ? catalogIndex.get(item.dialer_key) : undefined)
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
                                        title={tr('上移', 'Move up')}
                                      >
                                        <ArrowUp className="w-2.5 h-2.5" />
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => moveSelectedKey(item.key, 1)}
                                        className="p-0.5 rounded m-subtle hover:opacity-80 cursor-pointer"
                                        title={tr('下移', 'Move down')}
                                      >
                                        <ArrowDown className="w-2.5 h-2.5" />
                                      </button>
                                    </div>
                                  )}
                                  <button
                                    type="button"
                                    onClick={() => toggleNodeKey(item.key)}
                                    aria-pressed={selected}
                                    aria-label={tr('选择节点 {0}', 'Select node {0}', item.name)}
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
                                    {item.source === 'self' ? tr('自管', 'Self-hosted') : tr('提供方管理', 'Provider-managed')}
                                  </span>
                                  {item.hidden_landing && (
                                    <span className="m-amber-pill rounded px-1 shrink-0">{tr('自动时隐藏', 'Hidden in auto mode')}</span>
                                  )}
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
                                {parent && (
                                  <button type="button" className={`mt-1 ml-6 max-w-full text-left underline break-all ${required ? 'm-amber-pill px-1.5 rounded' : 'm-muted'}`}
                                    onClick={() => locateNode(parent.key)}>
                                    {required ? tr('定位缺少的前置', 'Locate missing prerequisite') : tr('查看前置', 'View prerequisite')} · {parent.name}
                                  </button>
                                )}
                              </td>
                              {nodeNumberFields.map(([field, label]) => item.source !== 'self' && field !== 'multiplier' ? (
                                <td key={field} className="text-center m-muted" aria-label={tr('由提供方管理', 'Managed by provider')}>—</td>
                              ) : (
                                <td key={field} className="py-2 px-2">
                                  <div className="flex items-center gap-1">
                                    <input
                                      inputMode={field === 'max_conns' ? 'numeric' : 'decimal'}
                                      className="m-input w-full min-w-0 py-1 px-2 text-center font-mono text-[11px]"
                                      value={ov[field] ?? ''}
                                      placeholder={field === 'multiplier' ? String(item.multiplier) : '∞'}
                                      aria-label={`${item.name} ${label}${field === 'multiplier' ? tr('，默认 {0}', ', default {0}', item.multiplier) : ''}`}
                                      onChange={(e) => updateNodeItem(item.key, { [field]: e.currentTarget.value })}
                                    />
                                    {field === 'multiplier' && <span className="m-muted font-mono">×</span>}
                                  </div>
                                </td>
                              ))}
                            </tr>
                          )
                        })
                      )}
                    </tbody>
                  </table>
                </div>
                <div className="text-[11px] m-muted">
                  {tr('自建节点与外部节点可以混排，排序模式决定订阅下发顺序。', 'Mix self-hosted and external nodes. Reorder them to set their order in subscriptions.')}
                </div>
              </fieldset>
              </>
            )}
          </div>
        </div>

        {conflict && (
          <div role="alert" className="mx-6 mb-2 m-amber-pill rounded-xl p-3 text-xs flex flex-wrap gap-2 justify-between">
            <span>{tr('套餐已被其他操作修改，本次未保存。草稿仍保留在这里。', 'The plan changed elsewhere. Your changes weren\'t saved, but your draft is still here.')}</span>
            <button type="button" className="underline" onClick={async () => {
              if (await confirm({ title: tr('重新加载套餐列表？', 'Reload plans?'), message: tr('当前草稿将被丢弃。', 'Your current draft will be discarded.'), confirmLabel: tr('丢弃并重新加载', 'Discard and reload'), danger: true })) onReload()
            }}>{tr('重新加载', 'Reload')}</button>
          </div>
        )}

        {pendingRules && <div className="mx-5 mb-2 flex flex-wrap items-center justify-between gap-2 rounded-xl m-amber-pill px-4 py-2 text-[13px]">
          <span>{tr('自动降速、转发授权和单线限制尚未启用。普通保存会保留原执行方式。', 'Automatic throttling, forwarding permissions and per-route limits aren\'t active yet. Saving normally keeps the current behavior.')}</span>
          <button type="button" onClick={() => save(true)} className="underline font-semibold cursor-pointer">{tr('预览并启用规则', 'Preview and activate rules')}</button>
        </div>}
        <div className="px-6 py-3.5 border-t m-border flex flex-wrap items-center justify-between gap-2 text-xs shrink-0">
          <div className="m-muted text-[11px]">
            {dirtyLabels.length === 0 ? tr('没有未保存的改动', 'No unsaved changes') : tr('未保存: {0}', 'Unsaved: {0}', dirtyLabels.join('、'))}
          </div>
          <div className="flex items-center gap-2">
            {dirtyLabels.length > 0 && (
              <button
                type="button"
                onClick={() => setDraft(initialDraft)}
                className="px-3.5 py-1.5 rounded-xl m-muted hover:opacity-80 cursor-pointer"
              >
                {tr('撤销', 'Undo')}
              </button>
            )}
            <button
              type="button"
              onClick={handleClose}
              className="px-4 py-1.5 rounded-xl m-subtle border m-border font-medium cursor-pointer"
            >
              {tr('取消', 'Cancel')}
            </button>
            <button
              type="button"
              disabled={saving}
              data-plan-save="true"
              onClick={() => save()}
              className="px-5 py-1.5 rounded-xl m-cocoa font-semibold cursor-pointer disabled:opacity-50"
            >
              {saving ? tr('保存中...', 'Saving…') : draft.repairing ? tr('保存并修复', 'Save and repair') : tr('保存', 'Save')}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}
