import test from 'node:test'
import assert from 'node:assert/strict'
import { canDiagnose, canVisit, fullAccess, hasFullBusiness, readOnlyPage, requiredBy, setGrant } from '../src/admin/permissions.ts'

test('无业务权限只显示账号安全，完整业务权限也不能进入证书管理', () => {
  for (const page of Object.keys(fullAccess)) assert.equal(canVisit(page, false, {}), false)
  assert.equal(canVisit('settings', false, {}), true)
  assert.equal(canVisit('certs', false, fullAccess), false)
  assert.equal(canVisit('certs', true, fullAccess), true)
  assert.equal(canVisit('probe', false, fullAccess), false)
  assert.equal(canVisit('probe', true, fullAccess), true)
  assert.equal(hasFullBusiness(fullAccess), true)
  assert.equal(hasFullBusiness({ ...fullAccess, users: 'read' }), false)
  assert.equal(canVisit('detail', false, { traffic: 'read' }), true)
  assert.equal(canVisit('detail', false, { users: 'write' }), false)
  assert.equal(readOnlyPage('users', { users: 'read' }), 'users')
  assert.equal(readOnlyPage('users', { users: 'write' }), null)
})

test('诊断与影响名单需要用户、节点、服务器三项查看权限', () => {
  const access = { users: 'read', nodes: 'read', servers: 'read' }
  assert.equal(canDiagnose(access), true)
  for (const key of Object.keys(access)) assert.equal(canDiagnose({ ...access, [key]: undefined }), false)
})

test('修改自动包含关联查看，不能覆盖更高权限，取消修改后保留查看', () => {
  const nodes = setGrant({}, 'nodes', 'write', true)
  const chains = setGrant(nodes, 'chains', 'write', true)
  assert.deepEqual(nodes, { nodes: 'write', servers: 'read' })
  assert.deepEqual(chains, { nodes: 'write', servers: 'read', chains: 'write' })
  assert.deepEqual(requiredBy(chains, 'servers'), ['nodes', 'chains'])
  const view = setGrant(chains, 'chains', 'write', false)
  assert.equal(view.chains, 'read')
  assert.deepEqual(setGrant(view, 'chains', 'read', false), nodes)
  assert.deepEqual(setGrant({}, 'users', 'write', true), { users: 'write', plans: 'read' })
  assert.deepEqual(setGrant({}, 'plans', 'write', true), { plans: 'write', templates: 'read' })
})
