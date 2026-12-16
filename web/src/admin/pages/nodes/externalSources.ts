import { tr } from '../../../shared/language.ts'
import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache, fetchSwr, readSwrCache } from '../../../shared/swrCache.ts'
import type { ExternalSubModel } from '../../types'
import { createdID } from '../drool/wizardRun.ts'

const base = './api/external-subs'
export const externalSummaryURL = base + '?summary=1'
// --- 外部来源写入也会改变套餐可选目录，两者的旧请求一起失效 ---
const affectedLists = [base, './api/plans/catalog']

type ExternalInput = {
  name: string
  source_type: 'manual_uri' | 'sub_url'
  url_or_uri: string
  tags: string[]
}

function validSummary(rows: unknown): rows is ExternalSubModel[] {
  return Array.isArray(rows) && rows.every(row =>
    Number.isSafeInteger(row?.ID) && row.ID > 0 && typeof row.Name === 'string' &&
    typeof row.SourceType === 'string' && (row.ParsedCount === null ||
      (Number.isSafeInteger(row.ParsedCount) && row.ParsedCount >= 0)))
}

/** 预加载和首次渲染使用同一份已校验的摘要。 */
export function cachedExternalSources(): ExternalSubModel[] {
  const rows = readSwrCache(externalSummaryURL)
  return validSummary(rows) ? rows : []
}

/** 拒绝无效列表，避免将读取错误误判为没有外部来源。 */
export async function loadExternalSources() {
  const rows = await fetchSwr(externalSummaryURL)
  if (validSummary(rows)) return rows
  clearSwrCache([base])
  throw new Error(tr('外部订阅列表格式无效', 'Invalid external subscription list'))
}

/** 预览与保存共用原文和标签，保留空行以便定位错误。 */
export function externalInput(text: string, labels: string) {
  return { url_or_uri: text, tags: labels.split(/[,，]/).map(s => s.trim()).filter(Boolean) }
}

/** 每个表单独立持有请求，输入变化后连迟到的错误也一起忽略。 */
export function externalPreview() {
  let current: AbortController | undefined
  function cancel() {
    current?.abort()
    current = undefined
  }
  async function run(input: Pick<ExternalInput, 'url_or_uri' | 'tags'>) {
    cancel()
    const request = new AbortController()
    current = request
    try {
      const data = await apiFetch<{ count: number }>(base + '/parse-preview?summary=1', {
        method: 'POST',
        signal: request.signal,
        body: JSON.stringify({ raw: input.url_or_uri, tags: input.tags }),
      })
      if (request.signal.aborted) return
      if (!Number.isSafeInteger(data?.count) || data.count < 0) throw new Error(tr('预览结果无效，请重新解析', 'Invalid preview. Parse again.'))
      return data.count
    } catch (err) {
      if (!request.signal.aborted) throw err
    } finally {
      if (current === request) current = undefined
    }
  }
  return { run, cancel }
}

function parsedCount(reply: { parsed_count: number }) {
  if (!Number.isSafeInteger(reply?.parsed_count) || reply.parsed_count <= 0) {
    throw new Error(tr('未收到有效的节点数量，请刷新核对外部订阅', 'No valid node count received. Refresh to check the external subscription.'))
  }
  return reply.parsed_count
}

/** 向导重试使用同一任务标签，丢失回执时也应清除可能过期的摘要。 */
export async function createExternalSource(input: ExternalInput, options?: { wizard: boolean }) {
  const path = options?.wizard ? externalSummaryURL + '&wizard=1' : externalSummaryURL
  let invalidate = options?.wizard
  try {
    const reply = await apiFetch<{ external_sub: { ID: number }; parsed_count: number }>(path, {
      method: 'POST', body: JSON.stringify(input),
    })
    invalidate = true
    createdID(reply?.external_sub, tr('外部订阅', 'External subscription'))
    return parsedCount(reply)
  } finally {
    if (invalidate) clearSwrCache(affectedLists)
  }
}

export interface ExternalSyncResult {
  parsedCount: number
  invalidatedRefs: number
}

/** 同步外部订阅并保留失效旧引用计数，便于管理端提醒核对手选套餐。 */
export async function syncExternalSource(id: number): Promise<ExternalSyncResult> {
  const reply = await apiFetch<{ ok: boolean; parsed_count: number; invalidated_refs?: number }>(
    `${base}/${id}/sync`, { method: 'POST' },
  )
  clearSwrCache(affectedLists)
  if (reply?.ok !== true) throw new Error(tr('未收到操作确认，请刷新核对外部订阅', 'No confirmation received. Refresh to check the external subscription.'))
  const rawInv = reply.invalidated_refs
  const invalidatedRefs = typeof rawInv === 'number' && Number.isInteger(rawInv) && rawInv > 0 ? rawInv : 0
  return { parsedCount: parsedCount(reply), invalidatedRefs }
}

/** 同步结果提示文案：出现旧节点目录标识失效时明确提醒核对手选套餐。 */
export function formatExternalSyncNotice(result: ExternalSyncResult) {
  if (result.invalidatedRefs > 0) {
    return tr('同步成功，当前 {0} 个节点（有 {1} 个旧节点标识失效，请核对手选套餐）', 'Synced {0} nodes. {1} previous node IDs are invalid. Check plans with manual selections.', result.parsedCount, result.invalidatedRefs)
  }
  return tr('同步成功，当前 {0} 个节点', 'Synced {0} nodes', result.parsedCount)
}

/** 同步与删除均需服务端明确确认，避免将无效回包展示为成功。 */
export async function changeExternalSource(id: number, action: 'sync' | 'delete') {
  if (action === 'sync') {
    return (await syncExternalSource(id)).parsedCount
  }
  const reply = await apiFetch<{ ok: boolean }>(`${base}/${id}`, { method: 'DELETE' })
  clearSwrCache(affectedLists)
  if (reply?.ok !== true) throw new Error(tr('未收到操作确认，请刷新核对外部订阅', 'No confirmation received. Refresh to check the external subscription.'))
  return null
}
