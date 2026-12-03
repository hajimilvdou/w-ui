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
    notify(ok ? `已复制${label}` : '复制失败，请手动选中复制', ok ? 'ok' : 'err')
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
          `Let's Encrypt 公网 IP 证书签发成功（${next.sub_base_url || 'HTTPS 已就绪'}），网页与订阅已自动升级为加密传输！`,
          'ok',
        )
        onClose()
      } else if (next.status === 'superseded') {
        notify('已检测到正式域名 HTTPS 生效，裸 IP 证书告警已自动解除', 'ok')
        onClose()
      } else if (next.status === 'disabled') {
        notify('自动公网 IP 证书已关闭', 'ok')
        onClose()
      } else {
        notify(next.error_message || '检测仍未通过，请按下方排查指引处理后再试', 'err')
      }
    } catch (err: any) {
      notify(err?.message || '检测请求失败，请稍后重试', 'err')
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
      notify('已暂停自动公网 IP 证书检测（随时可在「系统设置 → 订阅设置」重新开启）', 'ok')
      onClose()
    } catch (err: any) {
      notify(err?.message || '暂停失败，请重试', 'err')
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
      title: '本机防火墙或云厂商安全组未放行 TCP 80 端口（最常见）',
      desc: "Let's Encrypt 验证公网 IP 所有权时，必须从外网访问本机 TCP 80 端口完成 HTTP-01 挑战（W-UI 仅在签发/自动续签的数秒内临时监听 80，完成后立即释放，绝不常驻占用）。",
      solution:
        '请前往 VPS 云厂商控制台（阿里云 / 腾讯云 / AWS / 甲骨文 / 搬瓦工等）的安全组放行 TCP 80 入站，并在本机放行 80 端口后点击下方「立即检测并自动签发」。',
      command: fwCmd,
      commandLabel: fwHint === 'firewalld' ? 'firewalld 放行命令' : 'UFW 放行命令',
    },
    {
      id: 'port_80_busy',
      matchCodes: ['port_80_busy', 'port_80_permission'],
      title:
        errCode === 'port_80_permission'
          ? '当前进程缺少绑定 80 端口的系统权限'
          : '本机 80 端口已被 Nginx / Apache / Caddy 等服务占用',
      desc:
        errCode === 'port_80_permission'
          ? '非 root 用户运行主控且未授予 CAP_NET_BIND_SERVICE 能力时，无法临时监听 80 特权端口。'
          : status?.port_80_owner
            ? `检测到本机 80 端口当前正被 ${status.port_80_owner} 占用，导致临时 HTTP-01 验证服务无法启动。`
            : '若服务器已运行 Nginx、宝塔面板、Caddy 或 Apache 并监听了 80 端口，临时验证无法同时绑定 80。',
      solution:
        errCode === 'port_80_permission'
          ? '建议使用 root / systemd 运行主控，或执行下方命令授予二进制监听低端口权限。'
          : '如 80 端口上的服务无需使用，可先停止该服务（如 systemctl stop nginx）后点击下方检测；若该机长期运行 Nginx / 宝塔 / Caddy，推荐直接前往「证书管理」绑定自有域名或开启「外部反代 HTTPS」，本警告会自动消失。',
      command:
        errCode === 'port_80_permission'
          ? 'sudo setcap cap_net_bind_service=+ep $(which w-ui-master)'
          : status?.port_80_owner?.toLowerCase().includes('nginx')
            ? 'systemctl stop nginx'
            : 'ss -tlnp "sport = :80"',
      commandLabel:
        errCode === 'port_80_permission'
          ? '赋权命令'
          : status?.port_80_owner?.toLowerCase().includes('nginx')
            ? '停止 Nginx 命令'
            : '排查占用命令',
      showCertLink: errCode !== 'port_80_permission',
    },
    {
      id: 'nat_or_loopback',
      matchCodes: ['no_public_ip', 'loopback_only'],
      title: 'NAT 共享 IP 机器（无独立 80 端口）或面板仅监听 127.0.0.1',
      desc:
        errCode === 'loopback_only'
          ? '当前主控仅绑定在本机回环地址 127.0.0.1，外部客户端无法直连该 IP 的 HTTPS 端口。'
          : "NAT VPS 无独立公网 IPv4 / 无法映射公网 80 端口，Let's Encrypt 无法验证 IP 所有权。",
      solution:
        errCode === 'loopback_only'
          ? '若已在 Nginx / Caddy 中配置了反向代理 HTTPS，请直接前往「证书管理」开启「外部反代 HTTPS」，面板会自动停用裸 IP 证书并消除提示。'
          : '建议在「证书管理」绑定自有域名（支持 DNS-01 无需 80 端口），或在客户端（Clash / Shadowrocket）中开启「通过代理更新订阅」；若确认无 80 端口也可点击下方「暂不自动申请」关闭本告警。',
      showCertLink: true,
    },
    {
      id: 'acme_limit',
      matchCodes: ['acme_rate_limit', 'acme_failed'],
      title: "触发 Let's Encrypt 频控或服务器访问 ACME 节点超时",
      desc: "Let's Encrypt 对同一 IP 每小时限制最多 5 次失败验证；极少数线路也可能暂时无法连上 acme-v02.api.letsencrypt.org。",
      solution: '若提示频控（429），请等待约 1 小时后再次点击检测；若为网络超时，请检查服务器出站 DNS 与 HTTPS 连通性。',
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
              ? `公网 IP HTTPS 证书自动续签未通过（当前仍剩约 ${status?.hours_left ?? 0} 小时）`
              : '订阅专用 HTTPS 公网 IP 证书未就绪'}
          </span>
        </div>
      }
      subtitle="Let's Encrypt 裸公网 IP 正规 CA 证书 · 免域名自动加密订阅与面板 · 绑定域名后自动覆盖"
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
                绑定自有域名
              </button>
            )}
            <button
              type="button"
              data-sub-ip-cert-pause="true"
              disabled={checking || disabling}
              onClick={handlePauseAuto}
              className="px-3 py-2 rounded-xl m-subtle text-xs m-muted hover:opacity-85 cursor-pointer disabled:opacity-50"
              title="适用于无 80 端口的 NAT 机器，随时可在系统设置 → 订阅设置重新开启"
            >
              {disabling ? '正在关闭...' : '暂不自动申请'}
            </button>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={checking || disabling}
              onClick={onClose}
              className="px-3.5 py-2 rounded-xl m-subtle text-xs font-medium hover:opacity-85 cursor-pointer disabled:opacity-50"
            >
              稍后处理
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
                  <span>正在检测并向 Let&apos;s Encrypt 签发...</span>
                </>
              ) : (
                <>
                  <RefreshCw className="w-3.5 h-3.5" />
                  <span>{isRenewalWarning ? '立即检测并续签证书' : '立即检测并自动签发'}</span>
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
              <strong>当前 HTTPS 加密未中断</strong>：现有证书（{status?.sub_base_url}）仍在生效，剩余约{' '}
              <strong>{status?.hours_left ?? 0} 小时</strong>。为避免证书到期后自动回退明文 HTTP，请尽快按下方提示临时放行 80 端口并点击续签。
            </div>
          </div>
        )}

        {/* Section 1: Explanation & Benefits */}
        <div className="p-4 rounded-2xl m-subtle border m-border space-y-2.5">
          <div className="flex items-center gap-1.5 font-bold text-[13px]">
            <ShieldCheck className="w-4 h-4 shrink-0" style={{ color: 'var(--m-teal)' }} />
            <span>为什么会有这项检测？开启后有什么好处？</span>
          </div>
          <p className="leading-relaxed m-muted">
            面板默认在您<strong>尚未绑定自有域名</strong>时，自动向 <strong>Let&apos;s Encrypt</strong> 申请免费的
            <strong>公网 IP 正规 CA 证书</strong>（约 6.7 天有效、后台自动无感续签），将订阅拉取链接升级为{' '}
            <code className="font-mono px-1 py-0.5 rounded m-card">https://公网IP:{status?.https_port || 12889}/s/…</code>，同时原生支持浏览器（Edge / Chrome / Safari）绿锁 HTTPS 安全访问管理面板与用户中心；一旦您日后在「证书管理」绑定了正式域名与证书，本 IP 证书会自动停用并无缝切换。
          </p>
          <div className="flex flex-wrap gap-2 pt-0.5">
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <Lock className="w-3 h-3" />
              防校园网 / 公共 Wi-Fi 明文嗅探节点表
            </span>
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <CheckCircle2 className="w-3 h-3" />
              iOS / Clash / sing-box 原生信任零配置
            </span>
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-teal-pill text-[11px] font-medium">
              <Server className="w-3 h-3" />
              复用现有面板端口 · 自动 307 强制升级 HTTPS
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
              <span>当前自动检测诊断结果</span>
              {lastCheckedLabel && (
                <span className="text-[10.5px] font-normal font-mono m-muted">({lastCheckedLabel})</span>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
              <span className="px-2 py-0.5 rounded-full m-card border m-border inline-flex items-center gap-1">
                <Globe className="w-3 h-3 m-muted" />
                IP: {status?.public_ip || '未检测到'}
              </span>
              {status?.https_port ? (
                <span className="px-2 py-0.5 rounded-full m-card border m-border">
                  订阅 HTTPS 端口: {status.https_port}
                </span>
              ) : null}
            </div>
          </div>

          <div className="p-3 rounded-xl m-amber-pill font-medium leading-relaxed" data-sub-ip-cert-error-msg="true">
            {status?.error_message || '自动申请公网 IP 证书未通过，请排查 80 端口可达性后点击下方检测。'}
          </div>

          {status?.port_80_owner && (
            <div className="flex items-center gap-2 text-[11px] m-muted">
              <Terminal className="w-3.5 h-3.5 shrink-0" />
              <span>
                80 端口当前占用进程：<code className="font-mono font-semibold">{status.port_80_owner}</code>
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
                {showRawDetail ? '收起原始技术日志' : '查看原始技术日志'}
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
          <div className="font-bold text-[13px]">可能情况与解决方案（配置完成后点击右下角「立即检测并自动签发」即可自动解除警告）</div>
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
                        当前命中原因
                      </span>
                    )}
                  </div>
                  <p className="m-muted leading-relaxed">{c.desc}</p>
                  <p className="leading-relaxed">
                    <strong className="font-semibold">解决方法：</strong>
                    {c.solution}
                  </p>
                  {c.command && (
                    <div className="flex items-center justify-between gap-2 px-3 py-1.5 rounded-xl m-card border m-border mt-1">
                      <code className="font-mono text-[11px] truncate">{c.command}</code>
                      <button
                        type="button"
                        onClick={() => handleCopy(c.command!, c.commandLabel || '命令')}
                        className="inline-flex items-center gap-1 px-2 py-0.5 rounded-lg m-subtle text-[10.5px] font-medium hover:opacity-80 cursor-pointer shrink-0"
                      >
                        <Copy className="w-3 h-3" />
                        复制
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
