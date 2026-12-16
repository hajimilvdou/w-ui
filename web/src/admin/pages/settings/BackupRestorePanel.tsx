import { tr } from '../../../shared/language.ts'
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
      title: migrating ? tr('迁入数据并保留这台机器的入口？', 'Import data and keep this server’s access settings?') : tr('恢复数据库并使用备份中的入口？', 'Restore the database and use the backup’s access settings?'),
      message: tr('将用「{0}」覆盖当前数据，并先保存一份恢复前备份。请确认你能用备份中的管理员账号和二步验证登录。', 'W-UI will back up current data before replacing it with “{0}”. Make sure you can sign in with the backup’s admin credentials and two-factor authentication.', selectedFile.name),
      confirmLabel: tr('确认恢复', 'Restore'),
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

      notify(tr('数据库恢复成功，请在恢复后的管理入口重新登录', 'Database restored. Sign in again at the restored admin URL.'))
      window.setTimeout(() => {
        if (nextURL) {
          window.location.replace(nextURL)
        } else {
          window.location.reload()
        }
      }, 1500)
    } catch (err: any) {
      notify(err.message || tr('数据库恢复失败', 'Database restore failed'), 'err')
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
              <span>{tr('从文件恢复', 'Restore from file')}</span>
            </div>
            <div className="text-xs m-muted mt-1 leading-relaxed">
              {tr('迁移包（.wui）保留当前机器的域名、入口和 HTTPS 设置。普通数据库（.db）会一并恢复旧入口。数据库上限 200 MiB。', 'Migration packages (.wui) keep this server’s domain, URLs and HTTPS settings. Database files (.db) restore the old URLs too. Maximum database size: 200 MiB.')}
            </div>
          </div>

          <div className="p-4 rounded-2xl m-subtle border m-border flex items-start gap-2.5 text-xs">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-500" />
            <div className="leading-relaxed m-muted">
              {tr('将替换当前用户、套餐和管理员。恢复后请用备份中的账号和二步验证登录。', 'This replaces current users, plans and admins. Sign in with the backup’s account and two-factor authentication after restoring.')}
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
              <span>{selectedFile ? tr('已选择：{0}', 'Selected: {0}', selectedFile.name) : tr('选择备份或迁移包', 'Choose backup or migration package')}</span>
            </label>
            {migrating && <input type="password" className="m-input" autoComplete="off" disabled={restoring}
              aria-label={tr('解密密码', 'Decryption password')} placeholder={tr('输入迁移密码', 'Enter migration password')} value={password} onChange={e => setPassword(e.target.value)} />}
            <button
              type="button"
              data-backup-restore-btn="true"
              disabled={!selectedFile || restoring || (migrating && !password)}
              onClick={handleRestore}
              className="inline-flex items-center gap-1.5 px-5 py-2.5 rounded-xl skin-btn-rose font-semibold cursor-pointer disabled:opacity-45"
            >
              {restoring ? <Loader2 className="w-4 h-4 animate-spin" /> : <Upload className="w-4 h-4" />}
              {restoring ? tr('校验并恢复中...', 'Verifying and restoring…') : migrating ? tr('迁入并保留入口', 'Import and keep URLs') : tr('恢复数据库', 'Restore database')}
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
                <div className="font-semibold">{tr('数据库已成功热恢复', 'Database restored without restarting')}</div>
                {restoreResult.pre_restore_backup && (
                  <div className="m-muted font-mono mt-0.5">
                    {tr('恢复前自动快照：', 'Automatic snapshot before restore:')} {restoreResult.pre_restore_backup}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>

      <div className="lg:col-span-4 m-card p-6 space-y-3.5">
        <h3 className="text-base font-bold">{tr('换机前后', 'Moving to a new server')}</h3>
        <ol className="list-decimal pl-4 space-y-3 text-sm leading-relaxed">
          <li>{tr('用 HTTPS 打开管理页。定时备份只在原机，请把加密迁移包另存一份。', 'Open the admin page over HTTPS. Scheduled backups stay on the original server. Save a separate encrypted migration package.')}</li>
          <li>{tr('在新机上安装同版本主控，初始化后在这里上传迁移包。请避免两台主控同时记账。', 'Install the same controller version on the new server, complete setup, then upload the migration package here. Avoid metering on both controllers at once.')}</li>
          <li>{tr('重新登录后检查服务器地址和证书，确认各 Agent 指向新主控。探针皮肤文件和系统服务配置需要另行迁移。', 'After signing in, check server URLs and certificates. Point all Agents to the new controller. Move monitor skins and system service settings separately.')}</li>
        </ol>
        <p className="text-xs m-muted">{tr('原机定时备份放在数据目录的 backups/scheduled，恢复前的快照单独保留在 backups。两者都含敏感数据，请限制目录访问。', 'Scheduled backups are in backups/scheduled under the original data folder. Pre-restore snapshots are in backups. Both contain sensitive data. Restrict access to these folders.')}</p>
      </div>
    </div>
  )
}
