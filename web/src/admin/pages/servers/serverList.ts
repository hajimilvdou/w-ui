import { tr } from '../../../shared/language.ts'
import { apiFetch } from '../../../shared/format.ts'
import { clearSwrCache, fetchSwr, readSwrCache, writeSwrCache } from '../../../shared/swrCache.ts'
import type { NodeSummary } from '../../types'

export const serversURL = './api/nodes'

export interface CreatedServer {
  node: { ID: number; Name: string; MonitorOnly: boolean }
  install_command: string
  docker_command?: string
  install_token: string
}

export interface EnableLocalResult {
  ok: boolean
  already_running?: boolean
  online?: boolean
  node: {
    id: number
    name: string
    region_code?: string
    public_ipv4?: string
    public_ipv6?: string
    is_standalone?: boolean
    online?: boolean
  }
}

/** 一键启用或拉起主控同进程内置的本机节点。 */
export async function enableLocalServer(): Promise<EnableLocalResult> {
  const res = await apiFetch<EnableLocalResult>(`${serversURL}/local`, { method: 'POST' })
  clearSwrCache([serversURL])
  if (res?.ok !== true || !Number.isSafeInteger(res?.node?.id) || res.node.id <= 0 ||
      typeof res.node.name !== 'string' || !res.node.name.trim()) {
    throw new Error(tr('启用本机节点回包不完整，请刷新核对服务器列表', 'Local node activation response incomplete. Refresh and check the server list.'))
  }
  return res
}

/** 创建回包与列表字段不同，安装信息仅传给弹窗。 */
export async function createServer(payload: Record<string, unknown>): Promise<CreatedServer> {
  const created = await apiFetch<CreatedServer>(serversURL, { method: 'POST', body: JSON.stringify(payload) })
  clearSwrCache([serversURL])
  if (!Number.isSafeInteger(created?.node?.ID) || created.node.ID <= 0 ||
      typeof created.node.Name !== 'string' || !created.node.Name.trim() ||
      typeof created.install_command !== 'string' || !created.install_command.trim() ||
      typeof created.install_token !== 'string' || !created.install_token.trim() ||
      (created.docker_command != null && typeof created.docker_command !== 'string')) {
    throw new Error(tr('创建回包不完整，请先刷新核对服务器列表，避免重复创建', 'Incomplete response. Refresh and check the server list before creating again.'))
  }
  return created
}

function validServers(data: unknown): data is NodeSummary[] {
  return Array.isArray(data) && data.every(row =>
    Number.isSafeInteger(row?.id) && row.id > 0 && typeof row.name === 'string' && typeof row.public_visible === 'boolean')
}

/** 缓存也可能来自导航预加载，先核对列表再交给页面。 */
export function cachedServers(): NodeSummary[] | undefined {
  const data = readSwrCache(serversURL)
  return validServers(data) ? data : undefined
}

/** 优先读取请求结束时的最新缓存，避免覆盖刚确认的修改。 */
export async function loadServers(signal?: AbortSignal): Promise<NodeSummary[]> {
  const list = await fetchSwr<unknown>(serversURL, { signal })
  const current = cachedServers()
  if (current) return current
  if (validServers(list)) return list
  clearSwrCache([serversURL])
  throw new Error(tr('服务器列表格式无效，请重新加载', 'Invalid server list. Reload it.'))
}

/** 传入 null 表示删除。只有接口确认成功后才能修改列表和关联缓存。 */
export async function saveServerChange(id: number, fields: Partial<NodeSummary> | null) {
  const reply = await apiFetch<{ ok: boolean }>(`${serversURL}/${id}`, fields === null
    ? { method: 'DELETE' }
    : { method: 'PUT', body: JSON.stringify(fields) })
  if (reply?.ok !== true) throw new Error(tr('未收到服务器操作确认，请刷新核对', 'Server action not confirmed. Refresh to check.'))

  const cached = cachedServers()
  const apply = (rows: NodeSummary[]) => fields === null
    ? rows.filter(row => row.id !== id)
    : rows.map(row => row.id === id ? { ...row, ...fields } : row)
  if (fields === null) clearSwrCache(['./api/inbounds', './api/chains'])
  // --- 缓存已被清空时仅更新当前页，并取消旧读取，不能写回过期快照 ---
  if (!cached) {
    clearSwrCache([serversURL])
    return apply
  }
  const updated = writeSwrCache(serversURL, apply(cached))
  return () => updated
}
