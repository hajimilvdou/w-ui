import { tr } from './language.ts'
import React, { useId } from 'react'

export type CatgirlMood =
  | 'welcome'
  | 'drool'
  | 'thinking'
  | 'alert'
  | 'working'
  | 'celebrate'
  | 'error'

const MOOD_META: Record<
  CatgirlMood,
  {
    badge: string
    accent: string
    bgTop: string
    bgBot: string
    ring: string
    pillClass: string
  }
> = {
  welcome: {
    badge: tr('欢迎光临', 'Welcome'),
    accent: 'var(--m-cocoa)',
    bgTop: '#FFF6EB',
    bgBot: '#FBE4CF',
    ring: '#DFA987',
    pillClass: 'm-subtle',
  },
  drool: {
    badge: tr('流口水待命中', 'Ready to help'),
    accent: 'var(--m-rose)',
    bgTop: '#FFF1F4',
    bgBot: '#FAD3DF',
    ring: '#E489A4',
    pillClass: 'm-rose-pill',
  },
  thinking: {
    badge: tr('认真思考中', 'Thinking it over'),
    accent: 'var(--m-violet)',
    bgTop: '#F5F1FD',
    bgBot: '#E4DAFA',
    ring: '#A88EE0',
    pillClass: 'm-violet-pill',
  },
  alert: {
    badge: tr('贴心提醒', 'A quick reminder'),
    accent: 'var(--m-amber)',
    bgTop: '#FFF8EC',
    bgBot: '#FDE4BA',
    ring: '#E4A446',
    pillClass: 'm-amber-pill',
  },
  working: {
    badge: tr('全力施工中', 'Working on it'),
    accent: 'var(--m-teal)',
    bgTop: '#EDFAF6',
    bgBot: '#CEEFE5',
    ring: '#5BB89C',
    pillClass: 'm-teal-pill',
  },
  celebrate: {
    badge: tr('搞定发车啦', 'You\'re all set!'),
    accent: 'var(--m-rose)',
    bgTop: '#FFF4EF',
    bgBot: '#FCD8CC',
    ring: '#E88B8C',
    pillClass: 'm-rose-pill',
  },
  error: {
    badge: tr('别慌我来修', 'Let\'s fix this'),
    accent: 'var(--m-danger)',
    bgTop: '#FDF1F0',
    bgBot: '#F7D3D0',
    ring: '#DF817B',
    pillClass: 'bg-red-500/15 text-red-600 dark:text-red-400',
  },
}

// Pure hand-crafted vector SVG Kitty Guide mascot ("小喵导游") for W-UI Admin & Drool Mode.
// Zero raster/AI images; shares exact visual DNA with SmilingCatLogo & DroolCatIcon.
// Strictly excluded from public probe bundle.
export const CatgirlAvatar: React.FC<{ mood: CatgirlMood; size?: number }> = ({ mood, size = 94 }) => {
  const uid = useId().replace(/:/g, '')
  const meta = MOOD_META[mood] || MOOD_META.welcome
  const bgId = `cg-bg-${uid}`
  const furId = `cg-fur-${uid}`
  const earId = `cg-ear-${uid}`
  const bellId = `cg-bell-${uid}`
  const droolId = `cg-drl-${uid}`
  const isError = mood === 'error'
  const isThinking = mood === 'thinking'

  return (
    <div
      className="catgirl-frame relative shrink-0 select-none inline-flex items-center justify-center rounded-full"
      data-catgirl-avatar={mood}
      style={{ width: size, height: size }}
    >
      <svg
        width={size}
        height={size}
        viewBox="0 0 120 120"
        fill="none"
        role="img"
        aria-label={tr('小喵导游 - {0}', 'Kitty guide - {0}', meta.badge)}
        className="block overflow-visible"
      >
        <defs>
          <linearGradient id={bgId} x1="20" y1="10" x2="100" y2="112" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stopColor={meta.bgTop} />
            <stop offset="100%" stopColor={meta.bgBot} />
          </linearGradient>
          <linearGradient id={furId} x1="60" y1="26" x2="60" y2="96" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stopColor="#FFFDF9" />
            <stop offset="75%" stopColor="#FDF5EB" />
            <stop offset="100%" stopColor="#F5E5D5" />
          </linearGradient>
          <linearGradient id={earId} x1="60" y1="24" x2="60" y2="48" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stopColor="#F5A0B8" />
            <stop offset="100%" stopColor="#FCD4E0" />
          </linearGradient>
          <radialGradient id={bellId} cx="40%" cy="35%" r="65%">
            <stop offset="0%" stopColor="#FFF1A8" />
            <stop offset="55%" stopColor="#F5BF42" />
            <stop offset="100%" stopColor="#C98A1A" />
          </radialGradient>
          <linearGradient id={droolId} x1="71" y1="74" x2="71" y2="91" gradientUnits="userSpaceOnUse">
            <stop offset="0%" stopColor="#C5EEFF" />
            <stop offset="100%" stopColor="#45A9FA" />
          </linearGradient>
          <clipPath id={`cg-clip-${uid}`}>
            <circle cx="60" cy="60" r="54" />
          </clipPath>
        </defs>

        {/* Medallion Backdrop */}
        <circle cx="60" cy="60" r="56" fill={`url(#${bgId})`} stroke={meta.ring} strokeWidth="2.4" />
        <circle cx="60" cy="60" r="51" stroke="#FFFFFF" strokeWidth="1.4" strokeOpacity="0.68" />

        {/* Subtle ambient mood sparkles inside circle */}
        <g clipPath={`url(#cg-clip-${uid})`}>
          {mood === 'welcome' && (
            <g opacity="0.8">
              <path d="M22 36L23.5 40L27.5 41.5L23.5 43L22 47L20.5 43L16.5 41.5L20.5 40Z" fill="#E6A15C" />
              <circle cx="97" cy="38" r="2.6" fill="#E9869C" />
              <circle cx="24" cy="27" r="1.8" fill="#E9869C" opacity="0.65" />
            </g>
          )}
          {mood === 'drool' && (
            <g opacity="0.88">
              <path d="M21 34L22.6 38.4L27 40L22.6 41.6L21 46L19.4 41.6L15 40L19.4 38.4Z" fill="#F2B830" />
              <path d="M98 32L99.3 35.5L102.8 36.8L99.3 38.1L98 41.6L96.7 38.1L93.2 36.8L96.7 35.5Z" fill="#E56588" />
              <circle cx="25" cy="54" r="2" fill="#F2B830" />
            </g>
          )}
          {mood === 'celebrate' && (
            <g>
              <rect x="18" y="34" width="5.5" height="5.5" rx="1" fill="#F2B830" transform="rotate(24 20 36)" />
              <rect x="95" y="36" width="5.5" height="5.5" rx="1" fill="#E36588" transform="rotate(-18 97 38)" />
              <circle cx="26" cy="23" r="2.6" fill="#52B69A" />
              <circle cx="92" cy="22" r="2.4" fill="#F2B830" />
              <path d="M60 13L61.2 16.2L64.4 17.4L61.2 18.6L60 21.8L58.8 18.6L55.6 17.4L58.8 16.2Z" fill="#E36588" />
            </g>
          )}

          {/* Soft Shoulders & Cream Collar */}
          <path
            d="M32 114C34 95 45 86 60 86C75 86 86 95 88 114"
            fill="#FFFDF9"
            stroke="#3E2A22"
            strokeWidth="2.3"
            strokeLinecap="round"
          />
          <path
            d="M46 88L54 96L60 92L66 96L74 88"
            fill="#F9EFE5"
            stroke="#3E2A22"
            strokeWidth="1.9"
            strokeLinejoin="round"
          />

          {/* Head + Ears Group (subtle gentle tilt on 'thinking') */}
          <g transform={isThinking ? 'rotate(-4 60 60)' : undefined}>
            {/* Left & Right Cat Ears */}
            {isError ? (
              /* Gently drooped sad ears */
              <g>
                <path
                  d="M35 48L18 39C16.2 38.1 15.8 40.3 17.1 42.1L29 58"
                  fill={`url(#${furId})`}
                  stroke="#3E2A22"
                  strokeWidth="2.3"
                  strokeLinejoin="round"
                />
                <path d="M31 49L22 43.5L28.5 53.5Z" fill={`url(#${earId})`} />
                <path
                  d="M85 48L102 39C103.8 38.1 104.2 40.3 102.9 42.1L91 58"
                  fill={`url(#${furId})`}
                  stroke="#3E2A22"
                  strokeWidth="2.3"
                  strokeLinejoin="round"
                />
                <path d="M89 49L98 43.5L91.5 53.5Z" fill={`url(#${earId})`} />
              </g>
            ) : (
              /* Perky studio-crafted triangular cat ears */
              <g>
                <path
                  d="M30 52L27.5 25.5C27.2 22.8 30.1 21.2 32.3 22.8L49 35"
                  fill={`url(#${furId})`}
                  stroke="#3E2A22"
                  strokeWidth="2.3"
                  strokeLinejoin="round"
                />
                <path d="M32.5 46L31.4 29.5L43.8 38.5Z" fill={`url(#${earId})`} />
                <path
                  d="M90 52L92.5 25.5C92.8 22.8 89.9 21.2 87.7 22.8L71 35"
                  fill={`url(#${furId})`}
                  stroke="#3E2A22"
                  strokeWidth="2.3"
                  strokeLinejoin="round"
                />
                <path d="M87.5 46L88.6 29.5L76.2 38.5Z" fill={`url(#${earId})`} />
              </g>
            )}

            {/* Rounded Kitty Head Silhouette */}
            <path
              d="M27 60C27 42 40.5 32 60 32C79.5 32 93 42 93 60C93 77.5 79.5 89 60 89C40.5 89 27 77.5 27 60Z"
              fill={`url(#${furId})`}
              stroke="#3E2A22"
              strokeWidth="2.35"
            />
            {/* Soft lower jaw warm shadow */}
            <path
              d="M35 76C42 84.5 51 87 60 87C69 87 78 84.5 85 76"
              stroke="#EAD5C2"
              strokeWidth="3"
              strokeLinecap="round"
              opacity="0.6"
            />

            {/* Signature Cocoa Forehead Tabby Stripes */}
            <path d="M53.5 33.5L55.2 41.5" stroke="#9B6A52" strokeWidth="2.4" strokeLinecap="round" />
            <path d="M60 32.5L60 42.5" stroke="#855640" strokeWidth="2.8" strokeLinecap="round" />
            <path d="M66.5 33.5L64.8 41.5" stroke="#9B6A52" strokeWidth="2.4" strokeLinecap="round" />

            {/* Subtle Whiskers */}
            <g stroke="#7C5C4E" strokeWidth="1.5" strokeLinecap="round" opacity="0.65">
              <path d="M22 63L30 64.5" />
              <path d="M23 69L30.5 68.5" />
              <path d="M98 63L90 64.5" />
              <path d="M97 69L89.5 68.5" />
            </g>

            {/* Soft Rosy Cheek Blushes */}
            <ellipse
              cx="38.5"
              cy="69.5"
              rx="6.2"
              ry="3.4"
              fill="#F49CB5"
              opacity={mood === 'drool' || mood === 'celebrate' ? 0.72 : 0.48}
            />
            <ellipse
              cx="81.5"
              cy="69.5"
              rx="6.2"
              ry="3.4"
              fill="#F49CB5"
              opacity={mood === 'drool' || mood === 'celebrate' ? 0.72 : 0.48}
            />

            {/* === EYES BY MOOD === */}
            {mood === 'welcome' && (
              <g>
                <path d="M41.5 60.5C43.5 55.2 50.5 55.2 52.5 60.5" stroke="#3E2A22" strokeWidth="2.6" strokeLinecap="round" />
                <path d="M67.5 60.5C69.5 55.2 76.5 55.2 78.5 60.5" stroke="#3E2A22" strokeWidth="2.6" strokeLinecap="round" />
              </g>
            )}

            {mood === 'drool' && (
              <g>
                <circle cx="46.5" cy="59.5" r="6.4" fill="#3E2A22" />
                <circle cx="73.5" cy="59.5" r="6.4" fill="#3E2A22" />
                <path d="M46.5 54.4L47.7 58.1L51.4 59.3L47.7 60.5L46.5 64.2L45.3 60.5L41.6 59.3L45.3 58.1Z" fill="#FFD966" />
                <path d="M73.5 54.4L74.7 58.1L78.4 59.3L74.7 60.5L73.5 64.2L72.3 60.5L68.6 59.3L72.3 58.1Z" fill="#FFD966" />
                <circle cx="43.8" cy="56.5" r="1.4" fill="#FFFFFF" />
                <circle cx="70.8" cy="56.5" r="1.4" fill="#FFFFFF" />
              </g>
            )}

            {mood === 'thinking' && (
              <g>
                {/* Curious upward-glancing eyes + raised brow */}
                <path d="M41 51.5C43.5 49.5 47.5 49.5 50 51" stroke="#3E2A22" strokeWidth="1.9" strokeLinecap="round" />
                <path d="M69 50C71.5 48.2 76 48.5 78.5 50.5" stroke="#3E2A22" strokeWidth="1.9" strokeLinecap="round" />
                <circle cx="46.5" cy="59.5" r="5.5" fill="#3E2A22" />
                <circle cx="73.5" cy="59.5" r="5.5" fill="#3E2A22" />
                <circle cx="48.4" cy="57.4" r="2.1" fill="#FFFFFF" />
                <circle cx="75.4" cy="57.4" r="2.1" fill="#FFFFFF" />
                <circle cx="45" cy="61.5" r="1" fill="#E8B98A" />
                <circle cx="72" cy="61.5" r="1" fill="#E8B98A" />
              </g>
            )}

            {mood === 'alert' && (
              <g>
                <path d="M40.5 51C43.5 48.8 48.5 48.8 51.5 51" stroke="#3E2A22" strokeWidth="2" strokeLinecap="round" />
                <path d="M68.5 51C71.5 48.8 76.5 48.8 79.5 51" stroke="#3E2A22" strokeWidth="2" strokeLinecap="round" />
                <circle cx="46.5" cy="60" r="6" fill="#FFFFFF" stroke="#3E2A22" strokeWidth="2.1" />
                <circle cx="73.5" cy="60" r="6" fill="#FFFFFF" stroke="#3E2A22" strokeWidth="2.1" />
                <circle cx="46.5" cy="60" r="3.1" fill="#3E2A22" />
                <circle cx="73.5" cy="60" r="3.1" fill="#3E2A22" />
                <circle cx="45.2" cy="58.5" r="1.2" fill="#FFFFFF" />
                <circle cx="72.2" cy="58.5" r="1.2" fill="#FFFFFF" />
                {/* Cute anime sweatdrop */}
                <path d="M85 45C87 48.6 88.5 51.2 88.5 53C88.5 54.8 87 56.2 85 56.2C83 56.2 81.5 54.8 81.5 53C81.5 51.2 83 48.6 85 45Z" fill="#8CD8FF" stroke="#2D7FE6" strokeWidth="1.35" />
                <circle cx="84.1" cy="52.4" r="0.9" fill="#FFFFFF" />
              </g>
            )}

            {mood === 'working' && (
              <g>
                <circle cx="46.5" cy="60.5" r="5.4" fill="#3E2A22" />
                <circle cx="73.5" cy="60.5" r="5.4" fill="#3E2A22" />
                <circle cx="44.8" cy="58.6" r="2" fill="#FFFFFF" />
                <circle cx="71.8" cy="58.6" r="2" fill="#FFFFFF" />
                <circle cx="48.2" cy="62.2" r="1" fill="#88D9C5" />
                <circle cx="75.2" cy="62.2" r="1" fill="#88D9C5" />
                {/* Brass & Mint Engineer Goggles on Forehead */}
                <rect x="33" y="39" width="54" height="10.5" rx="5.2" fill="#6F4F3E" stroke="#3E2A22" strokeWidth="1.9" />
                <circle cx="47.5" cy="44.2" r="7.4" fill="#C9F4EB" stroke="#D9942F" strokeWidth="2.6" />
                <circle cx="72.5" cy="44.2" r="7.4" fill="#C9F4EB" stroke="#D9942F" strokeWidth="2.6" />
                <path d="M44.5 41.5L47.2 39.8" stroke="#FFFFFF" strokeWidth="1.8" strokeLinecap="round" />
                <path d="M69.5 41.5L72.2 39.8" stroke="#FFFFFF" strokeWidth="1.8" strokeLinecap="round" />
              </g>
            )}

            {mood === 'celebrate' && (
              <g>
                <path d="M40.5 60.5L46.5 55.2L52.5 60.5" stroke="#3E2A22" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round" />
                <path d="M67.5 60.5L73.5 55.2L79.5 60.5" stroke="#3E2A22" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round" />
              </g>
            )}

            {mood === 'error' && (
              <g>
                {/* Worried eyebrows + teary glossy eyes */}
                <path d="M40.5 53.5L51 50.5" stroke="#3E2A22" strokeWidth="2" strokeLinecap="round" />
                <path d="M79.5 53.5L69 50.5" stroke="#3E2A22" strokeWidth="2" strokeLinecap="round" />
                <circle cx="46.5" cy="60.5" r="5.6" fill="#3E2A22" />
                <circle cx="73.5" cy="60.5" r="5.6" fill="#3E2A22" />
                <circle cx="44.8" cy="58.4" r="2.1" fill="#FFFFFF" />
                <circle cx="71.8" cy="58.4" r="2.1" fill="#FFFFFF" />
                <ellipse cx="48.8" cy="64" rx="2.4" ry="1.4" fill="#9FDFFF" />
                <ellipse cx="71.2" cy="64" rx="2.4" ry="1.4" fill="#9FDFFF" />
              </g>
            )}

            {/* Cute Pink Nose */}
            <path d="M58 65.2H62L60 67.6Z" fill="#DC6C88" />

            {/* === MOUTH BY MOOD === */}
            {(mood === 'welcome' || mood === 'working') && (
              <path
                d="M52.5 70C54.2 73.2 58.2 73.2 60 69.8C61.8 73.2 65.8 73.2 67.5 70"
                stroke="#3E2A22"
                strokeWidth="2.1"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            )}

            {mood === 'drool' && (
              <g>
                <path
                  d="M52.5 69.5C54.3 76.2 65.7 76.2 67.5 69.5C64.5 70.6 55.5 70.6 52.5 69.5Z"
                  fill="#EB7891"
                  stroke="#3E2A22"
                  strokeWidth="1.9"
                  strokeLinejoin="round"
                />
                {/* Shimmering crystal drool drop at right corner of mouth (clear of collar bell) */}
                <path
                  d="M68.2 72.2C70.2 75.3 71.5 77.9 71.5 79.9C71.5 81.8 70 83.3 68.1 83.3C66.2 83.3 64.7 81.8 64.7 79.9C64.7 77.9 66.2 75.3 68.2 72.2Z"
                  fill={`url(#${droolId})`}
                  stroke="#2B7BE4"
                  strokeWidth="1.45"
                  strokeLinejoin="round"
                />
                <ellipse cx="67.2" cy="79.2" rx="0.95" ry="1.55" fill="#FFFFFF" opacity="0.92" />
              </g>
            )}

            {mood === 'thinking' && (
              <path d="M56.5 71.8C58.8 71 61.5 71.2 63.5 72.5" stroke="#3E2A22" strokeWidth="2.1" strokeLinecap="round" />
            )}

            {mood === 'alert' && (
              <ellipse cx="60" cy="72.8" rx="3.4" ry="4" fill="#EB7891" stroke="#3E2A22" strokeWidth="1.9" />
            )}

            {mood === 'celebrate' && (
              <path
                d="M51.5 69.2C53.6 77.2 66.4 77.2 68.5 69.2C64.8 70.4 55.2 70.4 51.5 69.2Z"
                fill="#EB7891"
                stroke="#3E2A22"
                strokeWidth="2"
                strokeLinejoin="round"
              />
            )}

            {mood === 'error' && (
              <path d="M54 73.5C56 71 58.2 71 60 72.5C61.8 71 64 71 66 73.5" stroke="#3E2A22" strokeWidth="2.1" strokeLinecap="round" />
            )}
          </g>

          {/* Rose Ribbon Bow & Golden Bell at Collar */}
          <g>
            <path d="M60 91L48.5 86.5C47 89.5 47 94.5 48.5 97.5L60 93Z" fill="#D85C79" stroke="#3E2A22" strokeWidth="1.8" strokeLinejoin="round" />
            <path d="M60 91L71.5 86.5C73 89.5 73 94.5 71.5 97.5L60 93Z" fill="#D85C79" stroke="#3E2A22" strokeWidth="1.8" strokeLinejoin="round" />
            <circle cx="60" cy="92.5" r="5.6" fill={`url(#${bellId})`} stroke="#3E2A22" strokeWidth="1.8" />
            <line x1="56.5" y1="94" x2="63.5" y2="94" stroke="#7D5112" strokeWidth="1.2" strokeLinecap="round" />
            <circle cx="60" cy="95.4" r="1.15" fill="#7D5112" />
            <circle cx="58.2" cy="90.6" r="1.2" fill="#FFFFFF" opacity="0.85" />
          </g>

          {/* Expressive Paws */}
          {mood === 'welcome' && (
            <g transform="rotate(-14 25 89)">
              <ellipse cx="25" cy="89" rx="9" ry="10.2" fill="#FFFDF9" stroke="#3E2A22" strokeWidth="2.1" />
              <ellipse cx="25" cy="91.2" rx="3.8" ry="2.9" fill="#F4A5BC" />
              <circle cx="21" cy="86" r="1.6" fill="#F4A5BC" />
              <circle cx="25" cy="84.4" r="1.6" fill="#F4A5BC" />
              <circle cx="29" cy="86" r="1.6" fill="#F4A5BC" />
            </g>
          )}

          {mood === 'thinking' && (
            <g transform="rotate(12 43 88)">
              <ellipse cx="43" cy="88" rx="7.2" ry="8.4" fill="#FFFDF9" stroke="#3E2A22" strokeWidth="2.1" />
              <ellipse cx="43" cy="89.5" rx="2.8" ry="2.2" fill="#F4A5BC" />
            </g>
          )}

          {mood === 'celebrate' && (
            <g>
              <g transform="rotate(-22 22 86)">
                <ellipse cx="22" cy="86" rx="8.2" ry="9.4" fill="#FFFDF9" stroke="#3E2A22" strokeWidth="2.1" />
                <ellipse cx="22" cy="88" rx="3.3" ry="2.5" fill="#F4A5BC" />
                <circle cx="18.6" cy="83.4" r="1.4" fill="#F4A5BC" />
                <circle cx="22" cy="82" r="1.4" fill="#F4A5BC" />
                <circle cx="25.4" cy="83.4" r="1.4" fill="#F4A5BC" />
              </g>
              <g transform="rotate(22 98 86)">
                <ellipse cx="98" cy="86" rx="8.2" ry="9.4" fill="#FFFDF9" stroke="#3E2A22" strokeWidth="2.1" />
                <ellipse cx="98" cy="88" rx="3.3" ry="2.5" fill="#F4A5BC" />
                <circle cx="94.6" cy="83.4" r="1.4" fill="#F4A5BC" />
                <circle cx="98" cy="82" r="1.4" fill="#F4A5BC" />
                <circle cx="101.4" cy="83.4" r="1.4" fill="#F4A5BC" />
              </g>
            </g>
          )}
        </g>

        {/* Crisp Mood Badge Pill Overlay (top-right rim with clean clearance from ears) */}
        {mood === 'thinking' && (
          <g>
            <circle cx="101" cy="20" r="10.2" fill="#8A6BC1" stroke="#FFFFFF" strokeWidth="2.2" />
            <path
              d="M98.4 17.5C98.6 15.9 99.9 15.1 101.4 15.1C102.9 15.1 103.9 16 103.9 17.2C103.9 18.3 103.1 19 102 19.6C101.3 20 101 20.5 101 21.4"
              stroke="#FFFFFF"
              strokeWidth="2"
              strokeLinecap="round"
            />
            <circle cx="101" cy="24.5" r="1.3" fill="#FFFFFF" />
          </g>
        )}

        {mood === 'alert' && (
          <g>
            <circle cx="101" cy="20" r="10.2" fill="#D9822B" stroke="#FFFFFF" strokeWidth="2.2" />
            <path d="M101 15V21" stroke="#FFFFFF" strokeWidth="2.4" strokeLinecap="round" />
            <circle cx="101" cy="24.6" r="1.4" fill="#FFFFFF" />
          </g>
        )}

        {mood === 'error' && (
          <g>
            <circle cx="101" cy="20" r="10.2" fill="#CF4D45" stroke="#FFFFFF" strokeWidth="2.2" />
            <path d="M97.4 16.4L104.6 23.6M104.6 16.4L97.4 23.6" stroke="#FFFFFF" strokeWidth="2.2" strokeLinecap="round" />
          </g>
        )}

        {mood === 'working' && (
          <g>
            <circle cx="101" cy="20" r="10.2" fill="#2A9D7C" stroke="#FFFFFF" strokeWidth="2.2" />
            <circle cx="101" cy="20" r="3.2" stroke="#FFFFFF" strokeWidth="1.9" />
            <path d="M101 14.5V16M101 24V25.5M95.5 20H97M105 20H106.5" stroke="#FFFFFF" strokeWidth="1.8" strokeLinecap="round" />
          </g>
        )}
      </svg>
    </div>
  )
}

interface CatgirlGuideProps {
  mood: CatgirlMood
  title: string
  message: string
  subtext?: string
  action?: React.ReactNode
}

export const CatgirlGuide: React.FC<CatgirlGuideProps> = ({ mood, title, message, subtext, action }) => {
  const meta = MOOD_META[mood] || MOOD_META.welcome
  return (
    <div
      className="m-card p-4 sm:p-5 flex flex-col sm:flex-row items-center sm:items-center gap-4 sm:gap-5 transition-all"
      data-catgirl-mood={mood}
    >
      <div className="flex flex-col items-center gap-2 shrink-0">
        <CatgirlAvatar mood={mood} size={96} />
        <span className={`text-[11px] font-semibold px-3 py-0.5 rounded-full tracking-tight ${meta.pillClass}`}>
          {tr('小喵导游 ·', 'Kitty guide ·')} {meta.badge}
        </span>
      </div>

      <div className="flex-1 min-w-0 w-full">
        <div
          className="relative rounded-2xl p-4 border"
          style={{
            background: 'var(--m-subtle)',
            borderColor: 'var(--m-border)',
          }}
        >
          <span
            aria-hidden="true"
            className="catgirl-speech-tail hidden sm:block absolute -left-[7px] top-7 w-3 h-3 rotate-45 border-l border-b"
            style={{
              background: 'var(--m-subtle)',
              borderColor: 'var(--m-border)',
            }}
          />
          <div className="flex flex-wrap items-center justify-between gap-2 mb-1.5">
            <div className="text-[14px] font-bold tracking-tight" style={{ color: meta.accent }}>
              {title}
            </div>
            {action && <div className="shrink-0">{action}</div>}
          </div>
          <p className="text-[13px] leading-relaxed m-0">{message}</p>
          {subtext && <p className="text-xs m-muted leading-relaxed mt-1.5 mb-0">{subtext}</p>}
        </div>
      </div>
    </div>
  )
}
