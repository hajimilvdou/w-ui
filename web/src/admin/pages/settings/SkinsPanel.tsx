import { tr } from '../../../shared/language.ts'
import React, { useRef, useState } from 'react'
import { Check, CheckCircle2, Monitor, Moon, Palette, RotateCcw, Sun, Trash2, Upload } from 'lucide-react'
import { formatBytes } from '@shared/format'
import { normalizeSkinID, SKINS, SkinID } from '@shared/themes'
import { useConfirm } from '@shared/ConfirmDialog'
import { ProbeSkinModel, ToastFn } from '../../types'
import type { SkinChange } from './skinChanges'

interface SkinsPanelProps {
  settings: Record<string, string>
  changeSkin: (change: SkinChange) => Promise<boolean>
  skins: ProbeSkinModel[]
  activeSkinId: string
  busy: boolean
  activePanelSkin: SkinID
  activePanelNight: boolean
  onApplyPanelSkin?: (id: SkinID, night?: boolean) => void
  notify: ToastFn
}

export const SkinsPanel: React.FC<SkinsPanelProps> = ({
  settings,
  changeSkin,
  skins,
  activeSkinId,
  busy,
  activePanelSkin,
  activePanelNight,
  onApplyPanelSkin,
  notify,
}) => {
  const confirm = useConfirm()
  const panelNight = settings.panel_builtin_night === undefined ? activePanelNight : settings.panel_builtin_night === 'true'
  const [skinName, setSkinName] = useState('')
  const [uploadingSkin, setUploadingSkin] = useState(false)
  const fileRef = useRef<HTMLInputElement | null>(null)

  const uploadSkin = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    setUploadingSkin(true)
    const fd = new FormData()
    fd.append('file', file)
    if (skinName.trim()) fd.append('name', skinName.trim())
    try {
      if (await changeSkin({ kind: 'upload', body: fd })) {
        notify(tr('自定义探针皮肤已上传，点击「立即启用」即可生效', 'Custom status page theme uploaded. Click “Activate now” to apply it.'))
        setSkinName('')
      }
    } finally {
      if (fileRef.current) fileRef.current.value = ''
      setUploadingSkin(false)
    }
  }

  const activateSkin = async (id: string) => {
    if (await changeSkin({ kind: 'activate', id })) notify(tr('已热切换公共探针皮肤，访问 / 立即生效', 'Status page theme updated. Visit / to see it.'))
  }

  const useBuiltin = (theme: SkinID) => changeSkin({ kind: 'builtin', theme, expected: activeSkinId })

  const resetDefaultSkin = async () => {
    const ok = await confirm({
      title: tr('恢复内置默认探针皮肤', 'Restore built-in status page theme'),
      message: tr('确认停用当前自定义皮肤包并恢复内置默认探针皮肤？', 'Disable the custom theme and restore the default status page theme?'),
      confirmLabel: tr('确认恢复', 'Restore'),
    })
    if (ok && await useBuiltin(normalizeSkinID(settings.probe_builtin_theme))) notify(tr('已恢复内置探针皮肤', 'Built-in status page theme restored'))
  }

  const deleteSkin = async (id: string) => {
    const ok = await confirm({
      title: tr('永久删除自定义皮肤包', 'Permanently delete custom theme'),
      message: tr('确认永久删除该自定义皮肤包？此操作不可撤销。', 'Permanently delete this custom theme? This cannot be undone.'),
      confirmLabel: tr('确认删除', 'Delete'),
      danger: true,
    })
    if (ok && await changeSkin({ kind: 'delete', id })) notify(tr('皮肤包已删除', 'Theme deleted'))
  }

  return (
    <fieldset disabled={busy} aria-busy={busy} className="min-w-0 space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="skins">
      {/* Built-In 8-Skin Preset Studio */}
      <div className="m-card p-6 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <Palette className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              <span>{tr('内置护眼皮肤预设（8 套 · 含 7 款深度定制材质样板）', '8 built-in themes, including 7 custom designs')}</span>
            </div>
            <div className="text-xs m-muted mt-0.5">
              {tr('一键设定公共探针', 'Choose the default theme and color mode for the public status page')} <code>/</code> {tr('与管理面板的默认皮肤和日夜模式；保存公共探针皮肤后通过 WebSocket 实时广播至所有在线访客。', 'and the admin panel. Saved status page themes are sent to all online visitors in real time via WebSocket.')}
            </div>
            {settings.probe_enabled !== 'true' && (
              <div className="mt-2 inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg text-[11px] font-medium m-subtle border m-border">
                {tr('当前处于「纯代理模式（探针已关闭）」：下方管理面板皮肤立即生效，公共探针皮肤将在「探针设置」开启探针后生效。', 'Proxy-only mode is on. Admin themes apply immediately. Status page themes take effect when you enable the public page in its settings.')}
              </div>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={async () => {
                const next = settings.probe_builtin_night === 'false' ? 'true' : 'false'
                if (await changeSkin({ kind: 'settings', fields: { probe_builtin_night: next } })) {
                  notify(tr('公共探针默认已切为{0}', 'Default status page mode changed to {0}', next === 'true' ? tr('夜间深色', 'Dark') : tr('日间浅色', 'Light')))
                }
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle font-medium cursor-pointer border m-border"
            >
              {settings.probe_builtin_night !== 'false' ? <Moon className="w-3.5 h-3.5" /> : <Sun className="w-3.5 h-3.5" />}
              <span>{tr('探针默认：', 'Status page default')} {settings.probe_builtin_night !== 'false' ? tr('夜间', 'Dark') : tr('日间', 'Light')}</span>
            </button>
            <button
              type="button"
              onClick={async () => {
                const nextNight = !panelNight
                if (await changeSkin({ kind: 'settings', fields: { panel_builtin_night: String(nextNight) } })) {
                  onApplyPanelSkin?.(activePanelSkin, nextNight)
                  notify(tr('管理面板默认已切为{0}', 'Default admin panel mode changed to {0}', nextNight ? tr('夜间深色', 'Dark') : tr('日间浅色', 'Light')))
                }
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle font-medium cursor-pointer border m-border"
            >
              {panelNight ? <Moon className="w-3.5 h-3.5" /> : <Sun className="w-3.5 h-3.5" />}
              <span>{tr('面板默认：', 'Admin panel default')} {panelNight ? tr('夜间', 'Dark') : tr('日间', 'Light')}</span>
            </button>
          </div>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
          {SKINS.map((sk) => {
            const probeSel = !activeSkinId && normalizeSkinID(settings.probe_builtin_theme) === sk.id
            const panelSel = normalizeSkinID(settings.panel_builtin_theme || activePanelSkin) === sk.id
            const pal = panelNight ? sk.nightSwatches : sk.daySwatches
            return (
              <div
                key={sk.id}
                data-settings-skin-card={sk.id}
                className="p-3.5 rounded-2xl border flex flex-col justify-between gap-3 transition"
                style={{
                  background: probeSel || panelSel ? 'var(--m-subtle)' : 'transparent',
                  borderColor: probeSel || panelSel ? 'var(--m-cocoa)' : 'var(--m-border)',
                }}
              >
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-1">
                      {pal.map((c, idx) => (
                        <span
                          key={idx}
                          className="w-3.5 h-3.5 rounded-full border border-black/15"
                          style={{ background: c }}
                        />
                      ))}
                    </div>
                    <span className="text-[10px] font-mono px-1.5 py-0.5 rounded m-subtle m-muted">
                      {sk.feel}
                    </span>
                  </div>
                  <div className="font-bold text-xs">{sk.name}</div>
                  <div className="text-[11px] m-muted leading-relaxed">{sk.tagline}</div>
                </div>

                <div className="flex flex-wrap items-center gap-1.5 pt-1">
                  <button
                    type="button"
                    data-apply-probe-skin={sk.id}
                    onClick={async () => {
                      if (activeSkinId) {
                        const ok = await confirm({
                          title: tr('切换内置探针皮肤', 'Switch to a built-in status page theme'),
                          message: tr('当前已启用自定义皮肤包，切换到内置皮肤「{0}」将停用该自定义皮肤包，是否继续？', 'Switching to “{0}” will disable the active custom theme. Continue?', sk.name),
                          confirmLabel: tr('确认切换', 'Switch theme'),
                        })
                        if (!ok) return
                      }
                      if (await useBuiltin(sk.id)) notify(tr('公共探针默认皮肤已热切换为「{0}」', 'Default status page theme changed to “{0}”', sk.name))
                    }}
                    className={`flex-1 px-2.5 py-1.5 rounded-xl text-[11px] font-medium inline-flex items-center justify-center gap-1 cursor-pointer ${
                      probeSel ? 'm-cocoa' : 'm-subtle hover:opacity-85 border m-border'
                    }`}
                  >
                    {probeSel ? <Check className="w-3 h-3" /> : <Monitor className="w-3 h-3" />}
                    <span>{probeSel ? tr('探针当前', 'Active on status page') : tr('应用探针', 'Apply to status page')}</span>
                  </button>

                  <button
                    type="button"
                    data-apply-panel-skin={sk.id}
                    onClick={async () => {
                      if (await changeSkin({ kind: 'settings', fields: { panel_builtin_theme: sk.id } })) {
                        onApplyPanelSkin?.(sk.id)
                        notify(tr('面板默认皮肤已设为「{0}」并实时生效', '“{0}” is now the default admin panel theme', sk.name))
                      }
                    }}
                    className={`flex-1 px-2.5 py-1.5 rounded-xl text-[11px] font-medium inline-flex items-center justify-center gap-1 cursor-pointer ${
                      panelSel ? 'm-teal-pill font-semibold' : 'm-subtle hover:opacity-85 border m-border'
                    }`}
                  >
                    {panelSel ? <Check className="w-3 h-3" /> : <Palette className="w-3 h-3" />}
                    <span>{panelSel ? tr('面板当前', 'Active on admin panel') : tr('应用面板', 'Apply to admin panel')}</span>
                  </button>
                </div>
              </div>
            )
          })}
        </div>
      </div>

      {/* User-Uploaded Custom Probe Skins (.zip / .css) */}
      <div className="m-card p-6 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div className="text-sm font-semibold">{tr('自定义探针皮肤包 (.zip 主题 / .css 样式覆盖)', 'Custom status page theme (.zip package or .css overrides)')}</div>
            <div className="text-[11px] m-muted mt-0.5">
              {tr('上传静态前端皮肤包（≤10MB，含 index.html）或自定义 CSS 文件即可热替换公共探针', 'Upload a static theme (up to 10 MB, including index.html) or a custom CSS file to update the public status page')} <code>/</code>{tr('，安全隔离后台 Cookie 且支持一键恢复默认。', '. Admin cookies stay isolated, and you can restore the default at any time.')}
            </div>
          </div>
          <button
            type="button"
            onClick={resetDefaultSkin}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-subtle font-medium hover:opacity-80 cursor-pointer"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            {tr('恢复内置默认皮肤', 'Restore built-in theme')}
          </button>
        </div>

        <div className="flex flex-wrap items-center gap-2.5 p-4 rounded-2xl m-subtle">
          <input
            className="m-input w-56"
            style={{ background: 'var(--m-card)' }}
            placeholder={tr('皮肤名称 (可选)', 'Theme name (optional)')}
            value={skinName}
            onChange={(e) => setSkinName(e.target.value)}
          />
          <input
            ref={fileRef}
            type="file"
            accept=".zip,.css"
            disabled={uploadingSkin}
            onChange={uploadSkin}
            className="hidden"
            id="wui-skin-upload"
          />
          <label
            htmlFor="wui-skin-upload"
            className={`inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa font-medium ${
              uploadingSkin ? 'opacity-60 pointer-events-none' : 'cursor-pointer'
            }`}
          >
            <Upload className="w-3.5 h-3.5" />
            {uploadingSkin ? tr('校验上传中...', 'Validating upload…') : tr('上传 .zip / .css 皮肤', 'Upload .zip or .css theme')}
          </label>
          <span className="text-[11px] m-muted">
            {tr('当前激活:', 'Active theme')}{' '}
            {activeSkinId
              ? skins.find((s) => s.ID === activeSkinId)?.Name || activeSkinId
              : tr('内置皮肤 · {0}', 'Built-in theme · {0}', SKINS.find((s) => s.id === normalizeSkinID(settings.probe_builtin_theme))?.name || tr('经典默认', 'Classic'))}
          </span>
        </div>

        {skins.length > 0 && (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
            {skins.map((sk) => {
              const isAct = sk.ID === activeSkinId
              return (
                <div
                  key={sk.ID}
                  className={`p-4 rounded-2xl border flex flex-col justify-between gap-3 ${
                    isAct ? 'border-[var(--m-teal)] m-teal-pill' : 'm-border m-subtle'
                  }`}
                >
                  <div>
                    <div className="flex items-center justify-between">
                      <span className="font-semibold truncate">{sk.Name}</span>
                      <span className="px-2 py-0.5 rounded text-[10px] font-mono bg-black/10 uppercase">
                        {sk.Kind}
                      </span>
                    </div>
                    <div className="text-[11px] opacity-75 mt-1 font-mono">{formatBytes(sk.SizeBytes)}</div>
                  </div>
                  <div className="flex items-center justify-between">
                    {isAct ? (
                      <span className="inline-flex items-center gap-1 text-[11px] font-semibold">
                        <CheckCircle2 className="w-3.5 h-3.5" />
                        {tr('当前生效中', 'Active')}
                      </span>
                    ) : (
                      <button
                        type="button"
                        onClick={() => activateSkin(sk.ID)}
                        className="px-3 py-1 rounded-lg m-cocoa text-[11px] font-medium cursor-pointer"
                      >
                        {tr('立即启用', 'Activate now')}
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => deleteSkin(sk.ID)}
                      className="p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </div>
    </fieldset>
  )
}
