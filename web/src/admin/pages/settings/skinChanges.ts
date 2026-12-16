import { tr } from '../../../shared/language.ts'
import type { SkinID } from '@shared/themes'
import type { ProbeSkinModel } from '../../types'

export type SkinList = { active_skin_id: string; skins: ProbeSkinModel[] }
export type SkinChange =
  | { kind: 'builtin'; theme: SkinID; expected: string }
  | { kind: 'settings'; fields: { panel_builtin_theme: SkinID } | { panel_builtin_night: string } | { probe_builtin_night: string } }
  | { kind: 'activate' | 'delete'; id: string }
  | { kind: 'upload'; body: FormData }

type SavedSkin = { fields?: Record<string, string>; list?: SkinList }
type Request = <T>(url: string, init: RequestInit) => Promise<T>
type Reply = { ok: boolean; active_skin_id?: string; probe_builtin_theme?: string }

export const skinsURL = './api/probe-skins'

/** 只根据已确认的操作更新列表，始终保持唯一的启用标记。 */
function selected(list: SkinList, id: string): SkinList {
  return { active_skin_id: id, skins: list.skins.map(sk => ({ ...sk, Active: sk.ID === id })) }
}

/** 同一时间只允许一个皮肤写入，失败或回执不匹配时保留旧快照。 */
export class SkinWriter {
  private busy = false

  get pending() {
    return this.busy
  }

  async save(request: Request, read: () => SkinList, change: SkinChange): Promise<SavedSkin | null> {
    if (this.busy) return null
    this.busy = true
    try {
      const invalid = new Error(tr('未收到皮肤保存确认，请刷新核对', 'Theme save unconfirmed. Refresh to verify.'))
      if (change.kind === 'upload') {
        const skin = await request<ProbeSkinModel>(skinsURL + '/upload', { method: 'POST', body: change.body })
        if (!skin?.ID || typeof skin.ID !== 'string') throw invalid
        const list = read()
        return { list: { ...list, skins: [skin, ...list.skins.filter(sk => sk.ID !== skin.ID)] } }
      }
      if (change.kind === 'settings') {
        const reply = await request<Reply>('./api/settings', { method: 'PUT', body: JSON.stringify(change.fields) })
        if (reply?.ok !== true) throw invalid
        return { fields: change.fields }
      }
      if (change.kind === 'builtin') {
        // --- 同一次写入校验确认框对应的皮肤，并切换到目标主题 ---
        const reply = await request<Reply>(skinsURL + '/builtin', {
          method: 'POST',
          body: JSON.stringify({ theme: change.theme, expected_active_skin_id: change.expected }),
        })
        if (reply?.ok !== true || reply.active_skin_id !== '' || reply.probe_builtin_theme !== change.theme) throw invalid
        return { fields: { active_probe_skin: '', probe_builtin_theme: change.theme }, list: selected(read(), '') }
      }
      const url = skinsURL + '/' + encodeURIComponent(change.id)
      if (change.kind === 'activate') {
        const reply = await request<Reply>(url + '/activate', { method: 'POST' })
        if (reply?.ok !== true || reply.active_skin_id !== change.id) throw invalid
        return { fields: { active_probe_skin: change.id }, list: selected(read(), change.id) }
      }
      const reply = await request<Reply>(url, { method: 'DELETE' })
      if (reply?.ok !== true) throw invalid
      const list = read()
      const active = reply.active_skin_id ?? (list.active_skin_id === change.id ? '' : list.active_skin_id)
      return {
        fields: { active_probe_skin: active },
        list: selected({ ...list, skins: list.skins.filter(sk => sk.ID !== change.id) }, active),
      }
    } finally {
      this.busy = false
    }
  }
}
