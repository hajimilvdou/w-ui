import { tr } from './language.ts'
import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Check, ChevronDown } from 'lucide-react'

export interface SkinSelectOption {
  value: string | number
  label: string
  description?: string
  badge?: string
  disabled?: boolean
}

interface SkinSelectProps {
  value: string | number
  onChange: (value: string) => void
  options: SkinSelectOption[]
  placeholder?: string
  disabled?: boolean
  className?: string
  menuClassName?: string
  size?: 'sm' | 'md'
  ariaLabel?: string
  testId?: string
}

const MENU_MAX_HEIGHT = 280
const MENU_GAP = 6
const VIEWPORT_MARGIN = 8

export const SkinSelect: React.FC<SkinSelectProps> = ({
  value,
  onChange,
  options,
  placeholder = tr('请选择...', 'Select…'),
  disabled = false,
  className = '',
  menuClassName = '',
  size = 'md',
  ariaLabel,
  testId,
}) => {
  const [open, setOpen] = useState(false)
  const [activeIdx, setActiveIdx] = useState(-1)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const menuRef = useRef<HTMLDivElement | null>(null)
  const [pos, setPos] = useState({
    maxHeight: MENU_MAX_HEIGHT,
    top: 0,
    left: 0,
    width: 180,
    openUp: false,
  })

  const strVal = String(value ?? '')
  const selectedIdx = useMemo(
    () => options.findIndex((o) => String(o.value) === strVal),
    [options, strVal]
  )
  const selectedOpt = selectedIdx >= 0 ? options[selectedIdx] : undefined

  const syncPosition = () => {
    const el = triggerRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    // --- 说明文字可能换行，按实际可用空间决定方向和滚动高度 ---
    const below = window.innerHeight - rect.bottom - MENU_GAP - VIEWPORT_MARGIN
    const above = rect.top - MENU_GAP - VIEWPORT_MARGIN
    const openUp = below < MENU_MAX_HEIGHT && above > below
    const width = Math.min(Math.max(rect.width, 160), window.innerWidth - 2 * VIEWPORT_MARGIN)
    setPos({
      top: openUp ? rect.top - MENU_GAP : rect.bottom + MENU_GAP,
      left: Math.max(VIEWPORT_MARGIN, Math.min(rect.left, window.innerWidth - width - VIEWPORT_MARGIN)),
      width,
      maxHeight: Math.min(MENU_MAX_HEIGHT, openUp ? above : below),
      openUp,
    })
  }

  useLayoutEffect(() => {
    if (!open) return
    syncPosition()
    setActiveIdx(selectedIdx >= 0 ? selectedIdx : 0)
  }, [open, options.length, selectedIdx])

  useEffect(() => {
    if (!open) return
    const onOutside = (e: MouseEvent) => {
      const target = e.target as Node
      if (triggerRef.current?.contains(target) || menuRef.current?.contains(target)) return
      setOpen(false)
    }
    const onResizeOrScroll = (e: Event) => {
      if (menuRef.current && e.target instanceof Node && menuRef.current.contains(e.target)) return
      syncPosition()
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        // --- Esc 先收起当前菜单，避免同时关掉外层编辑窗口 ---
        e.stopPropagation()
        e.preventDefault()
        setOpen(false)
        triggerRef.current?.focus()
      } else if (e.key === 'ArrowDown') {
        e.preventDefault()
        setActiveIdx((i) => {
          for (let step = 1; step <= options.length; step++) {
            const nxt = (Math.max(i, -1) + step) % options.length
            if (!options[nxt]?.disabled) return nxt
          }
          return i
        })
      } else if (e.key === 'ArrowUp') {
        e.preventDefault()
        setActiveIdx((i) => {
          for (let step = 1; step <= options.length; step++) {
            const nxt = (Math.max(i, 0) - step + options.length) % options.length
            if (!options[nxt]?.disabled) return nxt
          }
          return i
        })
      } else if (e.key === 'Enter') {
        if (activeIdx >= 0 && options[activeIdx] && !options[activeIdx].disabled) {
          e.preventDefault()
          onChange(String(options[activeIdx].value))
          setOpen(false)
          triggerRef.current?.focus()
        }
      }
    }
    document.addEventListener('mousedown', onOutside)
    document.addEventListener('keydown', onKey)
    window.addEventListener('resize', onResizeOrScroll)
    window.addEventListener('scroll', onResizeOrScroll, true)
    return () => {
      document.removeEventListener('mousedown', onOutside)
      document.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', onResizeOrScroll)
      window.removeEventListener('scroll', onResizeOrScroll, true)
    }
  }, [open, options, activeIdx, onChange])

  // Read live document theme so Portal inherits exact tokens in all 8 skins (including classic Day/Night).
  const docTheme =
    typeof document !== 'undefined' ? document.documentElement.getAttribute('data-panel-theme') || 'classic' : 'classic'
  const docNight =
    typeof document !== 'undefined' ? document.documentElement.getAttribute('data-night') === 'true' : false
  const portalClassicClass = docTheme === 'classic' ? (docNight ? 'theme-meow-dark' : 'theme-meow-light') : ''

  const padClass = size === 'sm' ? 'px-2.5 py-1.5 text-xs' : 'px-3.5 py-2.5 text-[13px]'

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        disabled={disabled}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-label={ariaLabel}
        data-skin-select={testId || 'true'}
        data-skin-select-open={open ? 'true' : 'false'}
        onClick={() => {
          if (!disabled) setOpen((v) => !v)
        }}
        className={`m-input skin-select-trigger inline-flex items-center justify-between gap-2 text-left cursor-pointer select-none transition ${padClass} ${
          disabled ? 'opacity-50 cursor-not-allowed' : ''
        } ${className}`}
      >
        <span className="truncate flex-1 min-w-0">
          {selectedOpt ? (
            selectedOpt.label
          ) : (
            <span className="m-muted">{placeholder}</span>
          )}
        </span>
        <ChevronDown
          className={`w-3.5 h-3.5 shrink-0 m-muted transition-transform duration-200 ${open ? 'rotate-180' : ''}`}
        />
      </button>

      {open &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            ref={menuRef}
            role="listbox"
            data-skin-select-menu={testId || 'true'}
            data-open-up={pos.openUp ? 'true' : 'false'}
            data-panel-theme={docTheme}
            data-night={docNight ? 'true' : 'false'}
            className={`${portalClassicClass} skin-popover skin-select-menu fixed z-[90] p-1.5 overflow-y-auto ${menuClassName}`}
            style={{
              top: pos.top,
              left: pos.left,
              width: pos.width,
              maxWidth: 'calc(100vw - 16px)',
              maxHeight: pos.maxHeight,
              transform: pos.openUp ? 'translateY(-100%)' : undefined,
            }}
          >
            {options.length === 0 ? (
              <div className="px-3 py-2 text-xs m-muted text-center">{tr('暂无可选项', 'No options available')}</div>
            ) : (
              options.map((opt, idx) => {
                const isSelected = String(opt.value) === strVal
                const isActive = idx === activeIdx
                return (
                  <button
                    key={`${opt.value}-${idx}`}
                    type="button"
                    role="option"
                    aria-selected={isSelected}
                    disabled={opt.disabled}
                    data-skin-option-value={String(opt.value)}
                    onMouseEnter={() => setActiveIdx(idx)}
                    onClick={() => {
                      if (opt.disabled) return
                      onChange(String(opt.value))
                      setOpen(false)
                    }}
                    className={`skin-select-option w-full text-left px-3 py-2 rounded-lg text-[13px] flex items-center justify-between gap-2 transition cursor-pointer ${
                      opt.disabled ? 'opacity-45 cursor-not-allowed' : ''
                    } ${isSelected ? 'skin-select-option-selected font-semibold' : ''} ${
                      isActive && !isSelected ? 'skin-select-option-hover' : ''
                    }`}
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <span className="truncate">{opt.label}</span>
                        {opt.badge && (
                          <span className="px-1.5 py-0.2 rounded text-[10px] font-mono m-subtle m-muted shrink-0">
                            {opt.badge}
                          </span>
                        )}
                      </div>
                      {opt.description && (
                        <div className="text-[10px] opacity-75 mt-0.5 leading-snug">{opt.description}</div>
                      )}
                    </div>
                    {isSelected && <Check className="w-3.5 h-3.5 shrink-0" />}
                  </button>
                )
              })
            )}
          </div>,
          document.body
        )}
    </>
  )
}
