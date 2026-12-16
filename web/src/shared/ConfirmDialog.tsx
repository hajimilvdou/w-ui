import { tr } from './language.ts'
import React, { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import { AlertTriangle, HelpCircle, X } from 'lucide-react'

export interface ConfirmOptions {
  title?: string
  message: string
  confirmLabel?: string
  cancelLabel?: string
  danger?: boolean
}

type ConfirmFn = (input: string | ConfirmOptions) => Promise<boolean>

const ConfirmContext = createContext<ConfirmFn | null>(null)

interface PendingConfirm extends ConfirmOptions {
  resolve: (value: boolean) => void
}

export const ConfirmProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [pending, setPending] = useState<PendingConfirm | null>(null)
  const confirmBtnRef = useRef<HTMLButtonElement | null>(null)

  const confirm = useCallback<ConfirmFn>((input) => {
    const opts: ConfirmOptions = typeof input === 'string' ? { message: input } : input
    return new Promise<boolean>((resolve) => {
      setPending((prev) => {
        if (prev) prev.resolve(false)
        return {
          title: opts.title || (opts.danger ? tr('确认危险操作', 'Confirm high-risk action') : tr('确认操作', 'Confirm action')),
          message: opts.message,
          confirmLabel: opts.confirmLabel || (opts.danger ? tr('确认执行', 'Proceed') : tr('确定', 'OK')),
          cancelLabel: opts.cancelLabel || tr('取消', 'Cancel'),
          danger: opts.danger ?? false,
          resolve,
        }
      })
    })
  }, [])

  const finish = useCallback((accepted: boolean) => {
    setPending((prev) => {
      if (prev) prev.resolve(accepted)
      return null
    })
  }, [])

  useEffect(() => {
    if (!pending) return
    const timer = window.setTimeout(() => confirmBtnRef.current?.focus(), 10)
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        finish(false)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [pending, finish])

  return (
    <ConfirmContext.Provider value={confirm}>
      {children}
      {pending && (
        <div
          className="fixed inset-0 z-[110] flex items-center justify-center p-4 bg-black/50 backdrop-blur-sm"
          role="alertdialog"
          aria-modal="true"
          data-confirm-dialog="true"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) finish(false)
          }}
        >
          <div
            className="m-card w-full max-w-md p-5 space-y-4 shadow-2xl border"
            style={{ borderColor: pending.danger ? 'rgba(239,68,68,0.45)' : 'var(--m-border)' }}
            onMouseDown={(e) => e.stopPropagation()}
          >
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-start gap-3">
                <div
                  className={`p-2 rounded-xl shrink-0 ${
                    pending.danger ? 'bg-red-500/15 text-red-500' : 'm-rose-pill'
                  }`}
                >
                  {pending.danger ? <AlertTriangle className="w-4 h-4" /> : <HelpCircle className="w-4 h-4" />}
                </div>
                <div className="min-w-0">
                  <div className="text-sm font-bold leading-snug">{pending.title}</div>
                  <div className="text-xs m-muted mt-1 leading-relaxed whitespace-pre-wrap">{pending.message}</div>
                </div>
              </div>
              <button
                type="button"
                onClick={() => finish(false)}
                aria-label={tr('关闭确认框', 'Close confirmation')}
                className="p-1 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer shrink-0"
              >
                <X className="w-3.5 h-3.5" />
              </button>
            </div>
            <div className="flex items-center justify-end gap-2 pt-1">
              <button
                type="button"
                data-confirm-cancel="true"
                onClick={() => finish(false)}
                className="px-3.5 py-2 rounded-xl m-subtle text-xs font-medium hover:opacity-80 cursor-pointer"
              >
                {pending.cancelLabel}
              </button>
              <button
                ref={confirmBtnRef}
                type="button"
                data-confirm-accept="true"
                onClick={() => finish(true)}
                className={`px-4 py-2 rounded-xl text-xs font-semibold cursor-pointer ${
                  pending.danger
                    ? 'bg-red-600 text-white hover:bg-red-700'
                    : 'm-cocoa hover:opacity-90'
                }`}
              >
                {pending.confirmLabel}
              </button>
            </div>
          </div>
        </div>
      )}
    </ConfirmContext.Provider>
  )
}

export function useConfirm(): ConfirmFn {
  const ctx = useContext(ConfirmContext)
  if (!ctx) {
    throw new Error('useConfirm must be used within ConfirmProvider')
  }
  return ctx
}
