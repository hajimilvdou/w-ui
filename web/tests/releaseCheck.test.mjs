import assert from 'node:assert/strict'
import test from 'node:test'
import { agentReleaseRequest, masterReleaseRequest, releaseLabel, validDigest } from '../src/admin/pages/settings/releaseCheck.ts'

test('主控一键更新必须同时提交本次检查的版本、地址和摘要', () => {
  const release = { version_status: 'newer', latest_version: 'v2.3.0', download_url: 'master.invalid', sha256: 'a'.repeat(64) }
  assert.deepEqual(masterReleaseRequest(release), {
    target_version: release.latest_version, download_url: release.download_url, sha256: release.sha256,
  })
  for (const patch of [{ latest_version: ' ' }, { version_status: 'older' }, { sha256: '' }, { download_url: '' }]) {
    assert.equal(masterReleaseRequest({ ...release, ...patch }), null)
  }
})

test('旧版或未知版本不显示最新或升级提示', () => {
  assert.equal(releaseLabel({version_status: 'older'}), '低于当前主控版本')
  assert.equal(releaseLabel({version_status: 'same'}), '与主控版本一致')
  assert.match(releaseLabel({}), /无法比较/)
  assert.equal(validDigest('A'.repeat(64)), true)
  assert.equal(validDigest('g'.repeat(64)), false)
  assert.equal(validDigest(''), false)
})

test('一键更新锁定检查时匹配的节点，缺少目标时不能向全部节点分发', () => {
  const release = { latest_version: 'v2.2.10', agent_assets: { arm64: {} } }
  for (const agent_update_ids of [undefined, [], [0], [1, null], [1.5]]) {
    assert.equal(agentReleaseRequest({ ...release, agent_update_ids }), null)
  }
  assert.deepEqual(agentReleaseRequest({ ...release, agent_update_ids: [3, 5] }), {
    node_ids: [3, 5], target_version: release.latest_version, agent_assets: release.agent_assets,
  })
})
