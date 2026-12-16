import { tr } from '../../../shared/language.ts'
export interface CustomTargetRow {
  target_id?: number
  name: string
  host_port: string
  probe_type: 'tcping' | 'icmp'
  interval_sec?: number
}

/** 读取整组线路。null 表示无法完整还原，需要用户明确选择重置。 */
export function readCustomTargets(raw?: string): CustomTargetRow[] | null {
  if (raw == null) return []
  if (typeof raw !== 'string') return null
  if (!raw.trim()) return []
  try {
    const rows = JSON.parse(raw)
    if (!Array.isArray(rows)) return null
    const targets: CustomTargetRow[] = []
    for (const row of rows) {
      if (!row || typeof row.name !== 'string' || typeof row.host_port !== 'string') return null
      const method = (row.probe_type ?? '').trim().toLowerCase() || 'tcping'
      if (method !== 'tcping' && method !== 'icmp') return null
      const id = row.target_id ?? 0
      const interval = row.interval_sec ?? 0
      if (![id, interval].every(n => Number.isSafeInteger(n) && n >= 0)) return null
      targets.push({
        name: row.name.trim(),
        host_port: row.host_port.trim(),
        probe_type: method,
        ...(id ? { target_id: id } : {}),
        ...(interval ? { interval_sec: interval } : {}),
      })
    }
    return targets
  } catch {
    return null
  }
}

/** 只提交编辑过的整组线路，保留原有线路编号和采样间隔。 */
export function customTargetFields(rows: CustomTargetRow[] | null, initial: CustomTargetRow[] | null) {
  if (rows === null || rows === initial) return {}
  const targets = rows.map((row, i) => {
    const name = row.name.trim()
    const host_port = row.host_port.trim()
    if (!name || !host_port) throw new Error(tr('请填写第 {0} 条线路的名称和地址，或移除该行', 'Enter a name and address for route {0} or remove the row', i + 1))
    return { ...row, name, host_port }
  })
  const encoded = JSON.stringify(targets)
  if (encoded === JSON.stringify(initial)) return {}
  return { custom_targets_json: targets.length ? encoded : '' }
}
