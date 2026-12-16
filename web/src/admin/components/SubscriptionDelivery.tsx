import { tr } from '../../shared/language.ts'
import { canExport, SubscriptionAvailability, usePlanImpact } from '@shared/SubscriptionAvailability'
import { useState } from 'react'
import { Copy } from 'lucide-react'
import { QrCodeBox } from '@shared/QrCodeBox'
import { subscriptionLinks, type ClientLinkKind } from '@shared/subscriptionLinks'
import { useCopyWithToast } from '@shared/useScopedCopy'
import type { ToastFn } from '../types'

type Format = ClientLinkKind | 'shadowrocket'

const formats: Record<Format, string> = {
  auto: tr('通用', 'Universal'),
  clash: 'Clash',
  surge: 'Surge',
  singbox: 'sing-box',
  base64: 'Base64',
  shadowrocket: tr('小火箭', 'Shadowrocket'),
}

/** 新建用户和日常管理共用同一份交付内容，切换格式时同步更新二维码与复制地址。 */
export function SubscriptionDelivery({ userID, username, url, transportAllowed, notify }: {
  userID: number
  username: string
  url: string
  transportAllowed: boolean
  notify: ToastFn
}) {
  const [format, setFormat] = useState<Format>('auto')
  const impact = usePlanImpact(userID)
  const availability = transportAllowed && !impact?.data?.unavailable ? impact?.data?.availability : undefined
  const links = subscriptionLinks(url, `W-UI-${username}`)
  // --- 小火箭识别专用扫码内容，手动添加仍用 Base64 的原始订阅地址 ---
  const address = links.plain[format === 'shadowrocket' ? 'base64' : format]
  const copy = useCopyWithToast(address, notify)
  const qr = format === 'shadowrocket' ? links.qr.base64 : address
  return (
    <section aria-label={tr('订阅链接和二维码', 'Subscription links and QR codes')} className="space-y-4">
      {!transportAllowed && (
        <p role="status" className="m-amber-pill text-[13px] rounded-xl p-3">
          {tr('当前地址无法更新订阅。请在「系统设置」中检查全站订阅开关和 HTTPS 要求。', 'This address cannot update subscriptions. Check the site-wide subscription switch and HTTPS requirements in Settings.')}
        </p>
      )}
      {transportAllowed && !impact?.data?.unavailable && <SubscriptionAvailability data={availability} error={impact?.error} />}
      <div className="flex flex-wrap gap-1.5" role="group" aria-label={tr('选择客户端', 'Choose a client')}>
        {(Object.keys(formats) as Format[]).map(key => (
          <button
            key={key}
            disabled={!canExport(availability, key)}
            type="button"
            aria-pressed={format === key}
            onClick={() => setFormat(key)}
            className={`rounded-xl px-3 py-2 text-[13px] font-medium cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed ${format === key ? 'm-cocoa' : 'm-subtle hover:opacity-80'}`}
          >
            {formats[key]}
          </button>
        ))}
      </div>
      {canExport(availability, format) && <div className="grid grid-cols-1 sm:grid-cols-[auto_minmax(0,1fr)] items-center gap-4 sm:gap-6">
        <QrCodeBox
          value={qr}
          size={192}
          label={tr('{0} · 浏览器本地生成', '{0} · Generated in your browser', formats[format])}
          downloadName={`w-ui-${username}-${format}`}
        />
        <div className="min-w-0 space-y-3">
          <div>
            <h3 className="text-base font-semibold">{tr('{0} 订阅链接', '{0} subscription link', formats[format])}</h3>
            <p className="text-[13px] m-muted mt-1 leading-relaxed">
              {format === 'auto' ? tr('用客户端扫码，或把链接粘贴到「添加订阅」。不确定选哪个时先用通用。', 'Scan with your client or paste the link into “Add subscription”. Choose Universal if unsure.')
                : format === 'shadowrocket' ? tr('用小火箭扫码导入。手动添加时，复制下方的 Base64 订阅链接。', 'Scan with Shadowrocket. To add manually, copy the Base64 subscription link below.')
                : tr('用对应的客户端扫码，也可以复制链接后手动添加订阅。', 'Scan with the matching client or copy the link to add the subscription manually.')}
            </p>
          </div>
          <div className="rounded-xl m-subtle px-3 py-3 font-mono text-[13px] leading-relaxed break-all select-all">
            {address}
          </div>
          <button type="button" onClick={() => copy(address, tr('已复制{0}订阅链接', 'Copied {0} subscription link', formats[format]))} className="inline-flex items-center justify-center gap-2 w-full py-2.5 rounded-xl m-cocoa text-sm font-semibold cursor-pointer">
            <Copy size={16} />{tr('复制订阅链接', 'Copy subscription link')}
          </button>
          <p className="text-xs m-muted">{tr('链接和二维码仅发给本人，拿到它们的人也能使用这份订阅。', 'Only share the link and QR code with the intended user. Anyone who has them can use this subscription.')}</p>
        </div>
      </div>}
    </section>
  )
}
