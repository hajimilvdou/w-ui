import { Languages } from 'lucide-react'
import { english, languageKey, tr } from './language'

export function LanguageButton({ compact = false }: { compact?: boolean }) {
  function switchLanguage() {
    try {
      localStorage.setItem(languageKey, english ? 'zh' : 'en')
    } catch {
      window.alert(tr('请允许站点存储后再切换语言。', 'Allow site storage before switching languages.'))
      return
    }
    location.reload()
  }

  return (
    <button type="button" onClick={switchLanguage}
      title={tr('切换到英语并刷新页面', 'Switch to Chinese and reload')}
      className={compact
        ? 'h-8 sm:h-9 min-w-8 sm:min-w-9 rounded-full text-xs font-semibold hover:bg-[var(--m-card)]'
        : 'm-subtle shrink-0 inline-flex items-center gap-1.5 rounded-full px-2 sm:px-3 py-2 text-sm font-medium'}>
      {!compact && <Languages className="hidden sm:block" size={16} />}{english ? '中文' : 'EN'}
    </button>
  )
}
