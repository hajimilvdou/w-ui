import { tr } from '../../shared/language.ts'
import { useRef, useState, type FormEvent } from 'react'
import type { ToastFn } from '../types'

// --- 提交期间锁定本次草稿与所有关闭入口，失败后继续编辑原值 ---
export function useUserSubmit(onClose: () => void, notify: ToastFn, save: () => Promise<void>) {
  const pending = useRef(false)
  const [saving, setSaving] = useState(false)
  const close = () => {
    if (!pending.current) onClose()
  }
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (pending.current) return
    pending.current = true
    setSaving(true)
    try {
      await save()
    } catch (err: unknown) {
      notify(err instanceof Error ? err.message : tr('用户保存失败', 'Couldn\'t save user'), 'err')
    } finally {
      pending.current = false
      setSaving(false)
    }
  }
  return { saving, close, submit }
}
