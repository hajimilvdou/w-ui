import { tr } from '../../../shared/language.ts'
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
    case 'newer': return tr('发现新版本', 'Update available')
    case 'same': return tr('与主控版本一致', 'Matches controller version')
    case 'older': return tr('低于当前主控版本', 'Older than controller version')
    default: return tr('版本号无法比较，请手动确认', 'Could not compare versions. Check manually.')
  }
}

export function validDigest(value: string): boolean {
  return typeof value === 'string' && /^[0-9a-f]{64}$/i.test(value.trim())
}

// --- 清单地址、摘要和版本必须来自同一次检查 ---
export function masterReleaseRequest(release: ReleaseCheck) {
  if (release.version_status !== 'newer' || !release.latest_version?.trim() ||
      !release.download_url?.trim() || !validDigest(release.sha256)) return null
  return {
    download_url: release.download_url,
    sha256: release.sha256,
    target_version: release.latest_version,
  }
}

// --- 不允许空目标退化为全量更新，保留检查时的节点范围和目标版本 ---
export function agentReleaseRequest(release: ReleaseCheck) {
  const ids = release.agent_update_ids
  if (!Array.isArray(ids) || !ids.length || !ids.every(id => Number.isSafeInteger(id) && id > 0)) return null
  if (!release.latest_version?.trim() || !Object.keys(release.agent_assets || {}).length) return null
  return {
    node_ids: ids,
    target_version: release.latest_version,
    agent_assets: release.agent_assets,
  }
}
