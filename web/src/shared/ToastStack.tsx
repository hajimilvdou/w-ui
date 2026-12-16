import { tr } from './language.ts'
import React, { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, CheckCircle2, RotateCcw, X } from 'lucide-react'
import { ToastAction, ToastFn } from './apiTypes'

export interface ToastItem {
  id: number
  msg: string
  kind: 'ok' | 'err'
  action?: ToastAction
}

const MAX_TOASTS = 3

export function useToastStack() {
  const [items, setItems] = useState<ToastItem[]>([])
  const idRef = useRef(1)
  const timersRef = useRef<Map<number, number>>(new Map())

  const dismiss = useCallback((id: number) => {
    const t = timersRef.current.get(id)
    if (t !== undefined) {
      window.clearTimeout(t)
      timersRef.current.delete(id)
    }
    setItems((prev) => prev.filter((item) => item.id !== id))
  }, [])

  const notify = useCallback<ToastFn>(
    (msg, kind = 'ok', action) => {
      const id = idRef.current++
      const duration = action ? 5500 : kind === 'err' ? 4200 : 3200
      setItems((prev) => {
        const next = [...prev, { id, msg, kind, action }]
        if (next.length > MAX_TOASTS) {
          const dropped = next.slice(0, next.length - MAX_TOASTS)
          dropped.forEach((d) => {
            const oldTimer = timersRef.current.get(d.id)
            if (oldTimer !== undefined) {
              window.clearTimeout(oldTimer)
              timersRef.current.delete(d.id)
            }
          })
          return next.slice(next.length - MAX_TOASTS)
        }
        return next
      })
      const timer = window.setTimeout(() => dismiss(id), duration)
      timersRef.current.set(id, timer)
    },
    [dismiss]
  )

  useEffect(() => {
    return () => {
      timersRef.current.forEach((t) => window.clearTimeout(t))
      timersRef.current.clear()
    }
  }, [])

  return { items, notify, dismiss }
}

export const ToastStack: React.FC<{
  items: ToastItem[]
  onDismiss: (id: number) => void
}> = ({ items, onDismiss }) => {
  if (items.length === 0) return null

  return (
    <div
      className="fixed bottom-5 right-5 z-[105] flex flex-col gap-2 max-w-sm w-[calc(100vw-2.5rem)] sm:w-auto pointer-events-none"
      aria-live="polite"
      data-toast-stack="true"
    >
      {items.map((toast) => (
        <div
          key={toast.id}
          data-toast-item="true"
          data-toast-kind={toast.kind}
          className={`pointer-events-auto flex items-center justify-between gap-2.5 px-3.5 py-2.5 rounded-2xl shadow-xl text-xs font-medium border transition-all ${
            toast.kind === 'err'
              ? 'bg-red-600 text-white border-red-500/50'
              : 'm-cocoa border-white/10'
          }`}
        >
          <div className="flex items-center gap-2 min-w-0">
            {toast.kind === 'err' ? (
              <AlertCircle className="w-4 h-4 shrink-0" />
            ) : (
              <CheckCircle2 className="w-4 h-4 shrink-0 opacity-90" />
            )}
            <span className="leading-snug break-words">{toast.msg}</span>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            {toast.action && (
              <button
                type="button"
                data-toast-undo="true"
                onClick={() => {
                  const fn = toast.action?.onClick
                  onDismiss(toast.id)
                  if (fn) void fn()
                }}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-white/20 hover:bg-white/30 text-[11px] font-semibold cursor-pointer"
              >
                <RotateCcw className="w-3 h-3" />
                {toast.action.label}
              </button>
            )}
            <button
              type="button"
              onClick={() => onDismiss(toast.id)}
              aria-label={tr('关闭通知', 'Dismiss notification')}
              className="p-0.5 rounded-full hover:bg-white/15 cursor-pointer opacity-80 hover:opacity-100"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      ))}
    </div>
  )
}
