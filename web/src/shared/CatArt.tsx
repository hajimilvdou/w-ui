import React, { useId } from 'react'

// Refined studio cel-shaded cat emblem for W-UI (used ONLY inside Admin & Friend Portal, never on public probe).
export const SmilingCatLogo: React.FC<{ size?: number }> = ({ size = 24 }) => {
  const uid = useId().replace(/:/g, '')
  return (
    <svg width={size} height={size} viewBox="0 0 36 36" fill="none" aria-label="W-UI">
      <defs>
        <linearGradient id={`cat-bg-${uid}`} x1="4" y1="3" x2="32" y2="33" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FCE7D4" />
          <stop offset="100%" stopColor="#F5CBB5" />
        </linearGradient>
        <linearGradient id={`cat-fur-${uid}`} x1="18" y1="7" x2="18" y2="29" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FFFDF9" />
          <stop offset="100%" stopColor="#F8ECDF" />
        </linearGradient>
        <linearGradient id={`cat-ear-${uid}`} x1="18" y1="7" x2="18" y2="15" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#F7A7BF" />
          <stop offset="100%" stopColor="#FCD4DE" />
        </linearGradient>
      </defs>
      <circle cx="18" cy="18" r="16.5" fill={`url(#cat-bg-${uid})`} stroke="#D59A7E" strokeWidth="1.2" />
      {/* Soft shadow under head */}
      <ellipse cx="18" cy="29.5" rx="8.5" ry="2.2" fill="#CFA188" opacity="0.28" />
      {/* Cat silhouette with crisp pointed ears */}
      <path
        d="M8.4 15.8L9.6 8.2C9.8 7.3 10.8 6.9 11.5 7.5L15.6 11C17.1 10.6 18.9 10.6 20.4 11L24.5 7.5C25.2 6.9 26.2 7.3 26.4 8.2L27.6 15.8C29 18.6 28.4 23.8 25.3 26.4C22.6 28.6 13.4 28.6 10.7 26.4C7.6 23.8 7 18.6 8.4 15.8Z"
        fill={`url(#cat-fur-${uid})`}
        stroke="#4A3229"
        strokeWidth="1.65"
        strokeLinejoin="round"
      />
      {/* Warm inner ears */}
      <path d="M10.7 13.2L11.4 9.6L14.2 12" fill={`url(#cat-ear-${uid})`} />
      <path d="M25.3 13.2L24.6 9.6L21.8 12" fill={`url(#cat-ear-${uid})`} />
      {/* Subtle chestnut forehead tuft */}
      <path d="M16.2 10.9L17.4 13.4L18.4 11.3L19.6 13.4L20.5 11" stroke="#8C5943" strokeWidth="1.35" strokeLinecap="round" strokeLinejoin="round" />
      {/* Happy curved smiling eyes */}
      <path d="M12.1 18.6C12.8 17 14.8 17 15.5 18.6" stroke="#4A3229" strokeWidth="1.75" strokeLinecap="round" />
      <path d="M20.5 18.6C21.2 17 23.2 17 23.9 18.6" stroke="#4A3229" strokeWidth="1.75" strokeLinecap="round" />
      {/* Rosy blush */}
      <ellipse cx="11.2" cy="21" rx="2.1" ry="1.15" fill="#F29DB6" opacity="0.72" />
      <ellipse cx="24.8" cy="21" rx="2.1" ry="1.15" fill="#F29DB6" opacity="0.72" />
      {/* Tiny nose & cat smile */}
      <path d="M17.2 20.1H18.8L18 21.1Z" fill="#D46C84" />
      <path
        d="M14.8 22.1C15.5 23.6 17.2 23.6 18 22C18.8 23.6 20.5 23.6 21.2 22.1"
        stroke="#C44B6C"
        strokeWidth="1.6"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      {/* Mini collar bell */}
      <circle cx="18" cy="27.8" r="2.2" fill="#F4C14F" stroke="#4A3229" strokeWidth="1.1" />
      <circle cx="17.4" cy="27.2" r="0.55" fill="#FFF7DC" />
    </svg>
  )
}

export const SleepingCatIllustration: React.FC = () => {
  const uid = useId().replace(/:/g, '')
  return (
    <svg width="88" height="58" viewBox="0 0 96 64" fill="none" aria-hidden="true">
      <defs>
        <linearGradient id={`sleep-body-${uid}`} x1="16" y1="22" x2="78" y2="54" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="var(--m-card)" />
          <stop offset="100%" stopColor="var(--m-subtle)" />
        </linearGradient>
      </defs>
      {/* Cozy cushion shadow */}
      <ellipse cx="47" cy="54" rx="34" ry="5.5" fill="var(--m-border)" opacity="0.45" />
      {/* Curled body */}
      <path
        d="M18 46C18 32 29 24 46 24C63 24 75 33 75 45C75 50 69 53 58 53H29C22 53 18 50 18 46Z"
        fill={`url(#sleep-body-${uid})`}
        stroke="var(--m-muted)"
        strokeWidth="1.7"
        strokeLinejoin="round"
      />
      {/* Ears */}
      <path
        d="M27 30L29.5 18.5L36.5 25.5C39.8 24.4 43.2 24.4 46.5 25.5L53.5 18.5L56 30"
        fill="var(--m-card)"
        stroke="var(--m-muted)"
        strokeWidth="1.7"
        strokeLinejoin="round"
      />
      <path d="M30.4 25.8L31.4 21.8L34.7 25" fill="var(--m-rose-soft)" />
      <path d="M52.6 25.8L51.6 21.8L48.3 25" fill="var(--m-rose-soft)" />
      {/* Peaceful sleeping eyes */}
      <path d="M33.5 36.2C34.8 37.8 37.2 37.8 38.5 36.2" stroke="var(--m-muted)" strokeWidth="1.65" strokeLinecap="round" />
      <path d="M44.5 36.2C45.8 37.8 48.2 37.8 49.5 36.2" stroke="var(--m-muted)" strokeWidth="1.65" strokeLinecap="round" />
      {/* Blush & smile */}
      <ellipse cx="31.5" cy="39" rx="2.4" ry="1.3" fill="var(--m-rose)" opacity="0.28" />
      <ellipse cx="51.5" cy="39" rx="2.4" ry="1.3" fill="var(--m-rose)" opacity="0.28" />
      <path d="M38.5 40.5C39.3 41.8 41 41.8 41.5 40.5C42 41.8 43.7 41.8 44.5 40.5" stroke="var(--m-rose)" strokeWidth="1.6" strokeLinecap="round" />
      {/* Curled tail */}
      <path d="M74 45C82 44 85 38 82.5 32.5C81 29.3 78.2 29.8 77.6 32" stroke="var(--m-muted)" strokeWidth="1.7" strokeLinecap="round" />
      {/* Floating dream sparkles (zero text) */}
      <circle cx="67" cy="18" r="2" fill="var(--m-rose)" opacity="0.5" />
      <circle cx="74" cy="12" r="1.4" fill="var(--m-amber)" opacity="0.65" />
      <circle cx="62" cy="13" r="1.1" fill="var(--m-muted)" opacity="0.45" />
    </svg>
  )
}

// Studio cel-shaded starry drooling cat emblem for Drool Mode pill button & wizard header (zero Unicode emojis).
export const DroolCatIcon: React.FC<{ size?: number }> = ({ size = 20 }) => {
  const uid = useId().replace(/:/g, '')
  return (
    <svg width={size} height={size} viewBox="0 0 36 36" fill="none" aria-hidden="true">
      <defs>
        <linearGradient id={`drool-bg-${uid}`} x1="4" y1="3" x2="32" y2="33" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FDE4DF" />
          <stop offset="100%" stopColor="#F8C2C8" />
        </linearGradient>
        <linearGradient id={`drool-fur-${uid}`} x1="18" y1="7" x2="18" y2="29" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FFFDF9" />
          <stop offset="100%" stopColor="#F9ECE2" />
        </linearGradient>
        <linearGradient id={`drool-drop-${uid}`} x1="21.5" y1="22.5" x2="21.5" y2="30.5" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#B8EAFF" />
          <stop offset="100%" stopColor="#45A9FA" />
        </linearGradient>
      </defs>
      <circle cx="18" cy="18" r="16.5" fill={`url(#drool-bg-${uid})`} stroke="#DF8E9B" strokeWidth="1.2" />
      <path
        d="M8.3 15.6L9.5 8.1C9.7 7.2 10.7 6.8 11.4 7.4L15.6 10.9C17.1 10.5 18.9 10.5 20.4 10.9L24.6 7.4C25.3 6.8 26.3 7.2 26.5 8.1L27.7 15.6C29.1 18.5 28.5 23.7 25.4 26.3C22.7 28.5 13.3 28.5 10.6 26.3C7.5 23.7 6.9 18.5 8.3 15.6Z"
        fill={`url(#drool-fur-${uid})`}
        stroke="#4A3229"
        strokeWidth="1.65"
        strokeLinejoin="round"
      />
      <path d="M10.7 13.1L11.4 9.5L14.2 11.9" fill="#F8AFC3" />
      <path d="M25.3 13.1L24.6 9.5L21.8 11.9" fill="#F8AFC3" />
      {/* Sparkling anime starry eyes */}
      <circle cx="13.8" cy="17.9" r="2.6" fill="#593524" />
      <circle cx="22.2" cy="17.9" r="2.6" fill="#593524" />
      <path d="M13.8 15.9L14.3 17.3L15.7 17.8L14.3 18.3L13.8 19.7L13.3 18.3L11.9 17.8L13.3 17.3Z" fill="#FFD966" />
      <path d="M22.2 15.9L22.7 17.3L24.1 17.8L22.7 18.3L22.2 19.7L21.7 18.3L20.3 17.8L21.7 17.3Z" fill="#FFD966" />
      {/* Rosy blush */}
      <ellipse cx="10.7" cy="20.8" rx="2.1" ry="1.15" fill="#F395B1" opacity="0.82" />
      <ellipse cx="25.3" cy="20.8" rx="2.1" ry="1.15" fill="#F395B1" opacity="0.82" />
      {/* Happy open cat mouth */}
      <path
        d="M14.7 21.4C15.5 23.6 20.5 23.6 21.3 21.4C20.2 21.9 15.8 21.9 14.7 21.4Z"
        fill="#EA7A8E"
        stroke="#4A3229"
        strokeWidth="1.25"
        strokeLinejoin="round"
      />
      {/* Crystal glistening drool droplet */}
      <path
        d="M21.4 22.8C22.6 24.9 23.5 26.8 23.5 28.3C23.5 29.6 22.5 30.6 21.3 30.6C20.1 30.6 19.1 29.6 19.1 28.3C19.1 26.8 20.2 24.9 21.4 22.8Z"
        fill={`url(#drool-drop-${uid})`}
        stroke="#2A7BE4"
        strokeWidth="1.2"
        strokeLinejoin="round"
      />
      <ellipse cx="20.7" cy="27.8" rx="0.65" ry="1.05" fill="#FFFFFF" opacity="0.92" />
    </svg>
  )
}
