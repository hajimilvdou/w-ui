import { tr } from '../../../shared/language.ts'
type Fields = Record<string, string>

export const assetSettings = [
  'probe_asset_currency',
  'probe_asset_period',
  'probe_show_remaining_value',
  'fx_rates_json',
] as const

/** 设置页共享一份服务端快照，各分组只提交本次编辑过的字段。 */
export class SettingsDraft {
  private saved: Fields
  private edits = new Map<string, string>()
  private pending: Fields | null = null

  constructor(initial: Fields) {
    this.saved = initial
  }

  get values(): Fields {
    return { ...this.saved, ...Object.fromEntries(this.edits) }
  }

  hasEdits(keys: readonly string[]): boolean {
    return keys.some(key => this.edits.has(key))
  }

  edit(key: string, value: string): Fields {
    // --- 保存期间改回旧值仍是一次编辑，不能被随后到达的成功回执覆盖 ---
    if (value === this.saved[key] && this.pending?.[key] === undefined) this.edits.delete(key)
    else this.edits.set(key, value)
    return this.values
  }

  refresh(snapshot: Fields): Fields {
    this.saved = snapshot
    for (const [key, value] of this.edits) {
      if (snapshot[key] === value && this.pending?.[key] === undefined) this.edits.delete(key)
    }
    return this.values
  }

  /** 立即占用保存操作。null 表示已有请求，空对象表示该组无需写入。 */
  begin(keys: readonly string[]): Fields | null {
    if (this.pending) return null
    const payload: Fields = {}
    for (const key of keys) {
      const value = this.edits.get(key)
      if (value !== undefined) payload[key] = value
    }
    if (Object.keys(payload).length) this.pending = payload
    return payload
  }

  /** 合并服务端已生效的值，保留请求发出后继续填写的内容。 */
  publish(confirmed: Fields, sent: Fields = confirmed): Fields {
    this.saved = { ...this.saved, ...confirmed }
    for (const [key, value] of Object.entries(confirmed)) {
      const edit = this.edits.get(key)
      if (edit === sent[key] || edit === value) this.edits.delete(key)
    }
    return this.values
  }

  finish() {
    this.pending = null
  }
}

interface SettingsReply {
  ok: boolean
  admin_path?: string
  user_path?: string
  normalized?: Fields
}

/** 只接收本批提交过的字段，避免无关的入口地址或其他设置被回写。 */
export function confirmedSettings(sent: Fields, reply: SettingsReply): Fields {
  if (reply?.ok !== true) throw new Error(tr('未收到设置保存确认，请刷新后核对', 'Settings save unconfirmed. Refresh to verify.'))
  const confirmed = { ...sent }
  for (const key of Object.keys(sent)) {
    const value = key === 'admin_path' || key === 'user_path' ? reply[key] : reply.normalized?.[key]
    if (typeof value === 'string') confirmed[key] = value
  }
  return confirmed
}
