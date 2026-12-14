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
  throw new Error('链式路由列表格式无效，请重新加载')
}

/** 创建成功时只读取路由编号，避免缓存出口认证信息。 */
export async function createChainRoute(input: Record<string, unknown>) {
  const reply = await apiFetch<{ ID: number }>(chainSummaryURL, { method: 'POST', body: JSON.stringify(input) })
  clearSwrCache(affectedLists)
  return createdID(reply, '链式路由')
}

/** 传入 null 表示删除，启停使用明确的目标状态。 */
export async function changeChainRoute(id: number, enabled: boolean | null) {
  const reply = await apiFetch<{ ok: boolean }>(`${base}/${id}`, enabled === null
    ? { method: 'DELETE' }
    : { method: 'PUT', body: JSON.stringify({ enabled }) })
  clearSwrCache(affectedLists)
  if (reply?.ok !== true) throw new Error('未收到链式路由操作确认，请刷新核对')
}
