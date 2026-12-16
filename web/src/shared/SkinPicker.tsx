import { tr } from './language.ts'
import React, { useEffect, useRef, useState } from 'react'
import { Check, Moon, Palette, RotateCcw, Sun } from 'lucide-react'
import { getSkinMeta, SKINS, SkinID } from './themes'

interface SkinPickerProps {
  theme: SkinID
  night: boolean
  onSelectTheme: (id: SkinID) => void
  onToggleNight: () => void
  variant?: 'panel' | 'probe' | 'toolbar'
  showResetDefault?: boolean
  onResetDefault?: () => void
}

/**
 * Hidden SVG filter definitions powering viscous metaball nav effects in liquid-latte.
 * Safe across all bundles (zero external dependencies).
 */
export const SkinSvgFilters: React.FC = () => (
  <svg width="0" height="0" style={{ position: 'absolute', pointerEvents: 'none' }} aria-hidden="true">
    <defs>
      <filter id="skin-gooey-metaball">
        <feGaussianBlur in="SourceGraphic" stdDeviation="6" result="blur" />
        <feColorMatrix
          in="blur"
          mode="matrix"
          values="1 0 0 0 0  0 1 0 0 0  0 0 1 0 0  0 0 0 18 -7"
          result="goo"
        />
        <feComposite in="SourceGraphic" in2="goo" operator="atop" />
      </filter>
    </defs>
  </svg>
)

export const SkinPicker: React.FC<SkinPickerProps> = ({
  theme,
  night,
  onSelectTheme,
  onToggleNight,
  variant = 'panel',
  showResetDefault = false,
  onResetDefault,
}) => {
  const [open, setOpen] = useState(false)
  const boxRef = useRef<HTMLDivElement | null>(null)
  const current = getSkinMeta(theme)
  const swatches = night ? current.nightSwatches : current.daySwatches

  useEffect(() => {
    if (!open) return
    const onDocClick = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    document.addEventListener('mousedown', onDocClick)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDocClick)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  const mutedColor = variant === 'probe' ? 'var(--p-muted)' : 'var(--m-muted)'
  const borderColor = variant === 'probe' ? 'var(--p-border)' : 'var(--m-border)'
  const subtleBg = variant === 'probe' ? 'var(--p-subtle)' : 'var(--m-subtle)'
  const accentColor = variant === 'probe' ? 'var(--p-accent, #3b82f6)' : 'var(--m-cocoa)'

  return (
    <div ref={boxRef} className={variant === 'probe' ? 'relative' : 'md:relative'}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        data-skin-picker-trigger="true"
        aria-expanded={open}
        aria-label={tr('切换皮肤风格', 'Change theme')}
        className={
          variant === 'toolbar' ? 'relative grid place-items-center size-8 sm:size-9 rounded-full hover:bg-[var(--m-card)]'
          : variant === 'probe'
            ? 'p-btn px-2.5 py-1.5 inline-flex items-center gap-1.5 text-xs font-medium cursor-pointer'
            : 'max-w-full px-2.5 py-1.5 rounded-full m-subtle inline-flex items-center gap-1.5 text-xs font-medium hover:opacity-90 cursor-pointer border m-border'
        }
        title={tr('当前皮肤: {0} ({1})', 'Current theme: {0} ({1})', current.name, current.enName)}
      >
        <span
          className={variant === 'toolbar' ? 'absolute right-1 top-1 size-2 rounded-full border border-[var(--m-card)]' : 'w-2.5 h-2.5 rounded-full shrink-0 border border-black/15'}
          style={{ background: swatches[1] }}
        />
        <Palette size={variant === 'toolbar' ? 17 : 14} className="shrink-0" />
        {variant !== 'toolbar' && <span className="hidden md:inline max-w-[78px] truncate">{current.name}</span>}
      </button>

      {open && (
        <div
          data-skin-picker-popover="true"
          className={`skin-popover absolute mt-2 max-h-[70dvh] overflow-y-auto overscroll-contain p-3.5 z-50 space-y-3 ${
            variant === 'probe' ? 'right-0 w-[316px] sm:w-[360px]' : 'inset-x-0 top-full md:left-auto md:w-[360px]'
          }`}
        >
          <div className="flex items-center justify-between gap-2 pb-2 border-b" style={{ borderColor }}>
            <div>
              <div className="text-xs font-bold tracking-tight">{tr('皮肤与材质切换', 'Themes and textures')}</div>
              <div className="text-[11px]" style={{ color: mutedColor }}>
                {tr('7 款护眼材质样板 + 经典默认，日夜双色同步适配', 'Choose from seven textures and the classic theme. Each has a light and dark mode.')}
              </div>
            </div>
            <button
              type="button"
              onClick={onToggleNight}
              data-skin-night-toggle="true"
              className="px-2.5 py-1 rounded-full text-[11px] font-medium inline-flex items-center gap-1 cursor-pointer border"
              style={{ background: subtleBg, borderColor }}
            >
              {night ? <Sun className="w-3 h-3" /> : <Moon className="w-3 h-3" />}
              <span>{night ? tr('日间', 'Light') : tr('夜间', 'Dark')}</span>
            </button>
          </div>

          <div className="grid grid-cols-2 gap-2">
            {SKINS.map((s) => {
              const active = s.id === theme
              const pal = night ? s.nightSwatches : s.daySwatches
              return (
                <button
                  key={s.id}
                  type="button"
                  data-skin-option={s.id}
                  onClick={() => {
                    onSelectTheme(s.id)
                    setOpen(false)
                  }}
                  className="text-left p-2.5 rounded-xl border transition-all cursor-pointer flex flex-col gap-1.5 hover:opacity-95"
                  style={{
                    background: active ? subtleBg : 'transparent',
                    borderColor: active ? accentColor : borderColor,
                    boxShadow: active ? `0 0 0 1px ${accentColor}` : undefined,
                  }}
                >
                  <div className="flex items-center justify-between gap-1">
                    <div className="flex items-center gap-1">
                      {pal.map((hex, i) => (
                        <span
                          key={i}
                          className="w-3 h-3 rounded-full border border-black/15 shrink-0"
                          style={{ background: hex }}
                        />
                      ))}
                    </div>
                    {active ? (
                      <Check className="w-3.5 h-3.5 shrink-0" style={{ color: accentColor }} />
                    ) : (
                      <span className="text-[10px] font-mono opacity-65">{s.feel}</span>
                    )}
                  </div>
                  <div className="text-xs font-bold leading-tight truncate">{s.name}</div>
                  <div className="text-[10px] leading-snug line-clamp-2" style={{ color: mutedColor }}>
                    {s.tagline}
                  </div>
                </button>
              )
            })}
          </div>

          {showResetDefault && onResetDefault && (
            <div className="pt-2 border-t flex items-center justify-between" style={{ borderColor }}>
              <span className="text-[10px]" style={{ color: mutedColor }}>
                {tr('当前为浏览器本地偏好', 'Using this browser\'s preference')}
              </span>
              <button
                type="button"
                onClick={() => {
                  onResetDefault()
                  setOpen(false)
                }}
                className="inline-flex items-center gap-1 text-[11px] font-medium cursor-pointer hover:opacity-80"
                style={{ color: accentColor }}
              >
                <RotateCcw className="w-3 h-3" />
                {tr('跟随站点默认', 'Use site default')}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
