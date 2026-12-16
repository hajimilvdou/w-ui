import React, { useRef, useState } from 'react'
import { AlertTriangle, CheckCircle2, Database, Loader2, Upload } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { BackupRestoreResponse, ToastFn } from '@shared/apiTypes'
import { useConfirm } from '@shared/ConfirmDialog'
import { clearSwrCache } from '@shared/swrCache'
import { BackupSchedule } from './BackupSchedule'

export const BackupRestorePanel: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const fileRef = useRef<HTMLInputElement | null>(null)
  const [selectedFile, setSelectedFile] = useState<File | null>(null)
  const [password, setPassword] = useState('')
  const migrating = selectedFile?.name.toLowerCase().endsWith('.wui')
  const [restoring, setRestoring] = useState(false)
  const [restoreResult, setRestoreResult] = useState<BackupRestoreResponse | null>(null)

  const handleRestore = async () => {
    if (!selectedFile) return
    const ok = await confirm({
      title: migrating ? '迁入数据并保留这台机器的入口？' : '恢复数据库并使用备份中的入口？',
      message: `将用「${selectedFile.name}」覆盖当前数据，并先保存一份恢复前备份。请确认你能用备份中的管理员账号和二步验证登录。`,
      confirmLabel: '确认恢复',
      danger: true,
    })
    if (!ok) return

    setRestoring(true)
    setRestoreResult(null)
    try {
      const fd = new FormData()
      fd.append('file', selectedFile)
      if (migrating) fd.append('password', password)
      const res = await apiFetch<BackupRestoreResponse>('./api/backup/restore', {
        method: 'POST',
        body: fd,
      })
      clearSwrCache()
      setRestoreResult(res)
      setSelectedFile(null)
      setPassword('')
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
        <BackupSchedule notify={notify} />
        <div className="m-card p-6 space-y-4" data-backup-restore-card="true">
          <div>
            <div className="text-base font-bold flex items-center gap-2">
              <Upload className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
              <span>从文件恢复</span>
            </div>
            <div className="text-xs m-muted mt-1 leading-relaxed">
              迁移包（.wui）保留当前机器的域名、入口和 HTTPS 设置。普通数据库（.db）会一并恢复旧入口。数据库上限 200 MiB。
            </div>
          </div>

          <div className="p-4 rounded-2xl m-subtle border m-border flex items-start gap-2.5 text-xs">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-500" />
            <div className="leading-relaxed m-muted">
              将替换当前用户、套餐和管理员。恢复后请用备份中的账号和二步验证登录。
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <input
              ref={fileRef}
              id="wui-backup-restore-upload"
              type="file"
              accept=".wui,.db,.sqlite,.sqlite3"
              data-backup-restore-input="true"
              disabled={restoring}
              onChange={e => { setPassword(''); setSelectedFile(e.target.files?.[0] || null) }}
              className="hidden"
            />
            <label
              htmlFor="wui-backup-restore-upload"
              className="inline-flex items-center gap-1.5 px-4 py-2.5 rounded-xl m-subtle border m-border text-xs font-medium cursor-pointer hover:opacity-85"
            >
              <Database className="w-3.5 h-3.5" />
              <span>{selectedFile ? `已选择：${selectedFile.name}` : '选择备份或迁移包'}</span>
            </label>
            {migrating && <input type="password" className="m-input" autoComplete="off" disabled={restoring}
              aria-label="解密密码" placeholder="输入迁移密码" value={password} onChange={e => setPassword(e.target.value)} />}
            <button
              type="button"
              data-backup-restore-btn="true"
              disabled={!selectedFile || restoring || (migrating && !password)}
              onClick={handleRestore}
              className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl skin-btn-rose font-semibold cursor-pointer disabled:opacity-45"
            >
              {restoring ? <Loader2 className="w-4 h-4 animate-spin" /> : <Upload className="w-4 h-4" />}
              {restoring ? '校验并恢复中...' : migrating ? '迁入并保留入口' : '恢复数据库'}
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
        <h3 className="text-base font-bold">换机前后</h3>
        <ol className="list-decimal pl-4 space-y-3 text-sm leading-relaxed">
          <li>用 HTTPS 打开管理页。定时备份只在原机，请把加密迁移包另存一份。</li>
          <li>在新机上安装同版本主控，初始化后在这里上传迁移包。请避免两台主控同时记账。</li>
          <li>重新登录后检查服务器地址和证书，确认各 Agent 指向新主控。探针皮肤文件和系统服务配置需要另行迁移。</li>
        </ol>
        <p className="text-xs m-muted">原机定时备份放在数据目录的 backups/scheduled，恢复前的快照单独保留在 backups。两者都含敏感数据，请限制目录访问。</p>
      </div>
    </div>
  )
}
