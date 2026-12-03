import React from 'react'

export const RegionFlag: React.FC<{ code?: string; className?: string }> = ({ code = '', className = '' }) => {
  const c = (code || '').trim().toUpperCase()
  const cls = `inline-block shrink-0 rounded-[2px] ${className}`
  if (!c || c === 'AUTO') {
    return (
      <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="AUTO">
        <rect width="16" height="11" rx="1.5" fill="currentColor" fillOpacity="0.12" />
        <circle cx="8" cy="5.5" r="3.6" fill="none" stroke="currentColor" strokeOpacity="0.65" strokeWidth="0.9" />
        <path d="M4.5 5.5h7M8 1.9c1.2 1.1 1.2 6.1 0 7.2M8 1.9c-1.2 1.1-1.2 6.1 0 7.2" fill="none" stroke="currentColor" strokeOpacity="0.55" strokeWidth="0.75" />
      </svg>
    )
  }
  switch (c) {
    case 'US':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="US">
          <rect width="16" height="11" fill="#fff" />
          <path d="M0 0h16v1.6H0zm0 3.1h16v1.6H0zm0 3.1h16v1.6H0zm0 3.1h16V11H0z" fill="#c93b4b" />
          <rect width="7.2" height="6" fill="#2b4c8c" />
        </svg>
      )
    case 'JP':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="JP">
          <rect width="16" height="11" fill="#fff" stroke="#d1c9bf" strokeWidth="0.6" />
          <circle cx="8" cy="5.5" r="2.9" fill="#c9384a" />
        </svg>
      )
    case 'HK':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="HK">
          <rect width="16" height="11" fill="#cf3544" />
          <circle cx="8" cy="5.5" r="2.3" fill="none" stroke="#fff" strokeWidth="1.1" />
        </svg>
      )
    case 'SG':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="SG">
          <rect width="16" height="5.5" fill="#d93b48" />
          <rect y="5.5" width="16" height="5.5" fill="#fff" />
          <circle cx="4.4" cy="2.8" r="1.4" fill="#fff" />
        </svg>
      )
    case 'DE':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="DE">
          <rect width="16" height="3.7" fill="#1e1e1e" />
          <rect y="3.7" width="16" height="3.7" fill="#d63031" />
          <rect y="7.4" width="16" height="3.6" fill="#f1c40f" />
        </svg>
      )
    case 'GB':
    case 'UK':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="GB">
          <rect width="16" height="11" fill="#23408e" />
          <path d="M0 5.5h16M8 0v11" stroke="#fff" strokeWidth="2.8" />
          <path d="M0 5.5h16M8 0v11" stroke="#cf2e39" strokeWidth="1.5" />
        </svg>
      )
    case 'KR':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="KR">
          <rect width="16" height="11" fill="#fff" stroke="#d1c9bf" strokeWidth="0.6" />
          <path d="M5.4 5.5a2.6 2.6 0 0 1 5.2 0Z" fill="#cd2e3a" />
          <path d="M10.6 5.5a2.6 2.6 0 0 1-5.2 0Z" fill="#0047a0" />
        </svg>
      )
    case 'NL':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="NL">
          <rect width="16" height="3.7" fill="#ae1c28" />
          <rect y="3.7" width="16" height="3.7" fill="#fff" />
          <rect y="7.4" width="16" height="3.6" fill="#21468b" />
        </svg>
      )
    case 'FR':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="FR">
          <rect width="5.3" height="11" fill="#002395" />
          <rect x="5.3" width="5.4" height="11" fill="#fff" />
          <rect x="10.7" width="5.3" height="11" fill="#ed2939" />
        </svg>
      )
    case 'TW':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="TW">
          <rect width="16" height="11" fill="#dc2626" />
          <rect width="8" height="5.8" fill="#1e3a8a" />
          <circle cx="4" cy="2.9" r="1.4" fill="#fff" />
        </svg>
      )
    case 'CA':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="CA">
          <rect width="4" height="11" fill="#d80621" />
          <rect x="4" width="8" height="11" fill="#fff" />
          <rect x="12" width="4" height="11" fill="#d80621" />
          <rect x="6.8" y="4" width="2.4" height="3" fill="#d80621" />
        </svg>
      )
    case 'AU':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="AU">
          <rect width="16" height="11" fill="#012169" />
          <path d="M0 2.7h7.5M3.7 0v5.5" stroke="#fff" strokeWidth="1.4" />
          <path d="M0 2.7h7.5M3.7 0v5.5" stroke="#c8102e" strokeWidth="0.7" />
          <circle cx="12" cy="3.5" r="0.8" fill="#fff" />
          <circle cx="13.2" cy="6.2" r="0.7" fill="#fff" />
          <circle cx="11.5" cy="8.3" r="0.9" fill="#fff" />
        </svg>
      )
    case 'CN':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="CN">
          <rect width="16" height="11" fill="#de2910" />
          <circle cx="3.6" cy="3.4" r="1.4" fill="#ffde00" />
          <circle cx="6.2" cy="1.9" r="0.45" fill="#ffde00" />
          <circle cx="6.8" cy="3.4" r="0.45" fill="#ffde00" />
          <circle cx="6.2" cy="4.9" r="0.45" fill="#ffde00" />
        </svg>
      )
    case 'RU':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="RU">
          <rect width="16" height="3.7" fill="#fff" />
          <rect y="3.7" width="16" height="3.7" fill="#0039a6" />
          <rect y="7.4" width="16" height="3.6" fill="#d52b1e" />
        </svg>
      )
    case 'SE':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="SE">
          <rect width="16" height="11" fill="#006aa7" />
          <path d="M0 5.5h16M5.5 0v11" stroke="#fecc00" strokeWidth="2.1" />
        </svg>
      )
    case 'CH':
      return (
        <svg className={cls} width="16" height="11" viewBox="0 0 16 11" aria-label="CH">
          <rect width="16" height="11" fill="#d52b1e" />
          <path d="M5 5.5h6M8 2.5v6" stroke="#fff" strokeWidth="1.9" />
        </svg>
      )
    default:
      return (
        <span className="inline-flex items-center justify-center px-1 rounded text-[10px] font-mono font-semibold bg-black/10">
          {c.slice(0, 2)}
        </span>
      )
  }
}
