import React, { useRef, useState } from 'react'
import { Check, CheckCircle2, Monitor, Moon, Palette, RotateCcw, Sun, Trash2, Upload } from 'lucide-react'
import { apiFetch, formatBytes } from '@shared/format'
import { normalizeSkinID, SKINS, SkinID } from '@shared/themes'
import { useConfirm } from '@shared/ConfirmDialog'
import { ProbeSkinModel, ToastFn } from '../../types'

interface SkinsPanelProps {
  settings: Record<string, string>
  setVal: (k: string, v: string) => void
  skins: ProbeSkinModel[]
  activeSkinId: string
  setActiveSkinId: (id: string) => void
  activePanelSkin: SkinID
  activePanelNight: boolean
  onApplyPanelSkin?: (id: SkinID, night?: boolean) => void
  loadAll: () => Promise<void>
  notify: ToastFn
}

export const SkinsPanel: React.FC<SkinsPanelProps> = ({
  settings,
  setVal,
  skins,
  activeSkinId,
  setActiveSkinId,
  activePanelSkin,
  activePanelNight,
  onApplyPanelSkin,
  loadAll,
  notify,
}) => {
  const confirm = useConfirm()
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
      await apiFetch('./api/probe-skins/upload', { method: 'POST', body: fd })
      notify('自定义探针皮肤已上传，点击「立即启用」即可生效')
      setSkinName('')
      if (fileRef.current) fileRef.current.value = ''
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setUploadingSkin(false)
    }
  }

  const activateSkin = async (id: string) => {
    try {
      await apiFetch(`./api/probe-skins/${id}/activate`, { method: 'POST' })
      notify('已热切换公共探针皮肤，访问 / 立即生效')
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const resetDefaultSkin = async () => {
    const ok = await confirm({
      title: '恢复内置默认探针皮肤',
      message: '确认停用当前自定义皮肤包并恢复内置默认探针皮肤？',
      confirmLabel: '确认恢复',
    })
    if (!ok) return
    try {
      await apiFetch('./api/probe-skins/reset-default', { method: 'POST' })
      notify('已一键恢复默认内置探针皮肤')
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  const deleteSkin = async (id: string) => {
    const ok = await confirm({
      title: '永久删除自定义皮肤包',
      message: '确认永久删除该自定义皮肤包？此操作不可撤销。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    try {
      await apiFetch(`./api/probe-skins/${id}`, { method: 'DELETE' })
      notify('皮肤包已删除')
      loadAll()
    } catch (err: any) {
      notify(err.message, 'err')
    }
  }

  return (
    <div className="space-y-5 text-[13px] w-full min-h-[540px]" data-settings-panel="skins">
      {/* Built-In 8-Skin Preset Studio */}
      <div className="m-card p-6 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <Palette className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              <span>内置护眼皮肤预设（8 套 · 含 7 款深度定制材质样板）</span>
            </div>
            <div className="text-xs m-muted mt-0.5">
              一键设定公共探针 <code>/</code> 与管理面板的默认皮肤和日夜模式；保存公共探针皮肤后通过 WebSocket 实时广播至所有在线访客。
            </div>
            {settings.probe_enabled !== 'true' && (
              <div className="mt-2 inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg text-[11px] font-medium m-subtle border m-border">
                当前处于「纯代理模式（探针已关闭）」：下方管理面板皮肤立即生效，公共探针皮肤将在「探针设置」开启探针后生效。
              </div>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={async () => {
                const next = settings.probe_builtin_night === 'false' ? 'true' : 'false'
                setVal('probe_builtin_night', next)
                try {
                  await apiFetch('./api/settings', {
                    method: 'PUT',
                    body: JSON.stringify({ probe_builtin_night: next }),
                  })
                  notify(`公共探针默认已切为${next === 'true' ? '夜间深色' : '日间浅色'}`)
                } catch (err: any) {
                  notify(err.message, 'err')
                }
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle font-medium cursor-pointer border m-border"
            >
              {settings.probe_builtin_night !== 'false' ? <Moon className="w-3.5 h-3.5" /> : <Sun className="w-3.5 h-3.5" />}
              <span>探针默认：{settings.probe_builtin_night !== 'false' ? '夜间' : '日间'}</span>
            </button>
            <button
              type="button"
              onClick={async () => {
                const nextNight = !activePanelNight
                setVal('panel_builtin_night', nextNight ? 'true' : 'false')
                onApplyPanelSkin?.(activePanelSkin, nextNight)
                try {
                  await apiFetch('./api/settings', {
                    method: 'PUT',
                    body: JSON.stringify({ panel_builtin_night: nextNight ? 'true' : 'false' }),
                  })
                  notify(`管理面板默认已切为${nextNight ? '夜间深色' : '日间浅色'}`)
                } catch (err: any) {
                  notify(err.message, 'err')
                }
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle font-medium cursor-pointer border m-border"
            >
              {activePanelNight ? <Moon className="w-3.5 h-3.5" /> : <Sun className="w-3.5 h-3.5" />}
              <span>面板默认：{activePanelNight ? '夜间' : '日间'}</span>
            </button>
          </div>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
          {SKINS.map((sk) => {
            const probeSel = !activeSkinId && normalizeSkinID(settings.probe_builtin_theme) === sk.id
            const panelSel = normalizeSkinID(settings.panel_builtin_theme || activePanelSkin) === sk.id
            const pal = activePanelNight ? sk.nightSwatches : sk.daySwatches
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
                          title: '切换内置探针皮肤',
                          message: `当前已启用自定义皮肤包，切换到内置皮肤「${sk.name}」将停用该自定义皮肤包，是否继续？`,
                          confirmLabel: '确认切换',
                        })
                        if (!ok) return
                      }
                      setVal('probe_builtin_theme', sk.id)
                      try {
                        if (activeSkinId) {
                          await apiFetch('./api/probe-skins/reset-default', { method: 'POST' })
                          setActiveSkinId('')
                        }
                        await apiFetch('./api/settings', {
                          method: 'PUT',
                          body: JSON.stringify({ probe_builtin_theme: sk.id }),
                        })
                        notify(`公共探针默认皮肤已热切换为「${sk.name}」`)
                      } catch (err: any) {
                        notify(err.message, 'err')
                      }
                    }}
                    className={`flex-1 px-2.5 py-1.5 rounded-xl text-[11px] font-medium inline-flex items-center justify-center gap-1 cursor-pointer ${
                      probeSel ? 'm-cocoa' : 'm-subtle hover:opacity-85 border m-border'
                    }`}
                  >
                    {probeSel ? <Check className="w-3 h-3" /> : <Monitor className="w-3 h-3" />}
                    <span>{probeSel ? '探针当前' : '应用探针'}</span>
                  </button>

                  <button
                    type="button"
                    data-apply-panel-skin={sk.id}
                    onClick={async () => {
                      setVal('panel_builtin_theme', sk.id)
                      onApplyPanelSkin?.(sk.id)
                      try {
                        await apiFetch('./api/settings', {
                          method: 'PUT',
                          body: JSON.stringify({ panel_builtin_theme: sk.id }),
                        })
                        notify(`面板默认皮肤已设为「${sk.name}」并实时生效`)
                      } catch (err: any) {
                        notify(err.message, 'err')
                      }
                    }}
                    className={`flex-1 px-2.5 py-1.5 rounded-xl text-[11px] font-medium inline-flex items-center justify-center gap-1 cursor-pointer ${
                      panelSel ? 'm-teal-pill font-semibold' : 'm-subtle hover:opacity-85 border m-border'
                    }`}
                  >
                    {panelSel ? <Check className="w-3 h-3" /> : <Palette className="w-3 h-3" />}
                    <span>{panelSel ? '面板当前' : '应用面板'}</span>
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
            <div className="text-sm font-semibold">自定义探针皮肤包 (.zip 主题 / .css 样式覆盖)</div>
            <div className="text-[11px] m-muted mt-0.5">
              上传静态前端皮肤包（≤10MB，含 index.html）或自定义 CSS 文件即可热替换公共探针 <code>/</code>，安全隔离后台 Cookie 且支持一键恢复默认。
            </div>
          </div>
          <button
            type="button"
            onClick={resetDefaultSkin}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-subtle font-medium hover:opacity-80 cursor-pointer"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            恢复内置默认皮肤
          </button>
        </div>

        <div className="flex flex-wrap items-center gap-2.5 p-4 rounded-2xl m-subtle">
          <input
            className="m-input w-56"
            style={{ background: 'var(--m-card)' }}
            placeholder="皮肤名称 (可选)"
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
            {uploadingSkin ? '校验上传中...' : '上传 .zip / .css 皮肤'}
          </label>
          <span className="text-[11px] m-muted">
            当前激活:{' '}
            {activeSkinId
              ? skins.find((s) => s.ID === activeSkinId)?.Name || activeSkinId
              : `内置皮肤 · ${SKINS.find((s) => s.id === normalizeSkinID(settings.probe_builtin_theme))?.name || '经典默认'}`}
          </span>
        </div>

        {skins.length > 0 && (
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
            {skins.map((sk) => {
              const isAct = sk.ID === activeSkinId || sk.Active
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
                        当前生效中
                      </span>
                    ) : (
                      <button
                        type="button"
                        onClick={() => activateSkin(sk.ID)}
                        className="px-3 py-1 rounded-lg m-cocoa text-[11px] font-medium cursor-pointer"
                      >
                        立即启用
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
    </div>
  )
}
