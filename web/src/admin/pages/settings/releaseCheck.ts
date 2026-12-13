export interface ReleaseCheck {
  current_version: string
  latest_version: string
  version_status: 'newer' | 'older' | 'same' | 'unknown'
  has_update: boolean
  source: 'github' | 'manifest'
  download_url: string
  sha256: string
  release_url?: string
  changelog?: string
  agent_assets: Record<string, { url: string; sha256: string }>
  agent_update_ids: number[]
}

// --- 检查结果与手动直链分开。只有明确的新版本才允许一键替换主控 ---
export function releaseLabel(release: ReleaseCheck): string {
  switch (release.version_status) {
    case 'newer': return '发现新版本'
    case 'same': return '与主控版本一致'
    case 'older': return '低于当前主控版本'
    default: return '版本号无法比较，请手动确认'
  }
}

export function validDigest(value: string): boolean {
  return typeof value === 'string' && /^[0-9a-f]{64}$/i.test(value.trim())
}

// --- 不允许空目标退化为全量更新，保留检查时的节点范围和目标版本 ---
export function agentReleaseRequest(release: ReleaseCheck) {
  const ids = release.agent_update_ids
  if (!Array.isArray(ids) || !ids.length || !ids.every(id => Number.isSafeInteger(id) && id > 0)) return null
  if (!release.latest_version || !Object.keys(release.agent_assets || {}).length) return null
  return {
    node_ids: ids,
    target_version: release.latest_version,
    agent_assets: release.agent_assets,
  }
}
