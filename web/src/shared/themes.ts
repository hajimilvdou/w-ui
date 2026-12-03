import { useEffect } from 'react'

export type SkinID =
  | 'classic'
  | 'mochi-clay'
  | 'matcha-washi'
  | 'tactile-keycap'
  | 'polar-glass'
  | 'cozy-pixel'
  | 'rose-bento'
  | 'liquid-latte'

export interface SkinMeta {
  id: SkinID
  name: string
  enName: string
  tagline: string
  feel: string
  daySwatches: [string, string, string]
  nightSwatches: [string, string, string]
  radiusHint: string
}

export const SKINS: SkinMeta[] = [
  {
    id: 'classic',
    name: '经典默认',
    enName: 'Classic Default',
    tagline: '原版暖调奶茶与深邃状态夜色',
    feel: '经典均衡',
    daySwatches: ['#FAF6F0', '#785443', '#C83E73'],
    nightSwatches: ['#171412', '#A67C68', '#24B89F'],
    radiusHint: '16px',
  },
  {
    id: 'mochi-clay',
    name: '软陶云团',
    enName: 'Mochi Clay',
    tagline: '暖杏奶油与 Q 弹果冻双层内阴影',
    feel: 'Q 弹圆润',
    daySwatches: ['#F8F3EC', '#EE785F', '#43B086'],
    nightSwatches: ['#221C19', '#F0856E', '#52C297'],
    radiusHint: '26px',
  },
  {
    id: 'matcha-washi',
    name: '森系和纸',
    enName: 'Matcha Washi',
    tagline: '宣纸微纤维肌理、极细墨线与沉静阻尼',
    feel: '东方留白',
    daySwatches: ['#F2F3EC', '#35684C', '#C86D44'],
    nightSwatches: ['#141D17', '#63A882', '#65BA8E'],
    radiusHint: '14px',
  },
  {
    id: 'tactile-keycap',
    name: '暖调机械',
    enName: 'Tactile Keycap',
    tagline: '燕麦点阵手账与 3px 实体键帽按压感',
    feel: '硬核段落',
    daySwatches: ['#EEEFE9', '#F7A501', '#1D8A70'],
    nightSwatches: ['#1B1D17', '#F7A501', '#34C3A1'],
    radiusHint: '10px',
  },
  {
    id: 'polar-glass',
    name: '极地流光玻璃',
    enName: 'Polar Glass',
    tagline: '北欧极光氛围与光学鼠标追光毛玻璃',
    feel: '清透通亮',
    daySwatches: ['#E7EEF5', '#3A96AD', '#4E9A6F'],
    nightSwatches: ['#1B2129', '#88C0D0', '#A3BE8C'],
    radiusHint: '22px',
  },
  {
    id: 'cozy-pixel',
    name: '像素电子宠',
    enName: 'Cozy Pixel OS',
    tagline: '开心果绿像素点阵、0px 直角与复古条纹窗',
    feel: '复古掌机',
    daySwatches: ['#ECF1E4', '#E3784E', '#469A70'],
    nightSwatches: ['#17211C', '#EE8B64', '#63C493'],
    radiusHint: '0px',
  },
  {
    id: 'rose-bento',
    name: '晨曦玫瑰松',
    enName: 'Rose Pine Bento',
    tagline: '杂志衬线数字、柔雾便当盒与丝绒微浮',
    feel: '温润刊物',
    daySwatches: ['#FAF4ED', '#286983', '#D7827E'],
    nightSwatches: ['#1E1C1B', '#EBBCBA', '#9CCFD8'],
    radiusHint: '24px',
  },
  {
    id: 'liquid-latte',
    name: '丝绒流金拿铁',
    enName: 'Liquid Latte',
    tagline: '30px 奶泡张力曲面与 SVG 液滴粘连导航',
    feel: '丝滑流体',
    daySwatches: ['#F5EDE2', '#C47443', '#E5A97C'],
    nightSwatches: ['#191310', '#DF8E5C', '#62B890'],
    radiusHint: '30px',
  },
]

const VALID_SKIN_SET = new Set<string>(SKINS.map((s) => s.id))

export function normalizeSkinID(raw?: string | null): SkinID {
  if (raw && VALID_SKIN_SET.has(raw)) {
    return raw as SkinID
  }
  return 'classic'
}

export function getSkinMeta(id: SkinID): SkinMeta {
  return SKINS.find((s) => s.id === id) || SKINS[0]
}

export type SkinScope = 'panel' | 'probe' | 'portal'

function storageKeys(scope: SkinScope) {
  return {
    themeKey: `skin_pref_${scope}_theme`,
    nightKey: `skin_pref_${scope}_night`,
    customFlagKey: `skin_pref_${scope}_customized`,
  }
}

export function loadStoredSkin(scope: SkinScope, fallbackTheme: SkinID = 'classic', fallbackNight = false): {
  theme: SkinID
  night: boolean
  customized: boolean
} {
  try {
    const keys = storageKeys(scope)
    const rawTheme = localStorage.getItem(keys.themeKey)
    const rawNight = localStorage.getItem(keys.nightKey)
    const customized = localStorage.getItem(keys.customFlagKey) === '1'
    return {
      theme: rawTheme ? normalizeSkinID(rawTheme) : fallbackTheme,
      night: rawNight !== null ? rawNight === 'true' : fallbackNight,
      customized,
    }
  } catch {
    return { theme: fallbackTheme, night: fallbackNight, customized: false }
  }
}

export function saveStoredSkin(scope: SkinScope, theme: SkinID, night: boolean, markCustomized = true) {
  try {
    const keys = storageKeys(scope)
    localStorage.setItem(keys.themeKey, theme)
    localStorage.setItem(keys.nightKey, night ? 'true' : 'false')
    if (markCustomized) {
      localStorage.setItem(keys.customFlagKey, '1')
    }
  } catch {
    // ignore private browsing quota errors
  }
}

export function clearStoredSkinOverride(scope: SkinScope) {
  try {
    const keys = storageKeys(scope)
    localStorage.removeItem(keys.themeKey)
    localStorage.removeItem(keys.nightKey)
    localStorage.removeItem(keys.customFlagKey)
  } catch {
    // ignore
  }
}

export function applyDocumentSkin(theme: SkinID, night: boolean) {
  const root = document.documentElement
  root.setAttribute('data-panel-theme', theme)
  root.setAttribute('data-night', night ? 'true' : 'false')
  root.style.colorScheme = night ? 'dark' : 'light'
  try {
    window.dispatchEvent(new CustomEvent('panelthemechange', { detail: { theme, night } }))
  } catch {
    // ignore
  }
}

/**
 * Lightweight mouse-tracking optical specular spotlight for Polar Glass cards.
 * Only attaches listeners while theme === 'polar-glass'.
 */
export function usePolarSpotlight(active: boolean) {
  useEffect(() => {
    if (!active) return
    let raf = 0
    let lastTarget: HTMLElement | null = null
    let lastX = 0
    let lastY = 0

    const onMove = (e: PointerEvent) => {
      const target = (e.target as HTMLElement | null)?.closest('.m-card, .p-card') as HTMLElement | null
      if (!target || target.hasAttribute('data-node-card')) return
      lastTarget = target
      lastX = e.clientX
      lastY = e.clientY
      if (raf) return
      raf = window.requestAnimationFrame(() => {
        raf = 0
        if (!lastTarget) return
        const rect = lastTarget.getBoundingClientRect()
        const mx = Math.max(0, Math.min(rect.width, lastX - rect.left))
        const my = Math.max(0, Math.min(rect.height, lastY - rect.top))
        lastTarget.style.setProperty('--mx', `${mx.toFixed(1)}px`)
        lastTarget.style.setProperty('--my', `${my.toFixed(1)}px`)
      })
    }

    document.addEventListener('pointermove', onMove, { passive: true })
    return () => {
      document.removeEventListener('pointermove', onMove)
      if (raf) window.cancelAnimationFrame(raf)
    }
  }, [active])
}
