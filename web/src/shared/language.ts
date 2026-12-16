// --- 管理端和用户中心共用语言偏好，公开探针保留自己的语言设置。 ---
const panel = typeof document !== 'undefined' && document.documentElement.dataset.panel
export const languageKey = 'wui.language'
// 浏览器可禁止站点存储，此时沿用页面默认语言。
function storedEnglish() {
  try {
    return localStorage.getItem(languageKey) === 'en'
  } catch {
    return false
  }
}

export const english = !!panel && storedEnglish()
if (english) {
  document.documentElement.lang = 'en'
  if (panel === 'user') document.title = 'Subscription center'
}

/** 一次求值，允许译文按语序重新排列参数。 */
export function tr(zh: string, en: string, ...values: unknown[]): string {
  const text = english ? en : zh
  return values.length ? text.replace(/\{(\d+)\}/g, (_, i) => String(values[i])) : text
}
