import { tr } from '../../shared/language.ts'
import React, { useEffect, useMemo, useState } from 'react'
import { Check, Code2, Copy, Download, ExternalLink, Smartphone, Sparkles } from 'lucide-react'
import { apiFetch, copyToClipboard, downloadBlob } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { NodeSummary, ToastFn } from '../types'

interface ProbeIntegrationsCardProps {
  probeDomain?: string
  siteTitle?: string
  hasPassword?: boolean
  notify: ToastFn
}

function resolvePublicOrigin(probeDomain?: string): string {
  const dom = (probeDomain || '').trim()
  if (dom) {
    if (dom.startsWith('http://') || dom.startsWith('https://')) {
      return dom.replace(/\/+$/, '')
    }
    return `https://${dom.replace(/\/+$/, '')}`
  }
  return window.location.origin
}

function buildScriptableSource(origin: string, title: string): string {
  const cleanTitle = (title || 'Server Monitor').replace(/[\r\n]+/g, ' ').trim() || 'Server Monitor'
  const summaryURL = JSON.stringify(`${origin}/api/probe/summary`)
  const titleLiteral = JSON.stringify(cleanTitle)
  return `// ${cleanTitle} - iOS Scriptable Desktop Widget
// Paste into Scriptable App (https://scriptable.app) and add a Medium widget to your Home Screen.

const SUMMARY_URL = ${summaryURL};

function fmtSpeed(bps) {
  if (!bps || bps < 1024) return Math.round(bps || 0) + " B/s";
  const units = ["KB/s", "MB/s", "GB/s"];
  let v = bps / 1024, i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(1) + " " + units[i];
}

async function createWidget() {
  const w = new ListWidget();
  w.backgroundColor = new Color("#141923");
  w.setPadding(14, 16, 14, 16);

  try {
    const req = new Request(SUMMARY_URL);
    req.timeoutInterval = 8;
    const data = await req.loadJSON();

    const header = w.addStack();
    header.centerAlignContent();
    const titleTxt = header.addText(data.site_title || ${titleLiteral});
    titleTxt.textColor = new Color("#f1f5f9");
    titleTxt.font = Font.boldSystemFont(14);
    header.addSpacer();
    const badge = header.addText(data.online_count + "/" + data.total_count + " Online");
    badge.textColor = data.online_count === data.total_count ? new Color("#22c55e") : new Color("#f59e0b");
    badge.font = Font.semiboldMonospacedSystemFont(11);

    w.addSpacer(6);
    const bw = w.addText("UP " + fmtSpeed(data.total_up_bps) + "  |  DOWN " + fmtSpeed(data.total_down_bps));
    bw.textColor = new Color("#94a3b8");
    bw.font = Font.mediumMonospacedSystemFont(10.5);
    w.addSpacer(8);

    const list = (data.nodes || []).slice(0, 4);
    for (const n of list) {
      const row = w.addStack();
      row.centerAlignContent();
      const dot = row.addText(n.online ? "● " : "○ ");
      dot.textColor = n.online ? new Color("#22c55e") : new Color("#ef4444");
      dot.font = Font.systemFont(10);
      const name = row.addText(String(n.alias || "Server"));
      name.textColor = new Color("#e2e8f0");
      name.font = Font.mediumSystemFont(11.5);
      name.lineLimit = 1;
      row.addSpacer();
      const cpu = Number(n.cpu_percent ?? 0);
      const mem = Number(n.mem_percent ?? 0);
      const stat = row.addText("CPU " + (Number.isFinite(cpu) ? cpu.toFixed(0) : "0") + "%  RAM " + (Number.isFinite(mem) ? mem.toFixed(0) : "0") + "%");
      stat.textColor = new Color("#cbd5e1");
      stat.font = Font.regularMonospacedSystemFont(10.5);
      w.addSpacer(3);
    }
  } catch (err) {
    const t = w.addText("Unable to load monitor summary");
    t.textColor = new Color("#f87171");
    t.font = Font.mediumSystemFont(12);
  }
  return w;
}

const widget = await createWidget();
if (config.runsInWidget) {
  Script.setWidget(widget);
} else {
  await widget.presentMedium();
}
Script.complete();
`
}

export const ProbeIntegrationsCard: React.FC<ProbeIntegrationsCardProps> = ({
  probeDomain,
  siteTitle,
  hasPassword = false,
  notify,
}) => {
  const [nodes, setNodes] = useState<NodeSummary[]>([])
  const [selectedNodeId, setSelectedNodeId] = useState<string>('')
  const [copiedKey, setCopiedKey] = useState<string>('')
  const [showScript, setShowScript] = useState(false)

  useEffect(() => {
    apiFetch<NodeSummary[]>('./api/nodes')
      .then((list) => {
        const pub = (list || []).filter((n) => n.public_visible)
        setNodes(pub)
        if (pub.length > 0) setSelectedNodeId(String(pub[0].id))
      })
      .catch(() => {})
  }, [])

  const publicOrigin = useMemo(() => resolvePublicOrigin(probeDomain), [probeDomain])
  const selectedNode = useMemo(
    () => nodes.find((n) => String(n.id) === selectedNodeId) || nodes[0] || null,
    [nodes, selectedNodeId],
  )

  const badgePath = selectedNode ? `/api/probe/badge/${selectedNode.id}.svg` : ''
  const badgeFullURL = badgePath ? `${publicOrigin}${badgePath}` : ''
  const summaryFullURL = `${publicOrigin}/api/probe/summary`
  const manifestFullURL = `${publicOrigin}/manifest.webmanifest`
  const mdSnippet = badgeFullURL ? `![${selectedNode?.name || 'Server'} Status](${badgeFullURL})` : ''
  const htmlSnippet = badgeFullURL ? `<img src="${badgeFullURL}" alt="${selectedNode?.name || 'Server'} Status" />` : ''
  const scriptableCode = useMemo(
    () => buildScriptableSource(publicOrigin, siteTitle || 'Server Monitor'),
    [publicOrigin, siteTitle],
  )

  const copyVal = async (key: string, text: string, label: string) => {
    if (!text) return
    const ok = await copyToClipboard(text)
    if (!ok) {
      notify(tr('复制失败，请手动选中复制', 'Copy failed. Select the text and copy it manually.'), 'err')
      return
    }
    setCopiedKey(key)
    notify(tr('已复制 {0}', 'Copied {0}', label))
    window.setTimeout(() => setCopiedKey(''), 1800)
  }

  const downloadScriptable = () => {
    const ok = downloadBlob(scriptableCode, 'server-monitor-widget.js', 'application/javascript;charset=utf-8')
    if (!ok) return notify(tr('无法下载小组件脚本，请重试', 'Couldn\'t download the widget script. Try again.'), 'err')
    notify(tr('已发起 iOS Scriptable 小组件脚本下载', 'iOS Scriptable widget download started'))
  }

  return (
    <div className="m-card p-6 space-y-5" data-probe-integrations="true">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="text-sm font-bold flex items-center gap-2">
            <Sparkles className="w-4 h-4" style={{ color: 'var(--m-teal)' }} />
            <span>{tr('状态徽章 SVG、脱敏摘要 API、PWA 移动端 & iOS 桌面小组件', 'SVG status badges, public summary API, mobile web app and iOS widget')}</span>
          </div>
          <div className="text-xs m-muted mt-0.5">
            {tr('所有公开端点严格脱敏（绝不暴露服务器 IP、代理端口或内部备注），可直接嵌入个人博客、GitHub README 或手机桌面小组件。', 'Public endpoints omit server IPs, proxy ports and internal notes. Embed them on a blog, in a GitHub README or in a phone widget.')}
          </div>
          {hasPassword && (
            <div className="text-[11px] mt-1.5" style={{ color: 'var(--m-amber)' }}>
              {tr('提示：当前探针已启用访问口令，未携带口令 Cookie 的外部调用（如 GitHub README 徽章或 Scriptable 小组件）将无法直接拉取脱敏数据。', 'The status page requires a passcode. External clients without its session cookie, including GitHub badges and Scriptable widgets, can\'t fetch the public data.')}
            </div>
          )}
        </div>
        <a
          href={`${publicOrigin}/`}
          target="_blank"
          rel="noreferrer"
          className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-subtle border m-border text-xs font-medium hover:opacity-85"
        >
          <ExternalLink className="w-3.5 h-3.5" />
          <span>{tr('打开公共探针', 'Open public status page')}</span>
        </a>
      </div>

      {/* 1. SVG Status Badge Preview & Embed Snippets */}
      <div className="p-4 rounded-2xl m-subtle border m-border space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="font-semibold text-xs flex items-center gap-1.5">
            <Code2 className="w-3.5 h-3.5" style={{ color: 'var(--m-cocoa)' }} />
            <span>{tr('实时 SVG 状态徽章（支持 README / 博客挂载）', 'Live SVG status badge for READMEs and blogs')}</span>
          </div>
          {nodes.length > 0 && (
            <SkinSelect
              value={selectedNodeId || String(nodes[0].id)}
              onChange={setSelectedNodeId}
              options={nodes.map((n) => ({ value: String(n.id), label: `${n.name} (#${n.id})` }))}
              className="w-52"
              testId="badge-node-select"
            />
          )}
        </div>

        <div className="flex flex-wrap items-center gap-3 p-3 rounded-xl m-card border m-border">
          <span className="text-[11px] m-muted">{tr('实时预览：', 'Live preview:')}</span>
          {selectedNode ? (
            <>
              <img
                src={badgePath}
                alt="Live Status Badge Preview"
                data-badge-preview="true"
                className="h-[22px] block"
              />
              <code className="text-[11px] font-mono m-muted truncate ml-auto">{badgeFullURL}</code>
            </>
          ) : (
            <span className="text-[11px] m-muted">{tr('暂无公开可见的服务器节点，请在「服务器管理」中添加并开启探针可见后自动生成徽章', 'No public servers yet. Enable status page visibility under Servers to generate badges.')}</span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={!selectedNode}
            onClick={() => copyVal('badge-url', badgeFullURL, tr('SVG 徽章链接', 'SVG badge URL'))}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer hover:opacity-85 disabled:opacity-45"
          >
            {copiedKey === 'badge-url' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
            <span>{tr('复制 SVG 链接', 'Copy SVG URL')}</span>
          </button>
          <button
            type="button"
            disabled={!selectedNode}
            onClick={() => copyVal('badge-md', mdSnippet, tr('Markdown 代码', 'Markdown code'))}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer hover:opacity-85 disabled:opacity-45"
          >
            {copiedKey === 'badge-md' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
            <span>{tr('复制 Markdown', 'Copy Markdown')}</span>
          </button>
          <button
            type="button"
            disabled={!selectedNode}
            onClick={() => copyVal('badge-html', htmlSnippet, tr('HTML 代码', 'HTML code'))}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer hover:opacity-85 disabled:opacity-45"
          >
            {copiedKey === 'badge-html' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
            <span>{tr('复制 HTML', 'Copy HTML')}</span>
          </button>
        </div>
      </div>

      {/* 2. Summary JSON API + PWA Manifest + iOS Scriptable Generator */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-3.5">
        <div className="p-4 rounded-2xl m-subtle border m-border space-y-2.5">
          <div className="font-semibold text-xs">{tr('脱敏摘要 API & PWA 移动应用清单', 'Public summary API and web app manifest')}</div>
          <div className="space-y-2 text-[11px]">
            <div className="flex items-center justify-between gap-2 p-2.5 rounded-xl m-card border m-border">
              <div className="min-w-0">
                <div className="m-muted text-[10px]">{tr('轻量摘要 JSON (适配 Raycast / 第三方监控)', 'Compact JSON summary for Raycast and external monitoring')}</div>
                <div className="font-mono truncate">{summaryFullURL}</div>
              </div>
              <button
                type="button"
                onClick={() => copyVal('summary-url', summaryFullURL, tr('摘要 API 地址', 'Summary API URL'))}
                className="p-1.5 rounded-lg m-subtle cursor-pointer shrink-0"
                title={tr('复制链接', 'Copy link')}
              >
                {copiedKey === 'summary-url' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
              </button>
            </div>
            <div className="flex items-center justify-between gap-2 p-2.5 rounded-xl m-card border m-border">
              <div className="min-w-0">
                <div className="m-muted text-[10px]">{tr('PWA Web App Manifest (手机浏览器可添加到主屏幕)', 'PWA manifest (add to your home screen from a mobile browser)')}</div>
                <div className="font-mono truncate">{manifestFullURL}</div>
              </div>
              <button
                type="button"
                onClick={() => copyVal('manifest-url', manifestFullURL, tr('PWA 清单地址', 'PWA manifest URL'))}
                className="p-1.5 rounded-lg m-subtle cursor-pointer shrink-0"
                title={tr('复制链接', 'Copy link')}
              >
                {copiedKey === 'manifest-url' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
              </button>
            </div>
          </div>
        </div>

        <div className="p-4 rounded-2xl m-subtle border m-border flex flex-col justify-between gap-3">
          <div className="space-y-1">
            <div className="font-semibold text-xs flex items-center gap-1.5">
              <Smartphone className="w-3.5 h-3.5" style={{ color: 'var(--m-rose)' }} />
              <span>{tr('iOS Scriptable 桌面小组件一键生成', 'Create an iOS Scriptable widget')}</span>
            </div>
            <div className="text-[11px] m-muted leading-relaxed">
              {tr('已自动填入当前探针脱敏摘要接口，在 iPhone 安装免费 App「Scriptable」后新建脚本粘贴即可在主屏幕实时查看节点在线率、带宽与负载。', 'The public summary URL is already included. Install the free Scriptable app on your iPhone, create a script and paste this code to see server availability, bandwidth and load on your home screen.')}
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              data-copy-scriptable="true"
              onClick={() => copyVal('scriptable', scriptableCode, tr('iOS Scriptable 脚本', 'iOS Scriptable script'))}
              className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-xl m-cocoa text-xs font-medium cursor-pointer"
            >
              {copiedKey === 'scriptable' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
              <span>{tr('复制 Scriptable 脚本', 'Copy Scriptable code')}</span>
            </button>
            <button
              type="button"
              onClick={downloadScriptable}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer hover:opacity-85"
            >
              <Download className="w-3.5 h-3.5" />
              <span>{tr('下载 .js', 'Download .js')}</span>
            </button>
            <button
              type="button"
              onClick={() => setShowScript((v) => !v)}
              className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-xl m-card border m-border text-xs cursor-pointer hover:opacity-85 ml-auto"
            >
              <span>{showScript ? tr('收起代码', 'Hide code') : tr('预览脚本', 'Preview script')}</span>
            </button>
          </div>
        </div>
      </div>

      {showScript && (
        <pre className="p-4 rounded-2xl bg-[#161b24] text-[#e6edf5] text-[11px] font-mono overflow-x-auto max-h-64 skin-dark-scroll">
          {scriptableCode}
        </pre>
      )}
    </div>
  )
}
