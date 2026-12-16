import type { NavID } from './navigation'

export const features = ['traffic', 'servers', 'nodes', 'chains', 'plans', 'users', 'templates'] as const
export type Feature = typeof features[number]
export type Access = Partial<Record<Feature, 'read' | 'write'>>

// --- 编辑页会加载关联列表。勾选修改时同步展示所需的查看权限。 ---
const related: Partial<Record<Feature, Feature[]>> = {
  users: ['plans'], nodes: ['servers'], chains: ['servers', 'nodes'], plans: ['templates'],
}

export const fullAccess: Access = Object.fromEntries(features.map(key => [key, key === 'traffic' ? 'read' : 'write']))

export function requiredBy(access: Access, key: Feature) {
  return features.filter(other => access[other] === 'write' && related[other]?.includes(key))
}

export function setGrant(access: Access, key: Feature, level: 'read' | 'write', checked: boolean): Access {
  const next = { ...access }
  if (checked) {
    next[key] = level
    for (const dep of level === 'write' ? related[key] ?? [] : []) next[dep] ??= 'read'
  } else if (level === 'write') {
    next[key] = 'read'
  } else {
    delete next[key]
  }
  return next
}

/** 线路诊断和停服影响同时展示账号、节点和服务器。 */
export function canDiagnose(access: Access) {
  return Boolean(access.users && access.nodes && access.servers)
}

export function canVisit(page: NavID, owner: boolean, access: Access) {
  if (page === 'settings') return true
  if (page === 'certs' || page === 'probe') return owner
  return !!access[page === 'detail' ? 'traffic' : page]
}

export function hasFullBusiness(access: Access) {
  return features.every(key => access[key] === fullAccess[key])
}

export function readOnlyPage(page: NavID, access: Access) {
  return page !== 'settings' && page !== 'certs' && page !== 'probe' && page !== 'traffic' && page !== 'detail' && access[page] === 'read' ? page : null
}
