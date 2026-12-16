import { tr } from './language.ts'
import React, { useEffect } from 'react'
import { X } from 'lucide-react'

export interface ModalProps {
  open: boolean
  onClose: () => void
  title?: React.ReactNode
  subtitle?: React.ReactNode
  maxWidthClass?: string
  closeOnBackdrop?: boolean
  hideCloseButton?: boolean
  footer?: React.ReactNode
  dataAttr?: string
  children: React.ReactNode
}

export const Modal: React.FC<ModalProps> = ({
  open,
  onClose,
  title,
  subtitle,
  maxWidthClass = 'max-w-lg',
  closeOnBackdrop = true,
  hideCloseButton = false,
  footer,
  dataAttr,
  children,
}) => {
  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        onClose()
      }
    }
    const prevOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    window.addEventListener('keydown', onKeyDown)
    return () => {
      document.body.style.overflow = prevOverflow
      window.removeEventListener('keydown', onKeyDown)
    }
  }, [open, onClose])

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-[90] flex items-center justify-center p-4 bg-black/45 backdrop-blur-sm"
      role="dialog"
      aria-modal="true"
      data-modal-dialog={dataAttr || 'true'}
      onMouseDown={(e) => {
        if (closeOnBackdrop && e.target === e.currentTarget) {
          onClose()
        }
      }}
    >
      <div
        className={`m-card w-full ${maxWidthClass} max-h-[90vh] flex flex-col overflow-hidden shadow-2xl border`}
        style={{ borderColor: 'var(--m-border)' }}
        onMouseDown={(e) => e.stopPropagation()}
      >
        {(title || !hideCloseButton) && (
          <div
            className="flex items-start justify-between gap-3 px-5 py-4 border-b shrink-0"
            style={{ borderColor: 'var(--m-border)' }}
          >
            <div className="min-w-0">
              {title && <div className="text-sm font-bold leading-snug">{title}</div>}
              {subtitle && <div className="text-[11px] m-muted mt-0.5">{subtitle}</div>}
            </div>
            {!hideCloseButton && (
              <button
                type="button"
                onClick={onClose}
                aria-label={tr('关闭弹窗', 'Close dialog')}
                className="p-1.5 rounded-full m-subtle m-muted hover:opacity-80 cursor-pointer shrink-0"
              >
                <X className="w-4 h-4" />
              </button>
            )}
          </div>
        )}
        <div className="p-5 overflow-y-auto flex-1">{children}</div>
        {footer && (
          <div
            className="px-5 py-3.5 border-t flex items-center justify-end gap-2 shrink-0"
            style={{ borderColor: 'var(--m-border)' }}
          >
            {footer}
          </div>
        )}
      </div>
    </div>
  )
}
