import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  CalendarClock,
  ChevronDown,
  ChevronUp,
  Coins,
  Eye,
  EyeOff,
  Gauge,
  RefreshCw,
  RotateCcw,
  Save,
} from 'lucide-react'
import { apiFetch, formatBytes } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { RegionFlag } from '@shared/Flags'
import { fetchSwr, hasSwrCache, readSwrCache, writeSwrCache } from '@shared/swrCache'
import type { NodeSummary, ToastFn } from '../types'
import { assetSettings } from './settings/settingsDraft'
import { editedRates, editNodeBilling, nodeBillingDraft, nodeBillingFields, previewNodeValuationCNY, remainingNodeEdits, type NodeDraft } from './nodeBilling'

export { previewNodeValuationCNY }

export const DEFAULT_FX_RATES: Record<string, number> = {
  CNY: 1.0,
  USD: 7.25,
  EUR: 7.85,
  GBP: 9.2,
  HKD: 0.93,
  JPY: 0.048,
  TWD: 0.225,
  SGD: 5.4,
  AUD: 4.75,
  CAD: 5.2,
}

export const CURRENCY_OPTIONS = [
  { value: 'USD', label: '$ 美元 (USD)' },
  { value: 'CNY', label: '¥ 人民币 (CNY)' },
  { value: 'EUR', label: '€ 欧元 (EUR)' },
  { value: 'GBP', label: '£ 英镑 (GBP)' },
  { value: 'HKD', label: 'HK$ 港币 (HKD)' },
  { value: 'JPY', label: 'JP¥ 日元 (JPY)' },
  { value: 'TWD', label: 'NT$ 台币 (TWD)' },
  { value: 'SGD', label: 'S$ 新元 (SGD)' },
  { value: 'AUD', label: 'A$ 澳元 (AUD)' },
  { value: 'CAD', label: 'C$ 加元 (CAD)' },
]

export const BILLING_CYCLE_OPTIONS = [
  { value: 'monthly', label: '月付 (1 个月)' },
  { value: 'quarterly', label: '季付 (3 个月)' },
  { value: 'semiannual', label: '半年付 (6 个月)' },
  { value: 'yearly', label: '年付 (12 个月)' },
  { value: 'biennial', label: '两年付 (24 个月)' },
  { value: 'triennial', label: '三年付 (36 个月)' },
  { value: 'onetime', label: '永久 / 一次性买断' },
  { value: 'free', label: '免费机器' },
]

export const TRAFFIC_CALC_OPTIONS = [
  { value: 'both', label: '上行 + 下行 (双向计费)' },
  { value: 'up_only', label: '仅上行 (单向出站)' },
  { value: 'down_only', label: '仅下行 (单向入站)' },
  { value: 'max', label: '上下行取大值 (Max)' },
]

export function currencySymbol(code: string): string {
  switch ((code || '').toUpperCase()) {
    case 'CNY':
    case 'RMB':
      return '¥'
    case 'USD':
      return '$'
    case 'EUR':
      return '€'
    case 'GBP':
      return '£'
    case 'HKD':
      return 'HK$'
    case 'JPY':
      return 'JP¥'
    case 'TWD':
      return 'NT$'
    case 'SGD':
      return 'S$'
    case 'AUD':
      return 'A$'
    case 'CAD':
      return 'C$'
    default:
      return '$'
  }
}

export function cycleShortLabel(cycle: string): string {
  switch ((cycle || '').toLowerCase()) {
    case 'quarterly':
      return '季'
    case 'semiannual':
      return '半年'
    case 'yearly':
      return '年'
    case 'biennial':
      return '2年'
    case 'triennial':
      return '3年'
    case 'onetime':
      return '永久'
    case 'free':
      return '免费'
    default:
      return '月'
  }
}

export function calcModeShortLabel(mode?: string): string {
  switch ((mode || 'both').toLowerCase()) {
    case 'up_only':
      return '仅上行'
    case 'down_only':
      return '仅下行'
    case 'max':
      return '取单向最大'
    default:
      return '双向'
  }
}

function parseFXRates(raw?: string): Record<string, number> {
  const merged: Record<string, number> = { ...DEFAULT_FX_RATES }
  if (!raw) return merged
  try {
    const parsed = JSON.parse(raw)
    if (parsed && typeof parsed === 'object') {
      for (const [k, v] of Object.entries(parsed)) {
        const num = Number(v)
        if (k && Number.isFinite(num) && num > 0) {
          merged[k.toUpperCase()] = num
        }
      }
    }
  } catch {
    // ignore malformed json
  }
  merged.CNY = 1.0
  return merged
}

interface NodeEditor {
  expandedId: number | null
  drafts: Record<number, Partial<NodeDraft>>
}

interface Props {
  settings: Record<string, string>
  setVal: (k: string, v: string) => void
  saveSettings: (keys: readonly string[]) => Promise<boolean>
  saving: boolean
  notify: ToastFn
}

const FX_EDIT_KEYS = ['USD', 'EUR', 'GBP', 'HKD', 'JPY', 'TWD', 'SGD', 'AUD', 'CAD'] as const

function fxValues(rates: Record<string, number>): Record<string, string> {
  return Object.fromEntries(FX_EDIT_KEYS.map(code => [code, String(rates[code])]))
}

export const ProbeTrafficValuePanel: React.FC<Props> = ({ settings, setVal, saveSettings, saving, notify }) => {
  const [nodes, setNodes] = useState<NodeSummary[]>(() => readSwrCache<NodeSummary[]>('./api/nodes') || [])
  const [loadingNodes, setLoadingNodes] = useState<boolean>(() => !hasSwrCache('./api/nodes'))
  const [{ expandedId, drafts }, setEditor] = useState<NodeEditor>({ expandedId: null, drafts: {} })
  const [savingNodeId, setSavingNodeId] = useState<number | null>(null)
  const writing = useRef(false)
  const lastSerializedFxRef = useRef<string>(settings.fx_rates_json || '')
  const [fxInputs, setFxInputs] = useState(() => fxValues(parseFXRates(settings.fx_rates_json)))

  useEffect(() => {
    const incoming = settings.fx_rates_json || ''
    if (incoming === lastSerializedFxRef.current) return
    lastSerializedFxRef.current = incoming
    setFxInputs(fxValues(parseFXRates(incoming)))
  }, [settings.fx_rates_json])

  const loadNodes = useCallback(async () => {
    setLoadingNodes(true)
    try {
      const list = await fetchSwr<NodeSummary[]>('./api/nodes')
      if (!Array.isArray(list)) throw new Error('服务器列表格式无效')
      setNodes(readSwrCache<NodeSummary[]>('./api/nodes') ?? list)
    } catch (e: any) {
      if (e?.name === 'AbortError') return
      notify(e.message || '加载服务器流量与价值列表失败', 'err')
    } finally {
      setLoadingNodes(false)
    }
  }, [notify])

  useEffect(() => {
    loadNodes()
  }, [loadNodes])

  const savedRates = useMemo(() => parseFXRates(settings.fx_rates_json), [settings.fx_rates_json])
  const draftRates = useMemo(() => editedRates(savedRates, fxInputs), [savedRates, fxInputs])
  const liveFxRates = draftRates ?? savedRates

  const assetCurrency = (settings.probe_asset_currency || 'CNY').toUpperCase()
  const assetSym = currencySymbol(assetCurrency)
  const assetDivisor = assetCurrency === 'CNY' ? 1 : liveFxRates[assetCurrency] || 1

  const convertCNY = useCallback(
    (cny: number) => Math.round((cny / assetDivisor) * 100) / 100,
    [assetDivisor],
  )

  // --- 汇总和节点详情共用同一时刻的估值，不重复计算续费周期 ---
  const rows = useMemo(() => {
    const now = new Date()
    return nodes.map(n => {
      const d = { ...nodeBillingDraft(n, true), ...drafts[n.id] }
      const expiry = drafts[n.id]?.expireDate ?? n.billing_expire_at ?? ''
      const previewVal = previewNodeValuationCNY(d.currency, Number(d.amount), d.cycle, expiry, d.autoRenew, liveFxRates, now)
      return { n, d, previewVal }
    })
  }, [nodes, drafts, liveFxRates])

  const fleetTotals = useMemo(() => {
    let monthlyCNY = 0
    let yearlyCNY = 0
    let remainingCNY = 0
    let pricedCount = 0
    let quotaCount = 0
    for (const { n, d, previewVal: v } of rows) {
      if ((n.monthly_quota_bytes || 0) > 0) quotaCount++
      if (Number(d.amount) > 0 && d.cycle !== 'free') pricedCount++
      monthlyCNY += v.monthlyCNY
      yearlyCNY += v.yearlyCNY
      remainingCNY += v.remainingCNY
    }
    return {
      monthly: convertCNY(monthlyCNY),
      yearly: convertCNY(yearlyCNY),
      remaining: convertCNY(remainingCNY),
      pricedCount,
      quotaCount,
    }
  }, [rows, convertCNY])

  const updateFxInput = (code: string, raw: string) => {
    const nextInputs = { ...fxInputs, [code]: raw }
    setFxInputs(nextInputs)
    const nextObj = editedRates(savedRates, nextInputs)
    if (!nextObj) return
    const serialized = JSON.stringify(nextObj)
    lastSerializedFxRef.current = serialized
    setVal('fx_rates_json', serialized)
  }

  const resetDefaultFx = () => {
    setFxInputs(fxValues(DEFAULT_FX_RATES))
    const serialized = JSON.stringify(DEFAULT_FX_RATES)
    lastSerializedFxRef.current = serialized
    setVal('fx_rates_json', serialized)
    notify('已填入默认汇率表，点击「保存价值与汇率设置」后生效')
  }

  const toggleExpand = (n: NodeSummary) => {
    setEditor(prev => ({ ...prev, expandedId: prev.expandedId === n.id ? null : n.id }))
  }

  const patchDraft = (node: NodeSummary, patch: Partial<NodeDraft>) => {
    const initial = nodeBillingDraft(node, true)
    const saving = savingNodeId === node.id
    setEditor(prev => ({
      ...prev,
      drafts: { ...prev.drafts, [node.id]: editNodeBilling(initial, prev.drafts[node.id] ?? {}, patch, saving) },
    }))
  }

  // --- 仅收起刚保存且没有后续输入的节点，不打断正在编辑的其他节点 ---
  const finishDraft = (id: number, sent?: Partial<NodeDraft>) => {
    setEditor(prev => {
      const next = { ...prev.drafts }
      const remaining = sent ? remainingNodeEdits(next[id] ?? {}, sent) : {}
      if (Object.keys(remaining).length) return { ...prev, drafts: { ...next, [id]: remaining } }
      delete next[id]
      return { drafts: next, expandedId: prev.expandedId === id ? null : prev.expandedId }
    })
  }

  const saveNode = async (n: NodeSummary, visibilityOnly = false) => {
    if (writing.current) return
    const sent = drafts[n.id] ?? {}
    const initial = nodeBillingDraft(n, true)
    writing.current = true
    setSavingNodeId(n.id)
    try {
      const fields = visibilityOnly
        ? { public_visible: !n.public_visible }
        : nodeBillingFields({ ...initial, ...sent }, initial)
      if (!Object.keys(fields).length) {
        notify('当前节点没有待保存的修改')
        return
      }
      const reply = await apiFetch<{ ok: boolean }>(`./api/nodes/${n.id}`, {
        method: 'PUT',
        body: JSON.stringify(fields),
      })
      if (reply?.ok !== true) throw new Error('未收到服务器保存确认，请刷新核对')

      // --- 先替换旧缓存，再读取重算后的统计，避免复用保存前的查询 ---
      const latest = readSwrCache<NodeSummary[]>('./api/nodes') ?? nodes
      const updated = latest.map(row => row.id === n.id ? { ...row, ...fields } : row)
      setNodes(writeSwrCache('./api/nodes', updated))
      if (visibilityOnly) {
        notify(n.public_visible ? `已将「${n.name}」从公共探针隐藏` : `已在公共探针恢复展示「${n.name}」`)
      } else {
        finishDraft(n.id, sent)
        notify(`「${n.name}」本次提交的流量与价值设置已保存`)
      }
      await loadNodes()
    } catch (e: any) {
      notify(e.message || '保存服务器设置失败', 'err')
    } finally {
      writing.current = false
      setSavingNodeId(null)
    }
  }

  return (
    <div className="space-y-4">
      {/* Card 1: Server Asset Valuation & Multi-Currency FX Rates */}
      <div className="m-card p-6 space-y-5" data-probe-asset-card="true">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <div className="text-sm font-bold flex items-center gap-2">
              <Coins className="w-4 h-4" />
              <span>服务器资产价值、残值折算与多币种汇率</span>
            </div>
            <div className="text-xs m-muted mt-0.5">
              控制公共探针顶部「资产概览」卡片的展示币种、统计口径与单机剩余价值（残值）计算汇率，修改后立即热广播至全站。
            </div>
          </div>
          <button
            type="button"
            onClick={resetDefaultFx}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            <span>恢复默认汇率</span>
          </button>
        </div>

        {/* Live 4-KPI Preview Strip */}
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-3" data-asset-summary-strip="true">
          <div className="p-3.5 rounded-2xl m-subtle border m-border">
            <div className="text-[11px] m-muted">月均费用折算</div>
            <div className="text-lg font-bold font-mono mt-1">
              {assetSym} {fleetTotals.monthly.toFixed(2)}
            </div>
            <div className="text-[10.5px] m-muted mt-0.5">按各机周期平摊至每月</div>
          </div>
          <div className="p-3.5 rounded-2xl m-subtle border m-border">
            <div className="text-[11px] m-muted">年化总投入</div>
            <div className="text-lg font-bold font-mono mt-1">
              {assetSym} {fleetTotals.yearly.toFixed(2)}
            </div>
            <div className="text-[10.5px] m-muted mt-0.5">年度周期性续费总成本</div>
          </div>
          <div className="p-3.5 rounded-2xl m-subtle border m-border">
            <div className="text-[11px] m-muted">当前总剩余价值（残值）</div>
            <div className="text-lg font-bold font-mono mt-1" style={{ color: 'var(--m-teal)' }}>
              {assetSym} {fleetTotals.remaining.toFixed(2)}
            </div>
            <div className="text-[10.5px] m-muted mt-0.5">按剩余天数比例 + 买断价实时核算</div>
          </div>
          <div className="p-3.5 rounded-2xl m-subtle border m-border">
            <div className="text-[11px] m-muted">已配置资产 / 配额机器</div>
            <div className="text-lg font-bold font-mono mt-1">
              {fleetTotals.pricedCount} / {nodes.length}
            </div>
            <div className="text-[10.5px] m-muted mt-0.5">已设月流量限额：{fleetTotals.quotaCount} 台</div>
          </div>
        </div>

        {/* Asset Display Policy */}
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 items-end">
          <div>
            <label className="block m-muted mb-1.5">资产概览展示币种</label>
            <SkinSelect
              value={assetCurrency}
              onChange={(v) => setVal('probe_asset_currency', v)}
              options={[
                { value: 'CNY', label: '¥ 人民币 (CNY)' },
                { value: 'USD', label: '$ 美元 (USD)' },
                { value: 'EUR', label: '€ 欧元 (EUR)' },
                { value: 'HKD', label: 'HK$ 港币 (HKD)' },
              ]}
              className="w-full"
              testId="probe-asset-currency"
            />
          </div>
          <div>
            <label className="block m-muted mb-1.5">首页资产卡片主指标</label>
            <SkinSelect
              value={settings.probe_asset_period || 'monthly'}
              onChange={(v) => setVal('probe_asset_period', v)}
              options={[
                { value: 'monthly', label: '按月折算费用（附带残值）' },
                { value: 'yearly', label: '按年折算费用（附带残值）' },
                { value: 'remaining', label: '实时总剩余价值（附带月均）' },
              ]}
              className="w-full"
              testId="probe-asset-period"
            />
          </div>
          <label className="flex items-center gap-2 px-3.5 py-2.5 rounded-xl m-subtle cursor-pointer border m-border">
            <input
              type="checkbox"
              checked={settings.probe_show_remaining_value !== 'false'}
              onChange={(e) => setVal('probe_show_remaining_value', e.target.checked ? 'true' : 'false')}
            />
            <span>卡片与详情页显示单机剩余价值</span>
          </label>
        </div>

        {/* Multi-Currency Exchange Rate Grid */}
        <div className="space-y-2">
          <div className="text-xs font-medium m-muted">自定义汇率表（1 单位外币 ≈ 人民币 CNY，基准 CNY = 1.00）</div>
          <div className="grid grid-cols-3 sm:grid-cols-5 lg:grid-cols-9 gap-2.5">
            {FX_EDIT_KEYS.map((code) => (
              <div key={code} className="space-y-1">
                <label className="block text-[11px] font-mono m-muted">
                  {code} ({currencySymbol(code)})
                </label>
                <input
                  type="number"
                  step="any"
                  min="0"
                  data-fx-input={code}
                  className="m-input w-full font-mono text-xs py-1.5 px-2.5"
                  value={fxInputs[code] ?? ''}
                  onChange={(e) => updateFxInput(code, e.target.value)}
                />
              </div>
            ))}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-3">
          <button
            type="button"
            disabled={saving || !draftRates}
            data-save-asset-fx-btn="true"
            onClick={() => saveSettings(assetSettings)}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-60"
          >
            <Save className="w-3.5 h-3.5" />
            <span>保存价值与汇率设置</span>
          </button>
          {!draftRates && <span role="alert">汇率必须大于 0，当前预览使用上一次有效输入。</span>}
          {settings.probe_show_billing !== 'true' && (
            <span className="text-[11.5px] m-muted">
              如需公开资产与价值徽章，请在上方勾选「公开显示 VPS 续费价格与资产概览」，再保存探针全局设置。
            </span>
          )}
        </div>
      </div>

      {/* Card 2: Per-Server Traffic Quota, Calibration & Value Console */}
      <div className="m-card p-6 space-y-4" data-probe-nodes-traffic-card="true">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div className="text-sm font-bold flex items-center gap-2">
              <Gauge className="w-4 h-4" />
              <span>各服务器月流量配额、校准与价值管理</span>
            </div>
            <div className="text-xs m-muted mt-0.5">
              直接在探针后台配置每台机器的月流量上限（GB/TB）、双向/单向/Max 计费口径、重置日、统计网卡、上下行流量校正，以及续费价格、周期、到期日与自动续费。
            </div>
          </div>
          <button
            type="button"
            onClick={() => void loadNodes()}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer hover:opacity-85"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loadingNodes ? 'animate-spin' : ''}`} />
            <span>刷新实测流量</span>
          </button>
        </div>

        {loadingNodes && nodes.length === 0 ? (
          <div className="text-xs m-muted py-6 text-center">正在加载服务器列表...</div>
        ) : nodes.length === 0 ? (
          <div className="text-xs m-muted py-6 text-center rounded-2xl m-subtle border m-border">
            暂无纳管服务器，请先在「服务管理」中添加服务器。
          </div>
        ) : (
          <div className="space-y-3">
            {rows.map(({ n, d, previewVal }) => {
              const isOpen = expandedId === n.id
              const usedBytes = n.monthly_used_bytes || 0
              const quotaBytes = n.monthly_quota_bytes || 0
              const pct = quotaBytes > 0 ? Math.min(100, (usedBytes / quotaBytes) * 100) : 0
              const remConv = convertCNY(previewVal.remainingCNY)
              const monthlyConv = convertCNY(previewVal.monthlyCNY)
              const yearlyConv = convertCNY(previewVal.yearlyCNY)

              const priceBadge =
                (n.billing_cycle || '').toLowerCase() === 'free' || (n.billing_amount || 0) <= 0
                  ? '免费'
                  : `${currencySymbol(n.billing_currency)}${(n.billing_amount || 0).toFixed(2)}/${cycleShortLabel(n.billing_cycle)}`

              return (
                <div
                  key={n.id}
                  data-probe-node-tv-row={n.id}
                  className="rounded-2xl m-subtle border m-border overflow-hidden"
                >
                  {/* Summary Row */}
                  <div className="p-4 flex flex-wrap items-center justify-between gap-3">
                    <div className="flex items-center gap-3 min-w-[200px]">
                      <span
                        className="w-2.5 h-2.5 rounded-full shrink-0"
                        style={{ backgroundColor: n.online ? 'var(--m-teal)' : '#ef4444' }}
                        title={n.online ? '在线' : '离线'}
                      />
                      <RegionFlag code={n.region_code} />
                      <div className="min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                          <span className="font-semibold text-[13.5px] truncate">{n.name}</span>
                          <span className="px-1.5 py-0.5 rounded-md text-[10px] border m-border m-muted">
                            {n.group_name || 'Default'}
                          </span>
                          {!n.public_visible && (
                            <span className="px-1.5 py-0.5 rounded-md text-[10px] bg-amber-500/15 text-amber-600 dark:text-amber-400">
                              探针已隐藏
                            </span>
                          )}
                        </div>
                        <div className="text-[11px] m-muted mt-0.5 flex flex-wrap items-center gap-x-2.5 gap-y-0.5">
                          <span>
                            流量：{formatBytes(usedBytes)} / {quotaBytes > 0 ? formatBytes(quotaBytes) : '不限'}
                            {quotaBytes > 0 ? ` (${pct.toFixed(1)}%)` : ''}
                          </span>
                          <span>口径：{calcModeShortLabel(n.traffic_calc_mode)}</span>
                          <span>每月 {n.quota_reset_day || 1} 日重置</span>
                          {n.nic_interface && <span>网卡：{n.nic_interface}</span>}
                        </div>
                      </div>
                    </div>

                    {/* Billing & Remaining Value Summary Pills */}
                    <div className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="px-2.5 py-1 rounded-xl border m-border font-mono font-medium">
                        {priceBadge}
                        {n.billing_auto_renew ? ' · 自动续费' : ''}
                      </span>
                      {n.effective_expire_date && (
                        <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-xl border m-border m-muted font-mono text-[11px]">
                          <CalendarClock className="w-3 h-3" />
                          <span>
                            {n.effective_expire_date}
                            {typeof n.expire_days === 'number' ? ` (${n.expire_days}天)` : ''}
                          </span>
                        </span>
                      )}
                      {(n.remaining_cny || 0) > 0 && (
                        <span
                          className="px-2.5 py-1 rounded-xl font-mono text-[11px] font-semibold"
                          style={{
                            backgroundColor: 'color-mix(in srgb, var(--m-teal) 14%, transparent)',
                            color: 'var(--m-teal)',
                          }}
                        >
                          残值 {assetSym}
                          {convertCNY(n.remaining_cny || 0).toFixed(2)}
                        </span>
                      )}

                      <button
                        type="button"
                        disabled={savingNodeId !== null}
                        onClick={() => saveNode(n, true)}
                        title={n.public_visible ? '点击在公共探针隐藏' : '点击在公共探针显示'}
                        className="p-1.5 rounded-xl border m-border m-muted hover:opacity-80 cursor-pointer"
                      >
                        {n.public_visible ? <Eye className="w-3.5 h-3.5" /> : <EyeOff className="w-3.5 h-3.5" />}
                      </button>

                      <button
                        type="button"
                        data-edit-node-tv-btn={n.id}
                        onClick={() => toggleExpand(n)}
                        className="inline-flex items-center gap-1 px-3 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
                      >
                        <span>{isOpen ? '收起' : '配置流量与价值'}</span>
                        {isOpen ? <ChevronUp className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
                      </button>
                    </div>
                  </div>

                  {/* Expanded Dual-Column CF-Parity Editor */}
                  {isOpen && (
                    <div
                      data-node-tv-editor={n.id}
                      className="px-4 pb-4 pt-3 border-t m-border space-y-4"
                      style={{ backgroundColor: 'color-mix(in srgb, var(--m-card) 55%, transparent)' }}
                    >
                      <div className="grid grid-cols-1 lg:grid-cols-2 gap-5">
                        {/* Left Column: Traffic Quota, Mode, Reset Day, NIC & RX/TX Calibration */}
                        <div className="space-y-3 p-4 rounded-2xl border m-border m-subtle">
                          <div className="text-xs font-bold flex items-center justify-between">
                            <span>月流量配额、计费口径与校正</span>
                            <span className="font-mono text-[11px] m-muted font-normal">
                              周期起点：{n.cycle_start_date || '本月 1 日'}
                            </span>
                          </div>

                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">月流量限制（0 = 不限）</label>
                              <div className="flex gap-1.5">
                                <input
                                  type="number"
                                  step="0.1"
                                  min="0"
                                  data-tv-quota-val={n.id}
                                  className="m-input flex-1 font-mono"
                                  value={d.quotaValue}
                                  onChange={(e) => patchDraft(n, { quotaValue: e.target.value })}
                                />
                                <div className="w-20 shrink-0">
                                  <SkinSelect
                                    value={d.quotaUnit}
                                    onChange={(v) => patchDraft(n, { quotaUnit: v as 'GB' | 'TB' })}
                                    options={[
                                      { value: 'GB', label: 'GB' },
                                      { value: 'TB', label: 'TB' },
                                    ]}
                                    className="w-full"
                                    testId={`tv-quota-unit-${n.id}`}
                                  />
                                </div>
                              </div>
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">月流量计算类型</label>
                              <SkinSelect
                                value={d.calcMode}
                                onChange={(v) => patchDraft(n, { calcMode: v })}
                                options={TRAFFIC_CALC_OPTIONS}
                                className="w-full"
                                testId={`tv-calc-mode-${n.id}`}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">月流量重置日（1–28 号）</label>
                              <input
                                type="number"
                                min={1}
                                max={28}
                                data-tv-reset-day={n.id}
                                className="m-input w-full font-mono"
                                value={d.resetDay}
                                onChange={(e) => patchDraft(n, { resetDay: e.target.value })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">统计网卡（留空自动聚合）</label>
                              <input
                                className="m-input w-full font-mono"
                                placeholder="如 eth0 或 eth0,ens3"
                                value={d.nic}
                                onChange={(e) => patchDraft(n, { nic: e.target.value })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">下行流量校正偏移（GB，支持正负）</label>
                              <input
                                type="number"
                                step="0.1"
                                data-tv-offset-rx={n.id}
                                className="m-input w-full font-mono"
                                value={d.offsetRxGB}
                                onChange={(e) => patchDraft(n, { offsetRxGB: e.target.value })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">上行流量校正偏移（GB，支持正负）</label>
                              <input
                                type="number"
                                step="0.1"
                                data-tv-offset-tx={n.id}
                                className="m-input w-full font-mono"
                                value={d.offsetTxGB}
                                onChange={(e) => patchDraft(n, { offsetTxGB: e.target.value })}
                              />
                            </div>
                          </div>

                          <div className="text-[11px] m-muted pt-1 border-t m-border flex flex-wrap justify-between gap-2 font-mono">
                            <span>
                              本周期原始实测：↓ {formatBytes(n.raw_monthly_rx_bytes || 0)} · ↑{' '}
                              {formatBytes(n.raw_monthly_tx_bytes || 0)}
                            </span>
                            <span>
                              当前计费已用：{formatBytes(usedBytes)}
                            </span>
                          </div>
                        </div>

                        {/* Right Column: Server Billing, Cycle, Expiry, Auto-Renew & Live Value Preview */}
                        <div className="space-y-3 p-4 rounded-2xl border m-border m-subtle">
                          <div className="text-xs font-bold flex items-center justify-between">
                            <span>服务器价值、计费周期与续费</span>
                            <span className="font-mono text-[11px]" style={{ color: 'var(--m-teal)' }}>
                              实时残值 {assetSym}
                              {remConv.toFixed(2)}
                            </span>
                          </div>

                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">计费币种</label>
                              <SkinSelect
                                value={d.currency}
                                onChange={(v) => patchDraft(n, { currency: v })}
                                options={CURRENCY_OPTIONS}
                                className="w-full"
                                testId={`tv-currency-${n.id}`}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">单周期价格</label>
                              <input
                                type="number"
                                step="0.01"
                                min="0"
                                data-tv-amount={n.id}
                                className="m-input w-full font-mono"
                                value={d.amount}
                                onChange={(e) => patchDraft(n, { amount: e.target.value })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">计费周期</label>
                              <SkinSelect
                                value={d.cycle}
                                onChange={(v) => patchDraft(n, { cycle: v })}
                                options={BILLING_CYCLE_OPTIONS}
                                className="w-full"
                                testId={`tv-cycle-${n.id}`}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">
                                到期时间 {d.cycle === 'onetime' ? '（买断永久）' : '（留空不显示）'}
                              </label>
                              <input
                                type="date"
                                disabled={d.cycle === 'onetime'}
                                data-tv-expire={n.id}
                                className="m-input w-full disabled:opacity-50"
                                value={d.cycle === 'onetime' ? '' : d.expireDate}
                                onChange={(e) => patchDraft(n, { expireDate: e.target.value })}
                              />
                            </div>
                          </div>

                          <label className="flex items-center gap-2 px-3 py-2 rounded-xl border m-border cursor-pointer text-xs">
                            <input
                              type="checkbox"
                              disabled={d.cycle === 'onetime'}
                              data-tv-autorenew={n.id}
                              checked={d.cycle === 'onetime' ? false : d.autoRenew}
                              onChange={(e) => patchDraft(n, { autoRenew: e.target.checked })}
                            />
                            <span>自动续费（到期日过后自动按周期顺延剩余天数与剩余价值）</span>
                          </label>

                          <div className="text-[11px] m-muted pt-1 border-t m-border flex flex-wrap justify-between gap-2 font-mono">
                            <span>
                              折合月费：{assetSym}
                              {monthlyConv.toFixed(2)}/月 · 年化：{assetSym}
                              {yearlyConv.toFixed(2)}/年
                            </span>
                            <span>
                              {d.cycle === 'onetime'
                                ? '永久买断资产'
                                : previewVal.daysLeft !== null
                                  ? `预计剩余 ${previewVal.daysLeft} 天`
                                  : '未设置到期日'}
                            </span>
                          </div>
                        </div>
                      </div>

                      <div className="flex items-center justify-end gap-2">
                        <button
                          type="button"
                          disabled={savingNodeId === n.id}
                          onClick={() => finishDraft(n.id)}
                          className="px-3.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer"
                        >
                          取消
                        </button>
                        <button
                          type="button"
                          disabled={savingNodeId !== null}
                          data-save-node-tv-btn={n.id}
                          onClick={() => saveNode(n)}
                          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer disabled:opacity-60"
                        >
                          <Save className="w-3.5 h-3.5" />
                          <span>{savingNodeId === n.id ? '保存中...' : '保存此节点流量与价值'}</span>
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}
