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
import { fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import type { NodeSummary, ToastFn } from '../types'

const GIB = 1073741824
const TIB = 1024 * GIB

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

function cycleMonthsDays(cycle: string): { months: number; days: number } {
  switch ((cycle || '').toLowerCase()) {
    case 'quarterly':
      return { months: 3, days: 91.25 }
    case 'semiannual':
      return { months: 6, days: 182.5 }
    case 'yearly':
      return { months: 12, days: 365 }
    case 'biennial':
      return { months: 24, days: 730 }
    case 'triennial':
      return { months: 36, days: 1095 }
    case 'onetime':
    case 'free':
      return { months: 0, days: 0 }
    default:
      return { months: 1, days: 30 }
  }
}

export function previewNodeValuationCNY(
  currency: string,
  amount: number,
  cycle: string,
  expireDate: string,
  autoRenew: boolean,
  fxRates: Record<string, number>,
): { monthlyCNY: number; yearlyCNY: number; remainingCNY: number; daysLeft: number | null } {
  const c = (cycle || 'monthly').toLowerCase()
  const rate = fxRates[(currency || 'USD').toUpperCase()] || 1
  const priceCNY = Math.max(0, (Number(amount) || 0) * rate)

  if (c === 'onetime') {
    return { monthlyCNY: 0, yearlyCNY: 0, remainingCNY: priceCNY, daysLeft: null }
  }

  const { months, days } = cycleMonthsDays(c)
  const monthlyCNY = c === 'free' ? 0 : months > 0 ? priceCNY / months : priceCNY
  const yearlyCNY = c === 'free' ? 0 : monthlyCNY * 12

  let remainingCNY = 0
  let daysLeft: number | null = null
  if (expireDate && expireDate.trim() !== '') {
    const parsed = new Date(expireDate.includes('T') ? expireDate : `${expireDate}T00:00:00Z`)
    if (!Number.isNaN(parsed.getTime())) {
      const now = new Date()
      let eff = new Date(parsed.getTime())
      if (autoRenew && months > 0) {
        for (let i = 0; i < 120 && eff.getTime() <= now.getTime(); i++) {
          eff.setUTCMonth(eff.getUTCMonth() + months)
        }
      }
      const diffHours = (eff.getTime() - now.getTime()) / 3600000
      daysLeft = Math.max(0, Math.ceil(diffHours / 24))
      if (c !== 'free' && diffHours > 0 && days > 0 && priceCNY > 0) {
        const ratio = Math.min(1, diffHours / 24 / days)
        remainingCNY = priceCNY * ratio
      }
    }
  }
  return { monthlyCNY, yearlyCNY, remainingCNY, daysLeft }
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

interface NodeDraft {
  quotaValue: string
  quotaUnit: 'GB' | 'TB'
  calcMode: string
  resetDay: number
  nic: string
  offsetRxGB: string
  offsetTxGB: string
  currency: string
  amount: string
  cycle: string
  expireDate: string
  autoRenew: boolean
}

function nodeToDraft(n: NodeSummary): NodeDraft {
  const qBytes = n.monthly_quota_bytes || 0
  const useTB = qBytes >= TIB && qBytes % TIB === 0
  const quotaVal = qBytes <= 0 ? '0' : useTB ? String(qBytes / TIB) : String(Math.round((qBytes / GIB) * 100) / 100)
  return {
    quotaValue: quotaVal,
    quotaUnit: useTB ? 'TB' : 'GB',
    calcMode: n.traffic_calc_mode || 'both',
    resetDay: n.quota_reset_day >= 1 && n.quota_reset_day <= 28 ? n.quota_reset_day : 1,
    nic: n.nic_interface || '',
    offsetRxGB: String(Math.round(((n.traffic_offset_rx || 0) / GIB) * 100) / 100),
    offsetTxGB: String(Math.round(((n.traffic_offset_tx || 0) / GIB) * 100) / 100),
    currency: (n.billing_currency || 'USD').toUpperCase(),
    amount: String(n.billing_amount ?? 0),
    cycle: (n.billing_cycle || 'monthly').toLowerCase(),
    expireDate: n.billing_expire_at ? n.billing_expire_at.slice(0, 10) : '',
    autoRenew: !!n.billing_auto_renew,
  }
}

interface Props {
  settings: Record<string, string>
  setVal: (k: string, v: string) => void
  saveSettings: (keys: string[]) => Promise<void>
  saving: boolean
  notify: ToastFn
}

const FX_EDIT_KEYS = ['USD', 'EUR', 'GBP', 'HKD', 'JPY', 'TWD', 'SGD', 'AUD', 'CAD'] as const

export const ProbeTrafficValuePanel: React.FC<Props> = ({ settings, setVal, saveSettings, saving, notify }) => {
  const [nodes, setNodes] = useState<NodeSummary[]>(() => readSwrCache<NodeSummary[]>('./api/nodes') || [])
  const [loadingNodes, setLoadingNodes] = useState<boolean>(() => !hasSwrCache('./api/nodes'))
  const [expandedId, setExpandedId] = useState<number | null>(null)
  const [drafts, setDrafts] = useState<Record<number, NodeDraft>>({})
  const [savingNodeId, setSavingNodeId] = useState<number | null>(null)
  const lastSerializedFxRef = useRef<string>(settings.fx_rates_json || '')
  const [fxInputs, setFxInputs] = useState<Record<string, string>>(() => {
    const parsed = parseFXRates(settings.fx_rates_json)
    const out: Record<string, string> = {}
    for (const k of FX_EDIT_KEYS) out[k] = String(parsed[k] ?? DEFAULT_FX_RATES[k])
    return out
  })

  useEffect(() => {
    const incoming = settings.fx_rates_json || ''
    if (incoming === lastSerializedFxRef.current) return
    lastSerializedFxRef.current = incoming
    const parsed = parseFXRates(incoming)
    const out: Record<string, string> = {}
    for (const k of FX_EDIT_KEYS) out[k] = String(parsed[k] ?? DEFAULT_FX_RATES[k])
    setFxInputs(out)
  }, [settings.fx_rates_json])

  const loadNodes = useCallback(async (clearDrafts = false) => {
    setLoadingNodes(true)
    try {
      const list = await fetchSwr<NodeSummary[]>('./api/nodes')
      setNodes(Array.isArray(list) ? list : [])
      if (clearDrafts) setDrafts({})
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

  const liveFxRates = useMemo(() => {
    const out: Record<string, number> = { ...DEFAULT_FX_RATES }
    for (const k of FX_EDIT_KEYS) {
      const num = Number(fxInputs[k])
      if (Number.isFinite(num) && num > 0) out[k] = num
    }
    out.CNY = 1.0
    return out
  }, [fxInputs])

  const assetCurrency = (settings.probe_asset_currency || 'CNY').toUpperCase()
  const assetSym = currencySymbol(assetCurrency)
  const assetDivisor = assetCurrency === 'CNY' ? 1 : liveFxRates[assetCurrency] || 1

  const convertCNY = useCallback(
    (cny: number) => Math.round((cny / assetDivisor) * 100) / 100,
    [assetDivisor],
  )

  const fleetTotals = useMemo(() => {
    let monthlyCNY = 0
    let yearlyCNY = 0
    let remainingCNY = 0
    let pricedCount = 0
    let quotaCount = 0
    for (const n of nodes) {
      if ((n.monthly_quota_bytes || 0) > 0) quotaCount++
      const d = drafts[n.id]
      const cur = d ? d.currency : n.billing_currency || 'USD'
      const amt = d ? Number(d.amount) || 0 : n.billing_amount || 0
      const cyc = d ? d.cycle : n.billing_cycle || 'monthly'
      const exp = d ? d.expireDate : n.billing_expire_at ? n.billing_expire_at.slice(0, 10) : ''
      const ar = d ? d.autoRenew : !!n.billing_auto_renew
      if (amt > 0 && cyc !== 'free') pricedCount++
      const v = previewNodeValuationCNY(cur, amt, cyc, exp, ar, liveFxRates)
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
  }, [nodes, drafts, liveFxRates, convertCNY])

  const updateFxInput = (code: string, raw: string) => {
    const nextInputs = { ...fxInputs, [code]: raw }
    setFxInputs(nextInputs)
    const nextObj: Record<string, number> = { CNY: 1.0 }
    for (const k of FX_EDIT_KEYS) {
      const n = Number(nextInputs[k])
      nextObj[k] = Number.isFinite(n) && n > 0 ? n : DEFAULT_FX_RATES[k]
    }
    const serialized = JSON.stringify(nextObj)
    lastSerializedFxRef.current = serialized
    setVal('fx_rates_json', serialized)
  }

  const resetDefaultFx = () => {
    const out: Record<string, string> = {}
    for (const k of FX_EDIT_KEYS) out[k] = String(DEFAULT_FX_RATES[k])
    setFxInputs(out)
    const serialized = JSON.stringify(DEFAULT_FX_RATES)
    lastSerializedFxRef.current = serialized
    setVal('fx_rates_json', serialized)
    notify('已填入默认汇率表，点击「保存价值与汇率设置」后生效')
  }

  const saveAssetAndFxSettings = async () => {
    await saveSettings([
      'probe_show_billing',
      'probe_asset_currency',
      'probe_asset_period',
      'probe_show_remaining_value',
      'fx_rates_json',
    ])
    await loadNodes()
  }

  const toggleExpand = (n: NodeSummary) => {
    if (expandedId === n.id) {
      setExpandedId(null)
      return
    }
    setDrafts((prev) => ({
      ...prev,
      [n.id]: prev[n.id] || nodeToDraft(n),
    }))
    setExpandedId(n.id)
  }

  const patchDraft = (nodeId: number, patch: Partial<NodeDraft>) => {
    setDrafts((prev) => {
      const base = prev[nodeId]
      if (!base) return prev
      return { ...prev, [nodeId]: { ...base, ...patch } }
    })
  }

  const toggleNodePublic = async (n: NodeSummary) => {
    try {
      await apiFetch(`./api/nodes/${n.id}`, {
        method: 'PUT',
        body: JSON.stringify({ public_visible: !n.public_visible }),
      })
      notify(n.public_visible ? `已将「${n.name}」从公共探针隐藏` : `已在公共探针恢复展示「${n.name}」`)
      await loadNodes()
    } catch (e: any) {
      notify(e.message || '切换展示状态失败', 'err')
    }
  }

  const saveNodeTrafficValue = async (n: NodeSummary) => {
    const d = drafts[n.id]
    if (!d) return
    setSavingNodeId(n.id)
    try {
      const qNum = Math.max(0, Number(d.quotaValue) || 0)
      const quotaBytes = Math.round(qNum * (d.quotaUnit === 'TB' ? TIB : GIB))
      const rxOffBytes = Math.round((Number(d.offsetRxGB) || 0) * GIB)
      const txOffBytes = Math.round((Number(d.offsetTxGB) || 0) * GIB)
      const resetDay = Math.min(28, Math.max(1, Math.round(Number(d.resetDay) || 1)))
      const amount = Math.max(0, Number(d.amount) || 0)
      const expirePayload =
        d.cycle === 'onetime' || !d.expireDate.trim() ? null : `${d.expireDate.trim()}T00:00:00Z`

      await apiFetch(`./api/nodes/${n.id}`, {
        method: 'PUT',
        body: JSON.stringify({
          monthly_quota_bytes: quotaBytes,
          traffic_calc_mode: d.calcMode,
          quota_reset_day: resetDay,
          nic_interface: d.nic.trim(),
          traffic_offset_rx: rxOffBytes,
          traffic_offset_tx: txOffBytes,
          billing_currency: d.currency,
          billing_amount: amount,
          billing_cycle: d.cycle,
          billing_expire_at: expirePayload,
          billing_auto_renew: d.cycle === 'onetime' ? false : d.autoRenew,
        }),
      })
      notify(`「${n.name}」流量配额与服务器价值已保存并同步至公共探针`)
      setExpandedId(null)
      setDrafts((prev) => {
        const next = { ...prev }
        delete next[n.id]
        return next
      })
      await loadNodes()
    } catch (e: any) {
      notify(e.message || '保存节点流量与价值失败', 'err')
    } finally {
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
                  step="0.001"
                  min="0.0001"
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
            disabled={saving}
            data-save-asset-fx-btn="true"
            onClick={saveAssetAndFxSettings}
            className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium cursor-pointer disabled:opacity-60"
          >
            <Save className="w-3.5 h-3.5" />
            <span>保存价值与汇率设置</span>
          </button>
          {settings.probe_show_billing !== 'true' && (
            <span className="text-[11.5px] m-muted">
              提示：当前上方「公开显示服务器价格与资产概览」未勾选，勾选后公共探针将对外展示资产与价值徽章。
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
            {nodes.map((n) => {
              const isOpen = expandedId === n.id
              const d = drafts[n.id] || nodeToDraft(n)
              const usedBytes = n.monthly_used_bytes || 0
              const quotaBytes = n.monthly_quota_bytes || 0
              const pct = quotaBytes > 0 ? Math.min(100, (usedBytes / quotaBytes) * 100) : 0
              const previewVal = previewNodeValuationCNY(
                d.currency,
                Number(d.amount) || 0,
                d.cycle,
                d.expireDate,
                d.autoRenew,
                liveFxRates,
              )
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
                        onClick={() => toggleNodePublic(n)}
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
                                  onChange={(e) => patchDraft(n.id, { quotaValue: e.target.value })}
                                />
                                <div className="w-20 shrink-0">
                                  <SkinSelect
                                    value={d.quotaUnit}
                                    onChange={(v) => patchDraft(n.id, { quotaUnit: v as 'GB' | 'TB' })}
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
                                onChange={(v) => patchDraft(n.id, { calcMode: v })}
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
                                onChange={(e) => patchDraft(n.id, { resetDay: Number(e.target.value) })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">统计网卡（留空自动聚合）</label>
                              <input
                                className="m-input w-full font-mono"
                                placeholder="如 eth0 或 eth0,ens3"
                                value={d.nic}
                                onChange={(e) => patchDraft(n.id, { nic: e.target.value })}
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
                                onChange={(e) => patchDraft(n.id, { offsetRxGB: e.target.value })}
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
                                onChange={(e) => patchDraft(n.id, { offsetTxGB: e.target.value })}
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
                                onChange={(v) => patchDraft(n.id, { currency: v })}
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
                                onChange={(e) => patchDraft(n.id, { amount: e.target.value })}
                              />
                            </div>

                            <div>
                              <label className="block text-[11.5px] m-muted mb-1">计费周期</label>
                              <SkinSelect
                                value={d.cycle}
                                onChange={(v) => patchDraft(n.id, { cycle: v })}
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
                                onChange={(e) => patchDraft(n.id, { expireDate: e.target.value })}
                              />
                            </div>
                          </div>

                          <label className="flex items-center gap-2 px-3 py-2 rounded-xl border m-border cursor-pointer text-xs">
                            <input
                              type="checkbox"
                              disabled={d.cycle === 'onetime'}
                              data-tv-autorenew={n.id}
                              checked={d.cycle === 'onetime' ? false : d.autoRenew}
                              onChange={(e) => patchDraft(n.id, { autoRenew: e.target.checked })}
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
                          onClick={() => {
                            setExpandedId(null)
                            setDrafts((prev) => {
                              const next = { ...prev }
                              delete next[n.id]
                              return next
                            })
                          }}
                          className="px-3.5 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer"
                        >
                          取消
                        </button>
                        <button
                          type="button"
                          disabled={savingNodeId === n.id}
                          data-save-node-tv-btn={n.id}
                          onClick={() => saveNodeTrafficValue(n)}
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
