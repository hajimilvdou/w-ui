import React, { useRef, useState } from 'react'
import { AlertTriangle, CheckCircle2, Database, Download, Loader2, Upload } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { BackupRestoreResponse, ToastFn } from '@shared/apiTypes'
import { useConfirm } from '@shared/ConfirmDialog'
import { clearSwrCache } from '@shared/swrCache'

export const BackupRestorePanel: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const fileRef = useRef<HTMLInputElement | null>(null)
  const [selectedFile, setSelectedFile] = useState<File | null>(null)
  const [restoring, setRestoring] = useState(false)
  const [restoreResult, setRestoreResult] = useState<BackupRestoreResponse | null>(null)

  const handleRestore = async () => {
    if (!selectedFile) {
      notify('请先选择需要恢复的 .db 备份文件', 'err')
      return
    }
    const ok = await confirm({
      title: '确认上传并在线原子恢复数据库？',
      message: `即将使用「${selectedFile.name}」覆盖当前主控 SQLite 数据库。\n恢复前系统会自动校验文件头、PRAGMA integrity_check 及核心业务表，并自动在服务器 backups/ 目录保存一份恢复前快照以防万一。`,
      confirmLabel: '确认立即恢复',
      danger: true,
    })
    if (!ok) return

    setRestoring(true)
    setRestoreResult(null)
    try {
      const fd = new FormData()
      fd.append('file', selectedFile)
      const res = await apiFetch<BackupRestoreResponse>('./api/backup/restore', {
        method: 'POST',
        body: fd,
      })
      clearSwrCache()
      setRestoreResult(res)
      setSelectedFile(null)
      if (fileRef.current) fileRef.current.value = ''
      const rawPath = res.admin_path?.trim().replace(/\/+$/, '') || ''
      const restored = new URL(window.location.origin)
      if (rawPath.startsWith('/') && !rawPath.startsWith('//') && !/[\s\\?#]/.test(rawPath)) {
        restored.pathname = rawPath + '/'
      }
      const nextURL = restored.pathname !== '/' && !restored.pathname.startsWith('//')
        ? restored.href
        : null

      notify('数据库恢复成功，请在恢复后的管理入口重新登录')
      window.setTimeout(() => {
        if (nextURL) {
          window.location.replace(nextURL)
        } else {
          window.location.reload()
        }
      }, 1500)
    } catch (err: any) {
      notify(err.message || '数据库恢复失败', 'err')
    } finally {
      setRestoring(false)
    }
  }

  return (
    <div className="grid grid-cols-1 lg:grid-cols-12 gap-5 text-[13px] w-full min-h-[540px] items-start" data-settings-panel="backup">
      <div className="lg:col-span-8 space-y-5">
        {/* Online WAL Hot Backup */}
        <div className="m-card p-6 space-y-5">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <Database className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
              <span>SQLite WAL 在线热备份</span>
            </div>
            <div className="text-xs m-muted mt-1 leading-relaxed">
              使用 SQLite 原生 <code>VACUUM INTO</code> 在线生成一致性数据库快照，备份期间完全不影响代理连接、证书续签与流量记账。
            </div>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div className="p-4 rounded-2xl m-subtle">
              <div className="text-xs m-muted">包含完整业务数据</div>
              <div className="font-semibold mt-1">节点 / 用户 / 套餐 / 链式</div>
            </div>
            <div className="p-4 rounded-2xl m-subtle">
              <div className="text-xs m-muted">包含证书与 DNS 凭证</div>
              <div className="font-semibold mt-1">SSL 证书池 / DNS API</div>
            </div>
            <div className="p-4 rounded-2xl m-subtle">
              <div className="text-xs m-muted">迁移方式</div>
              <div className="font-semibold mt-1">单文件备份与一键恢复</div>
            </div>
          </div>
          <div>
            <a
              href="./api/backup/download"
              download
              data-backup-download="true"
              className="inline-flex items-center gap-2 px-5 py-2.5 rounded-xl m-cocoa font-medium"
            >
              <Download className="w-4 h-4" />
              立即下载完整 SQLite 备份 (.db)
            </a>
          </div>
        </div>

        {/* U2: One-click Upload & Live Atomic Restore */}
        <div className="m-card p-6 space-y-4" data-backup-restore-card="true">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <Upload className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              <span>一键上传备份并在线原子恢复</span>
            </div>
            <div className="text-xs m-muted mt-1 leading-relaxed">
              支持直接上传此前导出的 <code>w-ui-*.db</code> 备份文件：后端将自动校验 SQLite 魔数、执行 <code>PRAGMA integrity_check</code> 并验证核心业务表，先在本地保留一份恢复前快照，再原地原子替换并热重载内存配置与节点。
            </div>
          </div>

          <div className="p-4 rounded-2xl m-subtle border m-border flex items-start gap-2.5 text-xs">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-500" />
            <div className="leading-relaxed m-muted">
              恢复会替换当前数据库，浏览器需重新登录，Agent 会重新认证后获取配置。
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <input
              ref={fileRef}
              id="wui-backup-restore-upload"
              type="file"
              accept=".db,.sqlite,.sqlite3"
              data-backup-restore-input="true"
              onChange={(e) => setSelectedFile(e.target.files?.[0] || null)}
              className="hidden"
            />
            <label
              htmlFor="wui-backup-restore-upload"
              className="inline-flex items-center gap-1.5 px-4 py-2.5 rounded-xl m-subtle border m-border text-xs font-medium cursor-pointer hover:opacity-85"
            >
              <Database className="w-3.5 h-3.5" />
              <span>{selectedFile ? `已选择：${selectedFile.name}` : '选择 .db 备份文件'}</span>
            </label>
            <button
              type="button"
              data-backup-restore-btn="true"
              disabled={!selectedFile || restoring}
              onClick={handleRestore}
              className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl skin-btn-rose font-semibold cursor-pointer disabled:opacity-45"
            >
              {restoring ? <Loader2 className="w-4 h-4 animate-spin" /> : <Upload className="w-4 h-4" />}
              {restoring ? '校验并恢复中...' : '上传并原地恢复'}
            </button>
          </div>

          {restoreResult?.ok && (
            <div
              data-backup-restore-success="true"
              className="p-3.5 rounded-xl border flex items-center gap-2.5 text-xs"
              style={{ borderColor: 'var(--m-teal)' }}
            >
              <CheckCircle2 className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
              <div>
                <div className="font-semibold">数据库已成功热恢复</div>
                {restoreResult.pre_restore_backup && (
                  <div className="m-muted font-mono mt-0.5">
                    恢复前自动快照：{restoreResult.pre_restore_backup}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>

      <div className="lg:col-span-4 m-card p-6 space-y-3.5">
        <div className="text-base font-bold">备份与恢复安全机制</div>
        <div className="text-xs m-muted leading-relaxed space-y-2">
          <p>1. <strong>防损坏校验</strong>：上传的非 SQLite 文件或损坏文件会在替换前被直接拦截，绝不破坏运行中的主库。</p>
          <p>2. <strong>恢复前自动快照</strong>：每次在线恢复都会在数据目录 <code>backups/pre-restore-*.db</code> 留下安全回退点。</p>
          <p>3. <strong>离线异机迁移</strong>：如需离线迁移，可在新服务器停止 <code>w-ui-master</code> 后直接替换 <code>/var/lib/w-ui/w-ui.db</code>（并清理旧 <code>-wal/-shm</code>）后重启。</p>
        </div>
      </div>
    </div>
  )
}
