import { tr } from '../../shared/language.ts'
import { apiFetch } from '../../shared/format.ts'
import { clearSwrCache, fetchSwr, readSwrCache } from '../../shared/swrCache.ts'
import type { ChainRouteModel } from '../types'
import { createdID } from './drool/wizardRun.ts'

const base = './api/chains'
export const chainSummaryURL = base + '?summary=1'
const affectedLists = [base, './api/plans/catalog']

function validList(rows: unknown): rows is ChainRouteModel[] {
  return Array.isArray(rows) && rows.every(row => Number.isSafeInteger(row?.ID) && row.ID > 0 &&
    typeof row.Name === 'string' && typeof row.Enabled === 'boolean' && typeof row.HasAuth === 'boolean')
}

/** 预加载与管理页共用摘要，拒绝用旧格式初始化页面。 */
export function cachedChains() {
  const rows = readSwrCache(chainSummaryURL)
  return validList(rows) ? rows : []
}

/** 区分列表为空和读取失败，避免按错误的空列表创建重复路由。 */
export async function loadChains(signal?: AbortSignal) {
  const rows = await fetchSwr(chainSummaryURL, { signal })
  if (validList(rows)) return rows
  clearSwrCache([base])
  throw new Error(tr('链式路由列表格式无效，请重新加载', 'Invalid route chain list. Reload it.'))
}

/** 创建成功时只读取路由编号，避免缓存出口认证信息。 */
export async function createChainRoute(input: Record<string, unknown>) {
  const reply = await apiFetch<{ ID: number }>(chainSummaryURL, { method: 'POST', body: JSON.stringify(input) })
  clearSwrCache(affectedLists)
  return createdID(reply, tr('链式路由', 'Route chains'))
}

/** 向导的入口按提交顺序确认，全部成功后才能继续建套餐。 */
export async function createWizardChains(nodeID: number, entries: { Name: string; TransitInboundID: number }[], exit: Record<string, unknown>) {
  const reply = await apiFetch<{ ids: number[] }>(base + '/batch', {
    method: 'POST',
    body: JSON.stringify({ ...exit, TransitNodeID: nodeID, Entries: entries }),
  })
  clearSwrCache(affectedLists)
  const ids = reply?.ids
  if (!Array.isArray(ids) || ids.length !== entries.length || new Set(ids).size !== entries.length ||
    ids.some(id => !Number.isSafeInteger(id) || id <= 0)) {
    throw new Error(tr('链式路由回执不完整，请核对后重试', 'Incomplete route chain response. Check and retry.'))
  }
  return ids
}

/** 传入 null 表示删除，启停使用明确的目标状态。 */
export async function changeChainRoute(id: number, enabled: boolean | null) {
  const reply = await apiFetch<{ ok: boolean }>(`${base}/${id}`, enabled === null
    ? { method: 'DELETE' }
    : { method: 'PUT', body: JSON.stringify({ enabled }) })
  clearSwrCache(affectedLists)
  if (reply?.ok !== true) throw new Error(tr('未收到链式路由操作确认，请刷新核对', 'Route change not confirmed. Refresh to check.'))
}
