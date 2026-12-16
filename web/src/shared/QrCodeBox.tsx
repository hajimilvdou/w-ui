import { tr } from './language.ts'
import React, { useEffect, useState } from 'react'
import QRCode from 'qrcode'
import { Download } from 'lucide-react'
import { downloadBlob } from './format'

interface QrCodeBoxProps {
  value: string
  label?: string
  size?: number
  downloadName?: string
}

/** 在浏览器内生成订阅二维码，展示和下载始终使用同一份结果。 */
export const QrCodeBox: React.FC<QrCodeBoxProps> = ({ value, label, size = 176, downloadName }) => {
  const [result, setResult] = useState<{ value: string; svg: string; downloadFailed?: boolean } | null>(null)
  // --- 切换账号的首次渲染就隐藏旧图，无需等待 effect 清理 ---
  const current = value && result?.value === value ? result : null
  const svgMarkup = current?.svg ?? ''
  const err = !value ? tr('暂无订阅链接', 'No subscription link yet') : current && !svgMarkup ? tr('二维码生成失败，请复制订阅链接', 'Could not generate a QR code. Copy the subscription link instead.') : ''

  useEffect(() => {
    let cancelled = false
    setResult(null)
    if (!value) return
    async function generate() {
      try {
        const svg = await QRCode.toString(value, {
          type: 'svg',
          margin: 2,
          errorCorrectionLevel: 'M',
          color: { dark: '#2D231E', light: '#FFFFFF' },
        })
        if (!cancelled) setResult({ value, svg })
      } catch {
        if (!cancelled) setResult({ value, svg: '' })
      }
    }
    void generate()
    return () => {
      cancelled = true
    }
  }, [value])

  const downloadSvg = () => {
    if (!svgMarkup) return
    const filename = `${downloadName || 'w-ui-subscription-qr'}.svg`
    const ok = downloadBlob(svgMarkup, filename, 'image/svg+xml;charset=utf-8')
    setResult({ value, svg: svgMarkup, downloadFailed: !ok })
  }

  return (
    <div className="inline-flex flex-col items-center gap-2" data-qr-box="true">
      <div
        className="rounded-2xl bg-white p-2.5 border shadow-sm flex items-center justify-center"
        style={{ width: size + 20, height: size + 20, borderColor: 'var(--m-border)' }}
        aria-label={label ? tr('订阅二维码 - {0}', 'Subscription QR code - {0}', label) : tr('订阅二维码', 'Subscription QR code')}
      >
        {err ? (
          <div className="text-[11px] text-red-500 text-center px-2">{err}</div>
        ) : svgMarkup ? (
          <div
            className="w-full h-full [&>svg]:w-full [&>svg]:h-full"
            dangerouslySetInnerHTML={{ __html: svgMarkup }}
          />
        ) : (
          <div className="text-[11px] m-muted">{tr('生成中...', 'Generating…')}</div>
        )}
      </div>
      {label && <div className="text-[11px] font-medium m-muted text-center">{label}</div>}
      {svgMarkup && (
        <button
          type="button"
          onClick={downloadSvg}
          className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-subtle text-[11px] m-muted hover:opacity-80"
        >
          <Download className="w-3 h-3" />
          {tr('保存本地二维码', 'Save QR code')}
        </button>
      )}
      {current?.downloadFailed && <div role="alert" className="text-xs text-red-500">{tr('下载失败，请重试', 'Download failed. Try again.')}</div>}
    </div>
  )
}
