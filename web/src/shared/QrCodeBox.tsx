import React, { useEffect, useState } from 'react'
import QRCode from 'qrcode'
import { Download } from 'lucide-react'

interface QrCodeBoxProps {
  value: string
  label?: string
  size?: number
  downloadName?: string
}

// Pure offline SVG QR generator (zero external API requests, zero subscription token leakage).
export const QrCodeBox: React.FC<QrCodeBoxProps> = ({ value, label, size = 176, downloadName }) => {
  const [svgMarkup, setSvgMarkup] = useState<string>('')
  const [err, setErr] = useState<string>('')

  useEffect(() => {
    let cancelled = false
    if (!value) {
      setSvgMarkup('')
      return
    }
    QRCode.toString(value, {
      type: 'svg',
      margin: 2,
      errorCorrectionLevel: 'M',
      color: {
        dark: '#2D231E',
        light: '#FFFFFF',
      },
    })
      .then((svg) => {
        if (!cancelled) {
          setSvgMarkup(svg)
          setErr('')
        }
      })
      .catch((e) => {
        if (!cancelled) {
          setErr(String(e?.message || '二维码生成失败'))
        }
      })
    return () => {
      cancelled = true
    }
  }, [value])

  const downloadSvg = () => {
    if (!svgMarkup) return
    const blob = new Blob([svgMarkup], { type: 'image/svg+xml;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${downloadName || 'w-ui-subscription-qr'}.svg`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
  }

  return (
    <div className="inline-flex flex-col items-center gap-2" data-qr-box="true">
      <div
        className="rounded-2xl bg-white p-2.5 border shadow-sm flex items-center justify-center"
        style={{ width: size + 20, height: size + 20, borderColor: 'var(--m-border)' }}
        aria-label={label ? `订阅二维码 - ${label}` : '订阅二维码'}
      >
        {err ? (
          <div className="text-[11px] text-red-500 text-center px-2">{err}</div>
        ) : svgMarkup ? (
          <div
            className="w-full h-full [&>svg]:w-full [&>svg]:h-full"
            dangerouslySetInnerHTML={{ __html: svgMarkup }}
          />
        ) : (
          <div className="text-[11px] m-muted">生成中...</div>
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
          保存本地二维码
        </button>
      )}
    </div>
  )
}
