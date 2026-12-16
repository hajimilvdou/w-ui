import { tr } from '../../shared/language.ts'
import React, { useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Copy,
  ExternalLink,
  Globe,
  Loader2,
  Lock,
  RefreshCw,
  Server,
  ShieldAlert,
  ShieldCheck,
  Terminal,
} from 'lucide-react'
import { apiFetch, copyToClipboard } from '@shared/format'
import { Modal } from '@shared/Modal'
import { ToastFn } from '../types'

export interface SubIPCertStatus {
  status: 'active' | 'checking' | 'failed' | 'superseded' | 'disabled'
  enabled: boolean
  cert_valid?: boolean
  public_ip?: string
  https_port?: number
  sub_base_url?: string
  issuer?: string
  not_after?: string
  hours_left?: number
  error_code?: string
  error_message?: string
  error_detail?: string
  port_80_owner?: string
  firewall_hint?: string
  superseded_reason?: string
  last_checked_at?: string
  show_warning: boolean
}

interface SubIPCertWarningModalProps {
  open: boolean
  status: SubIPCertStatus | null
  onClose: () => void
  onStatusChange: (next: SubIPCertStatus) => void
  onOpenCerts?: () => void
  notify: ToastFn
}

export const SubIPCertWarningModal: React.FC<SubIPCertWarningModalProps> = ({
  open,
  status,
  onClose,
  onStatusChange,
  onOpenCerts,
  notify,
}) => {
  const [checking, setChecking] = useState(false)
  const [disabling, setDisabling] = useState(false)
  const [showRawDetail, setShowRawDetail] = useState(false)

  const errCode = status?.error_code || ''
  const fwHint = status?.firewall_hint || ''
  const fwCmd =
    fwHint === 'firewalld'
      ? 'firewall-cmd --permanent --add-service=http && firewall-cmd --reload'
      : 'ufw allow 80/tcp'

  const handleCopy = async (text: string, label: string) => {
    const ok = await copyToClipboard(text)
    notify(ok ? tr('已复制{0}', 'Copied {0}', label) : tr('复制失败，请手动选中复制', 'Copy failed. Select the text and copy it manually.'), ok ? 'ok' : 'err')
  }

  const handleRecheck = async () => {
    setChecking(true)
    try {
      const next = (await apiFetch('./api/sub-ip-cert/check', {
        method: 'POST',
        body: JSON.stringify({ enable: true }),
      })) as SubIPCertStatus
      onStatusChange(next)
      if (next.status === 'active') {
        notify(
          tr('Let\'s Encrypt 公网 IP 证书签发成功（{0}），网页与订阅已自动升级为加密传输！', 'Let\'s Encrypt issued a public IP certificate ({0}). The panel and subscriptions now use HTTPS.', next.sub_base_url || tr('HTTPS 已就绪', 'HTTPS is ready')),
          'ok',
        )
        onClose()
      } else if (next.status === 'superseded') {
        notify(tr('已检测到正式域名 HTTPS 生效，裸 IP 证书告警已自动解除', 'HTTPS is active on your domain. The IP certificate warning has been cleared.'), 'ok')
        onClose()
      } else if (next.status === 'disabled') {
        notify(tr('自动公网 IP 证书已关闭', 'Automatic public IP certificates disabled'), 'ok')
        onClose()
      } else {
        notify(next.error_message || tr('检测仍未通过，请按下方排查指引处理后再试', 'The check failed. Follow the steps below and try again.'), 'err')
      }
    } catch (err: any) {
      notify(err?.message || tr('检测请求失败，请稍后重试', 'Check failed. Try again later.'), 'err')
    } finally {
      setChecking(false)
    }
  }

  const handlePauseAuto = async () => {
    setDisabling(true)
    try {
      await apiFetch('./api/settings', {
        method: 'PUT',
        body: JSON.stringify({ sub_ip_cert_enabled: 'false' }),
      })
      const next = (await apiFetch('./api/sub-ip-cert/status')) as SubIPCertStatus
      onStatusChange(next)
      notify(tr('已暂停自动公网 IP 证书检测（随时可在「系统设置 → 订阅设置」重新开启）', 'Automatic IP certificate checks paused. Resume them in Settings → Subscriptions.'), 'ok')
      onClose()
    } catch (err: any) {
      notify(err?.message || tr('暂停失败，请重试', 'Could not pause. Try again.'), 'err')
    } finally {
      setDisabling(false)
    }
  }

  const causes: {
    id: string
    matchCodes: string[]
    title: string
    desc: string
    solution: string
    command?: string
    commandLabel?: string
    showCertLink?: boolean
  }[] = [
    {
      id: 'firewall_80',
      matchCodes: ['port_80_unreachable', 'cert_expired'],
      title: tr('本机防火墙或云厂商安全组未放行 TCP 80 端口（最常见）', 'TCP port 80 is blocked by the host firewall or cloud security group (most common)'),
      desc: tr('Let\'s Encrypt 验证公网 IP 所有权时，必须从外网访问本机 TCP 80 端口完成 HTTP-01 挑战（W-UI 仅在签发/自动续签的数秒内临时监听 80，完成后立即释放，绝不常驻占用）。', 'Let\'s Encrypt must reach TCP port 80 from the internet to verify IP ownership via HTTP-01. W-UI uses the port only during issuance and renewal, then releases it.'),
      solution:
        tr('请前往 VPS 云厂商控制台（阿里云 / 腾讯云 / AWS / 甲骨文 / 搬瓦工等）的安全组放行 TCP 80 入站，并在本机放行 80 端口后点击下方「立即检测并自动签发」。', 'Allow inbound TCP port 80 in your VPS provider\'s security group and on the server firewall. Then click “Check and issue certificate”.'),
      command: fwCmd,
      commandLabel: fwHint === 'firewalld' ? tr('firewalld 放行命令', 'Allow in firewalld') : tr('UFW 放行命令', 'Allow in UFW'),
    },
    {
      id: 'port_80_busy',
      matchCodes: ['port_80_busy', 'port_80_permission'],
      title:
        errCode === 'port_80_permission'
          ? tr('当前进程缺少绑定 80 端口的系统权限', 'This process lacks permission to bind port 80')
          : tr('本机 80 端口已被 Nginx / Apache / Caddy 等服务占用', 'Another service such as Nginx, Apache or Caddy is using port 80'),
      desc:
        errCode === 'port_80_permission'
          ? tr('非 root 用户运行主控且未授予 CAP_NET_BIND_SERVICE 能力时，无法临时监听 80 特权端口。', 'A non-root panel process without CAP_NET_BIND_SERVICE cannot listen on privileged port 80.')
          : status?.port_80_owner
            ? tr('检测到本机 80 端口当前正被 {0} 占用，导致临时 HTTP-01 验证服务无法启动。', '{0} is using port 80, so the temporary HTTP-01 service cannot start.', status.port_80_owner)
            : tr('若服务器已运行 Nginx、宝塔面板、Caddy 或 Apache 并监听了 80 端口，临时验证无法同时绑定 80。', 'If Nginx, aaPanel, Caddy or Apache is already listening on port 80, the verification service cannot use it.'),
      solution:
        errCode === 'port_80_permission'
          ? tr('建议使用 root / systemd 运行主控，或执行下方命令授予二进制监听低端口权限。', 'Run the panel with root privileges via systemd, or use the command below to grant the binary permission to bind low ports.')
          : tr('如 80 端口上的服务无需使用，可先停止该服务（如 systemctl stop nginx）后点击下方检测；若该机长期运行 Nginx / 宝塔 / Caddy，推荐直接前往「证书管理」绑定自有域名或开启「外部反代 HTTPS」，本警告会自动消失。', 'If the service on port 80 is unnecessary, stop it (e.g. systemctl stop nginx) and retry. Otherwise, go to Certificates to add your domain or enable HTTPS via external reverse proxy. This clears the warning.'),
      command:
        errCode === 'port_80_permission'
          ? 'sudo setcap cap_net_bind_service=+ep $(which w-ui-master)'
          : status?.port_80_owner?.toLowerCase().includes('nginx')
            ? 'systemctl stop nginx'
            : 'ss -tlnp "sport = :80"',
      commandLabel:
        errCode === 'port_80_permission'
          ? tr('赋权命令', 'Grant permission')
          : status?.port_80_owner?.toLowerCase().includes('nginx')
            ? tr('停止 Nginx 命令', 'Stop Nginx')
            : tr('排查占用命令', 'Check port usage'),
      showCertLink: errCode !== 'port_80_permission',
    },
    {
      id: 'nat_or_loopback',
      matchCodes: ['no_public_ip', 'loopback_only'],
      title: tr('NAT 共享 IP 机器（无独立 80 端口）或面板仅监听 127.0.0.1', 'Shared NAT IP without a dedicated port 80, or panel bound only to 127.0.0.1'),
      desc:
        errCode === 'loopback_only'
          ? tr('当前主控仅绑定在本机回环地址 127.0.0.1，外部客户端无法直连该 IP 的 HTTPS 端口。', 'The panel is bound only to 127.0.0.1. External clients cannot reach its HTTPS port directly.')
          : tr('NAT VPS 无独立公网 IPv4 / 无法映射公网 80 端口，Let\'s Encrypt 无法验证 IP 所有权。', 'Without a dedicated public IPv4 address or a public port 80 mapping, Let\'s Encrypt cannot verify ownership on a NAT VPS.'),
      solution:
        errCode === 'loopback_only'
          ? tr('若已在 Nginx / Caddy 中配置了反向代理 HTTPS，请直接前往「证书管理」开启「外部反代 HTTPS」，面板会自动停用裸 IP 证书并消除提示。', 'If Nginx or Caddy already handles HTTPS, enable HTTPS via external reverse proxy under Certificates. This disables the IP certificate and clears the warning.')
          : tr('建议在「证书管理」绑定自有域名（支持 DNS-01 无需 80 端口），或在客户端（Clash / Shadowrocket）中开启「通过代理更新订阅」；若确认无 80 端口也可点击下方「暂不自动申请」关闭本告警。', 'Add your domain in Certificates (DNS-01 doesn\'t need port 80), or enable subscription updates via proxy in Clash or Shadowrocket. If port 80 is unavailable, select “Skip automatic issuance”.'),
      showCertLink: true,
    },
    {
      id: 'acme_limit',
      matchCodes: ['acme_rate_limit', 'acme_failed'],
      title: tr('触发 Let\'s Encrypt 频控或服务器访问 ACME 节点超时', 'Let\'s Encrypt rate limit reached or ACME request timed out'),
      desc: tr('Let\'s Encrypt 对同一 IP 每小时限制最多 5 次失败验证；极少数线路也可能暂时无法连上 acme-v02.api.letsencrypt.org。', 'Let\'s Encrypt allows up to five failed verifications per IP per hour. Some networks may temporarily fail to reach acme-v02.api.letsencrypt.org.'),
      solution: tr('若提示频控（429），请等待约 1 小时后再次点击检测；若为网络超时，请检查服务器出站 DNS 与 HTTPS 连通性。', 'For a rate limit (429), wait about an hour and retry. For a timeout, check outbound DNS and HTTPS on the server.'),
    },
  ]

  // Always surface the exact matched cause first so users immediately see the actionable fix above the fold.
  const sortedCauses = [...causes].sort((a, b) => {
    const am = a.matchCodes.includes(errCode) ? 0 : 1
    const bm = b.matchCodes.includes(errCode) ? 0 : 1
    return am - bm
  })

  const lastCheckedLabel = (() => {
    if (!status?.last_checked_at) return ''
    const d = new Date(status.last_checked_at)
    if (Number.isNaN(d.getTime())) return ''
    return d.toLocaleTimeString('zh-CN', { hour12: false })
  })()

  const isRenewalWarning = Boolean(status?.cert_valid)

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!checking && !disabling) onClose()
      }}
      dataAttr="sub-ip-cert-warning-modal"
      maxWidthClass="max-w-2xl"
      title={
        <div className="flex items-center gap-2">
          <span className="w-7 h-7 rounded-xl m-amber-pill inline-flex items-center justify-center shrink-0">
            <ShieldAlert className="w-4 h-4" />
          </span>
          <span>
            {isRenewalWarning
              ? tr('公网 IP HTTPS 证书自动续签未通过（当前仍剩约 {0} 小时）', 'Public IP certificate renewal failed (about {0} hours remaining)', status?.hours_left ?? 0)
              : tr('订阅专用 HTTPS 公网 IP 证书未就绪', 'Public IP certificate for subscription HTTPS is not ready')}
          </span>
        </div>
      }
      subtitle={tr('Let\'s Encrypt 裸公网 IP 正规 CA 证书 · 免域名自动加密订阅与面板 · 绑定域名后自动覆盖', 'Let\'s Encrypt public IP certificate · HTTPS for subscriptions and the panel without a domain · Replaced when you add a domain')}
      footer={
        <div className="w-full flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            {onOpenCerts && (
              <button
                type="button"
                disabled={checking || disabling}
                onClick={() => {
                  onClose()
                  onOpenCerts()
                }}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-xl m-subtle border m-border text-xs font-medium hover:opacity-85 cursor-pointer disabled:opacity-50"
              >
                <ExternalLink className="w-3.5 h-3.5" />
                {tr('绑定自有域名', 'Add your domain')}
              </button>
            )}
            <button
              type="button"
              data-sub-ip-cert-pause="true"
              disabled={checking || disabling}
              onClick={handlePauseAuto}
              className="px-3 py-2 rounded-xl m-subtle text-xs m-muted hover:opacity-85 cursor-pointer disabled:opacity-50"
              title={tr('适用于无 80 端口的 NAT 机器，随时可在系统设置 → 订阅设置重新开启', 'For NAT servers without port 80. Re-enable in Settings → Subscriptions at any time.')}
            >
              {disabling ? tr('正在关闭...', 'Disabling…') : tr('暂不自动申请', 'Skip automatic issuance')}
            </button>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={checking || disabling}
              onClick={onClose}
              className="px-3.5 py-2 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer disabled:opacity-50"
            >
              {tr('稍后处理', 'Remind me later')}
            </button>
            <button
              type="button"
              data-sub-ip-cert-recheck="true"
              disabled={checking || disabling}
              onClick={handleRecheck}
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-xl m-cocoa text-xs font-semibold shadow-sm hover:opacity-90 cursor-pointer disabled:opacity-60"
            >
              {checking ? (
                <>
                  <Loader2 className="w-3.5 h-3.5 animate-spin" />
                  <span>{tr('正在检测并向 Let&apos;s Encrypt 签发...', 'Checking and requesting a certificate from Let\'s Encrypt…')}</span>
                </>
              ) : (
                <>
                  <RefreshCw className="w-3.5 h-3.5" />
                  <span>{isRenewalWarning ? tr('立即检测并续签证书', 'Check and renew certificate') : tr('立即检测并自动签发', 'Check and issue certificate')}</span>
                </>
              )}
            </button>
          </div>
        </div>
      }
    >
      <div className="space-y-4 text-xs">
        {isRenewalWarning && (
          <div className="p-3.5 rounded-2xl m-teal-pill flex items-start gap-2 leading-relaxed">
            <CheckCircle2 className="w-4 h-4 shrink-0 mt-0.5" />
            <div>
              <strong>{tr('当前 HTTPS 加密未中断', 'HTTPS is still active')}</strong>{tr('：现有证书（', ': the current certificate (')}{status?.sub_base_url}{tr('）仍在生效，剩余约', ') is valid for about')}{' '}
              <strong>{status?.hours_left ?? 0} {tr('小时', 'hours')}</strong>{tr('。为避免证书到期后自动回退明文 HTTP，请尽快按下方提示临时放行 80 端口并点击续签。', '. To avoid falling back to HTTP when it expires, temporarily allow port 80 as shown below and renew now.')}
            </div>
          </div>
        )}

        {/* Section 1: Explanation & Benefits */}
        <div className="p-4 rounded-2xl m-subtle border m-border space-y-2.5">
          <div className="flex items-center gap-1.5 font-bold text-[13px]">
            <ShieldCheck className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
            <span>{tr('为什么会有这项检测？开启后有什么好处？', 'Why is this checked and what does it do?')}</span>
          </div>
          <p className="leading-relaxed m-muted">
            {tr('面板默认在您', 'By default, if you')}<strong>{tr('尚未绑定自有域名', 'haven\'t added a domain')}</strong>{tr('时，自动向', ', the panel asks')} <strong>Let&apos;s Encrypt</strong> {tr('申请免费的', 'for a free')}
            <strong>{tr('公网 IP 正规 CA 证书', 'public IP certificate')}</strong>{tr('（约 6.7 天有效、后台自动无感续签），将订阅拉取链接升级为', '(valid for about 6.7 days and renewed automatically). Subscription links switch to')}{' '}
            <code className="font-mono px-1 py-0.5 rounded m-card">{tr('https://公网IP:', 'https://public-IP:')}{status?.https_port || 12889}/s/…</code>{tr('，同时原生支持浏览器（Edge / Chrome / Safari）绿锁 HTTPS 安全访问管理面板与用户中心；一旦您日后在「证书管理」绑定了正式域名与证书，本 IP 证书会自动停用并无缝切换。', '. Browsers such as Edge, Chrome and Safari can also access the panel and user portal over HTTPS. Adding your own domain and certificate under Certificates automatically replaces the IP certificate.')}
          </p>
          <div className="flex flex-wrap gap-2 pt-0.5">
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <Lock className="w-3 h-3" />
              {tr('防校园网 / 公共 Wi-Fi 明文嗅探节点表', 'Protect node lists on campus and public Wi-Fi')}
            </span>
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <CheckCircle2 className="w-3 h-3" />
              {tr('iOS / Clash / sing-box 原生信任零配置', 'Trusted by iOS, Clash and sing-box without extra setup')}
            </span>
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <Server className="w-3 h-3" />
              {tr('复用现有面板端口 · 自动 307 强制升级 HTTPS', 'Uses the panel port · Redirects to HTTPS with HTTP 307')}
            </span>
          </div>
        </div>

        {/* Section 2: Current Diagnostic Status */}
        <div
          className="p-4 rounded-2xl border space-y-2.5"
          style={{
            borderColor: 'var(--m-amber)',
            background: 'var(--m-subtle)',
          }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 font-bold text-[13px]" style={{ color: 'var(--m-amber)' }}>
              <AlertTriangle className="w-4 h-4 shrink-0" />
              <span>{tr('当前自动检测诊断结果', 'Latest automatic check')}</span>
              {lastCheckedLabel && (
                <span className="text-[10.5px] font-normal font-mono m-muted">({lastCheckedLabel})</span>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
              <span className="px-2 py-0.5 rounded-full m-card border m-border inline-flex items-center gap-1">
                <Globe className="w-3 h-3 m-muted" />
                IP: {status?.public_ip || tr('未检测到', 'Not detected')}
              </span>
              {status?.https_port ? (
                <span className="px-2 py-0.5 rounded-full m-card border m-border">
                  {tr('订阅 HTTPS 端口:', 'Subscription HTTPS port:')} {status.https_port}
                </span>
              ) : null}
            </div>
          </div>

          <div className="p-3 rounded-xl m-amber-pill font-medium leading-relaxed" data-sub-ip-cert-error-msg="true">
            {status?.error_message || tr('自动申请公网 IP 证书未通过，请排查 80 端口可达性后点击下方检测。', 'Automatic issuance failed. Check that port 80 is reachable, then retry below.')}
          </div>

          {status?.port_80_owner && (
            <div className="flex items-center gap-2 text-[11px] m-muted">
              <Terminal className="w-3.5 h-3.5 shrink-0" />
              <span>
                {tr('80 端口当前占用进程：', 'Process using port 80:')}<code className="font-mono font-semibold">{status.port_80_owner}</code>
              </span>
            </div>
          )}

          {status?.error_detail && (
            <div>
              <button
                type="button"
                onClick={() => setShowRawDetail((v) => !v)}
                className="text-[11px] m-muted underline hover:opacity-80 cursor-pointer"
              >
                {showRawDetail ? tr('收起原始技术日志', 'Hide raw logs') : tr('查看原始技术日志', 'View raw logs')}
              </button>
              {showRawDetail && (
                <pre className="mt-1.5 p-2.5 rounded-xl m-card border m-border font-mono text-[10.5px] whitespace-pre-wrap break-all m-muted max-h-28 overflow-y-auto">
                  {status.error_detail}
                </pre>
              )}
            </div>
          )}
        </div>

        {/* Section 3: Possible Causes & Actionable Solutions */}
        <div className="space-y-2.5">
          <div className="font-bold text-[13px]">{tr('可能情况与解决方案（配置完成后点击右下角「立即检测并自动签发」即可自动解除警告）', 'Possible causes and fixes. Once configured, click “Check and issue certificate” to clear the warning.')}</div>
          <div className="space-y-2">
            {sortedCauses.map((c, idx) => {
              const matched = c.matchCodes.includes(errCode)
              return (
                <div
                  key={c.id}
                  data-cause-id={c.id}
                  data-cause-matched={matched ? 'true' : 'false'}
                  className="p-3.5 rounded-2xl m-subtle border space-y-1.5"
                  style={{
                    borderColor: matched ? 'var(--m-amber)' : 'var(--m-border)',
                  }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="font-semibold text-[12.5px]">
                      {idx + 1}. {c.title}
                    </div>
                    {matched && (
                      <span className="px-2 py-0.5 rounded-full m-amber-pill text-[10px] font-bold shrink-0">
                        {tr('当前命中原因', 'Detected cause')}
                      </span>
                    )}
                  </div>
                  <p className="m-muted leading-relaxed">{c.desc}</p>
                  <p className="leading-relaxed">
                    <strong className="font-semibold">{tr('解决方法：', 'Solution:')}</strong>
                    {c.solution}
                  </p>
                  {c.command && (
                    <div className="flex items-center justify-between gap-2 px-3 py-1.5 rounded-xl m-card border m-border mt-1">
                      <code className="font-mono text-[11px] truncate">{c.command}</code>
                      <button
                        type="button"
                        onClick={() => handleCopy(c.command!, c.commandLabel || tr('命令', 'Command'))}
                        className="inline-flex items-center gap-1 px-2 py-0.5 rounded-lg m-subtle text-[10.5px] font-medium hover:opacity-80 cursor-pointer shrink-0"
                      >
                        <Copy className="w-3 h-3" />
                        {tr('复制', 'Copy')}
                      </button>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      </div>
    </Modal>
  )
}
