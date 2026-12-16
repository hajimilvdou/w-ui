import { tr } from '../../../shared/language.ts'
import React, { useState } from 'react'
import { Plus, Trash2, X } from 'lucide-react'
import { SkinSelect } from '@shared/SkinSelect'
import { NodeSummary, ToastFn } from '../../types'
import { billingNumber, nodeBillingDraft, nodeBillingFields, type NodeDraft } from '../nodeBilling'
import { changedFields } from '../planLimits'
import { customTargetFields, readCustomTargets, type CustomTargetRow } from './customTargets'
import { createServer, saveServerChange, type CreatedServer } from './serverList'

const CF_DUALSTACK_TEMPLATE: CustomTargetRow[] = [
  { name: tr('河南电信', 'Henan Telecom'), host_port: 'ha-ct-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('河南联通', 'Henan Unicom'), host_port: 'ha-cu-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('河南移动', 'Henan Mobile'), host_port: 'ha-cm-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('广东电信', 'Guangdong Telecom'), host_port: 'gd-ct-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('广东联通', 'Guangdong Unicom'), host_port: 'gd-cu-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('广东移动', 'Guangdong Mobile'), host_port: 'gd-cm-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: tr('BGP 综合', 'BGP mix'), host_port: 'ip.zstaticcdn.com:443', probe_type: 'tcping' },
]

export const ServerFormModal: React.FC<{
  existing: NodeSummary | null
  notify: ToastFn
  onClose: () => void
  onSaved: (result: { created: CreatedServer } | { update: (rows: NodeSummary[]) => NodeSummary[] }) => void
}> = ({ existing, notify, onClose, onSaved }) => {
  const initialTags = (() => {
    try {
      const arr = JSON.parse(existing?.tags_json || '[]')
      return Array.isArray(arr) ? arr.join(', ') : ''
    } catch {
      return ''
    }
  })()

  const [initialCustomTargets] = useState(() => readCustomTargets(existing?.custom_targets_json))
  const [customTargets, setCustomTargets] = useState(initialCustomTargets)

  const [name, setName] = useState(existing?.name || '')
  const [groupName, setGroupName] = useState(existing?.group_name || 'Default')
  const [region, setRegion] = useState(existing?.region_code || 'AUTO')
  const [remark, setRemark] = useState(existing?.remark || '')
  const [monitorOnly, setMonitorOnly] = useState(!!existing?.monitor_only)
  const [publicHost, setPublicHost] = useState(existing?.public_host || '')
  const [ipv4, setIpv4] = useState(existing?.public_ipv4 || '')
  const [ipv6, setIpv6] = useState(existing?.public_ipv6 || '')
  const [mult, setMult] = useState(String(existing?.traffic_multiplier ?? 1))
  const [initialBilling] = useState(() => nodeBillingDraft(existing))
  const [billing, setBilling] = useState(initialBilling)
  const patchBilling = (patch: Partial<NodeDraft>) => setBilling(prev => ({ ...prev, ...patch }))
  const { quotaValue, calcMode, offsetRxGB, offsetTxGB, nic, currency, amount, cycle, expireDate, autoRenew, resetDay } = billing
  const [telemetrySec, setTelemetrySec] = useState(String(existing?.telemetry_sec || 0))
  const [reportSec, setReportSec] = useState(String(existing?.report_sec || 0))
  const [pingMode, setPingMode] = useState(existing?.ping_mode || '')
  const [tagsText, setTagsText] = useState(initialTags)
  const [pubVisible, setPubVisible] = useState(existing ? existing.public_visible : true)
  const [saving, setSaving] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!name.trim()) {
      notify(tr('请输入服务器名称', 'Enter a server name'), 'err')
      return
    }
    if (saving) return
    let billingFields: Partial<NodeSummary>
    let targetFields: Pick<NodeSummary, 'custom_targets_json'>
    try {
      targetFields = customTargetFields(customTargets, initialCustomTargets)
      billingFields = nodeBillingFields(billing, existing ? initialBilling : undefined)
      if (!existing || mult !== String(existing.traffic_multiplier ?? 1)) {
        billingFields.traffic_multiplier = billingNumber(mult, tr('计费倍率', 'Billing multiplier'))
      }
    } catch (err: any) {
      notify(err.message, 'err')
      return
    }
    const parsedTags = tagsText
      .split(/[,，]+/)
      .map((s) => s.trim())
      .filter(Boolean)
    const payload: Record<string, unknown> = {
      name: name.trim(),
      group_name: groupName.trim() || 'Default',
      region_code: region,
      remark: remark.trim(),
      monitor_only: monitorOnly,
      ...billingFields,
      telemetry_sec: Number(telemetrySec) || 0,
      report_sec: Number(reportSec) || 0,
      ping_mode: pingMode,
      ...targetFields,
      tags_json: JSON.stringify(parsedTags),
      public_visible: pubVisible,
    }
    if (!monitorOnly) {
      payload.public_host = publicHost.trim()
      payload.public_ipv4 = ipv4.trim()
      payload.public_ipv6 = ipv6.trim()
      const ipChanged =
        !existing ||
        ipv4.trim() !== (existing.public_ipv4 || '') ||
        ipv6.trim() !== (existing.public_ipv6 || '')
      if (ipChanged) {
        payload.has_ipv4 = ipv4.trim() !== '' || ipv6.trim() === ''
        payload.has_ipv6 = ipv6.trim() !== ''
      }
    }
    setSaving(true)
    try {
      if (existing) {
        if (tagsText === initialTags) delete payload.tags_json
        const fields = changedFields(payload, {
          ...existing,
          group_name: existing.group_name || 'Default',
          region_code: existing.region_code || 'AUTO',
        })
        if (!Object.keys(fields).length) {
          notify(tr('当前服务器没有待保存的修改', 'No pending changes for this server'))
          return
        }
        const update = await saveServerChange(existing.id, fields)
        notify(tr('服务器配置已保存', 'Server settings saved'))
        onSaved({ update })
      } else {
        onSaved({ created: await createServer(payload) })
      }
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="fixed inset-0 z-50 bg-black/45 backdrop-blur-sm flex items-center justify-center p-4">
      <form
        inert={saving}
        onSubmit={submit}
        data-server-form="true"
        className="m-card w-full max-w-3xl p-6 space-y-5 text-[13px] max-h-[90vh] overflow-y-auto no-scrollbar"
      >
        <div className="flex items-center justify-between">
          <div className="text-base font-bold">{existing ? tr('编辑服务器与探针配置 · {0}', 'Edit server and monitor · {0}', existing.name) : tr('添加纳管服务器', 'Add managed server')}</div>
          <button type="button" onClick={onClose} className="p-1.5 m-muted cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Node Operation Mode: Full Node vs Pure Monitor-Only Agent */}
        {!existing?.is_standalone && (
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <button
              type="button"
              onClick={() => setMonitorOnly(false)}
              className={`p-3 rounded-2xl border text-left transition cursor-pointer ${
                !monitorOnly ? 'm-subtle border-[var(--m-cocoa)]' : 'm-border opacity-75 hover:opacity-100'
              }`}
            >
              <div className="font-semibold text-xs">{tr('完整纳管节点（代理核心 + 探针）', 'Fully managed (proxy core + monitoring)')}</div>
              <div className="text-[11px] m-muted mt-0.5">{tr('支持下发入站协议、链式转发、用户流量计量与探针监控', 'Supports inbound protocols, chained forwarding, user traffic metering and monitoring')}</div>
            </button>
            <button
              type="button"
              data-monitor-only-toggle="true"
              onClick={() => setMonitorOnly(true)}
              className={`p-3 rounded-2xl border text-left transition cursor-pointer ${
                monitorOnly ? 'm-teal-pill border-[var(--m-teal)]' : 'm-border opacity-75 hover:opacity-100'
              }`}
            >
              <div className="font-semibold text-xs">{tr('纯监控轻量探针（Monitor-Only）', 'Monitoring only')}</div>
              <div className="text-[11px] opacity-80 mt-0.5">{tr('跳过代理核心启动，极低内存，适合 NAS、建站机或展示机', 'Skips the proxy core to save memory. Suitable for NAS devices, web hosts and public dashboards.')}</div>
            </button>
          </div>
        )}

        {/* Section 1: Basic Identity & Internal Remark */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block m-muted mb-1">{tr('主机名 / 展示名称 *', 'Host / display name *')}</label>
            <input className="m-input w-full" value={name} onChange={(e) => setName(e.target.value)} placeholder={tr('如: 日本东京-CN2', 'e.g. Tokyo-CN2')} />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('分组名称', 'Group name')}</label>
            <input className="m-input w-full" value={groupName} onChange={(e) => setGroupName(e.target.value)} />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('探针展示标签（逗号分隔，公开可见）', 'Public monitor tags (comma-separated)')}</label>
            <input className="m-input w-full" value={tagsText} onChange={(e) => setTagsText(e.target.value)} placeholder={tr('如: CN2 GIA, BGP', 'e.g. CN2 GIA, BGP')} />
          </div>
          <div>
            <label className="block m-muted mb-1">{tr('地区代码 CN/US/GB（支持自动获取）', 'Region code CN/US/GB (auto-detection supported)')}</label>
            <SkinSelect
              value={region}
              onChange={setRegion}
              options={[
                { value: 'AUTO', label: tr('AUTO（接入后自动识别地区）', 'AUTO (detect region on connection)') },
                ...['US', 'JP', 'HK', 'SG', 'TW', 'KR', 'DE', 'GB', 'FR', 'NL', 'CA', 'AU', 'CN', 'RU', 'SE', 'CH', 'TR', 'AE'].map((r) => ({
                  value: r,
                  label: r,
                })),
              ]}
              className="w-full"
              testId="server-region"
            />
          </div>
          <div className="sm:col-span-2">
            <label className="block m-muted mb-1">{tr('内部备注（仅在管理端显示，绝不暴露到公共探针）', 'Internal note (admins only, hidden from the public monitor)')}</label>
            <textarea
              rows={2}
              data-server-remark="true"
              className="m-input w-full resize-none"
              value={remark}
              onChange={(e) => setRemark(e.target.value)}
              placeholder={tr('可记录供应商后台地址、优惠码、续费提醒或机器用途...', 'Provider dashboard URL, discount code, renewal reminder or server purpose…')}
            />
          </div>
        </div>

        {/* Section 2: Billing, Quota & Network Addresses */}
        <div className="pt-3 border-t m-border space-y-3">
          <div className="text-xs font-bold m-muted">{tr('计费周期、月流量配额与双栈入口', 'Billing cycle, monthly quota and dual-stack entry')}</div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label className="block m-muted mb-1">{tr('币种', 'Currency')}</label>
              <SkinSelect
                value={currency}
                onChange={(currency) => patchBilling({ currency })}
                options={[
                  { value: 'USD', label: tr('$ 美元 (USD)', '$ US dollar (USD)') },
                  { value: 'CNY', label: tr('¥ 人民币 (CNY)', '¥ Chinese yuan (CNY)') },
                  { value: 'EUR', label: tr('€ 欧元 (EUR)', '€ Euro (EUR)') },
                  { value: 'GBP', label: tr('£ 英镑 (GBP)', '£ British pound (GBP)') },
                  { value: 'HKD', label: tr('HK$ 港币 (HKD)', 'HK$ Hong Kong dollar (HKD)') },
                  { value: 'JPY', label: tr('JP¥ 日元 (JPY)', 'JP¥ Japanese yen (JPY)') },
                  { value: 'TWD', label: tr('NT$ 台币 (TWD)', 'NT$ New Taiwan dollar (TWD)') },
                  { value: 'SGD', label: tr('S$ 新元 (SGD)', 'S$ Singapore dollar (SGD)') },
                  { value: 'AUD', label: tr('A$ 澳元 (AUD)', 'A$ Australian dollar (AUD)') },
                  { value: 'CAD', label: tr('C$ 加元 (CAD)', 'C$ Canadian dollar (CAD)') },
                ]}
                className="w-full"
                testId="server-currency"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('价格', 'Price')}</label>
              <input type="number" step="any" min={0} className="m-input w-full font-mono" value={amount} onChange={(e) => patchBilling({ amount: e.target.value })} />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('计费周期', 'Billing cycle')}</label>
              <SkinSelect
                value={cycle}
                onChange={(cycle) => patchBilling({ cycle })}
                options={[
                  { value: 'monthly', label: tr('月付', 'Monthly') },
                  { value: 'quarterly', label: tr('季付', 'Quarterly') },
                  { value: 'semiannual', label: tr('半年付', 'Every 6 months') },
                  { value: 'yearly', label: tr('年付', 'Yearly') },
                  { value: 'biennial', label: tr('两年付', 'Every 2 years') },
                  { value: 'triennial', label: tr('三年付', 'Every 3 years') },
                  { value: 'onetime', label: tr('永久买断', 'One-time purchase') },
                  { value: 'free', label: tr('免费', 'Free') },
                ]}
                className="w-full"
                testId="server-cycle"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('到期时间', 'Expires')}</label>
              <input
                type="date"
                disabled={cycle === 'onetime'}
                className="m-input w-full disabled:opacity-50"
                value={cycle === 'onetime' ? '' : expireDate}
                onChange={(e) => patchBilling({ expireDate: e.target.value })}
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('流量限制 (GB, 0=不限)', 'Traffic limit (GB, 0 = unlimited)')}</label>
              <input type="number" step="any" min={0} className="m-input w-full font-mono" value={quotaValue} onChange={(e) => patchBilling({ quotaValue: e.target.value })} />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('月流量计算类型', 'Monthly counting method')}</label>
              <SkinSelect
                value={calcMode}
                onChange={(calcMode) => patchBilling({ calcMode })}
                options={[
                  { value: 'both', label: tr('上行 + 下行', 'Upload + download') },
                  { value: 'up_only', label: tr('仅上行 (出站)', 'Upload only (outbound)') },
                  { value: 'down_only', label: tr('仅下行 (入站)', 'Download only (inbound)') },
                  { value: 'max', label: tr('取单向最大', 'Larger direction') },
                ]}
                className="w-full"
                testId="server-traffic-calc-mode"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('流量重置日 (1-28)', 'Quota reset day (1–28)')}</label>
              <input type="number" min={1} max={28} className="m-input w-full font-mono" value={resetDay} onChange={(e) => patchBilling({ resetDay: e.target.value })} />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('计费倍率', 'Billing multiplier')}</label>
              <input type="number" step="any" min={0} className="m-input w-full font-mono" value={mult} onChange={(e) => setMult(e.target.value)} />
            </div>
          </div>

          <label className="inline-flex items-center gap-2 px-3 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer">
            <input
              type="checkbox"
              disabled={cycle === 'onetime'}
              checked={cycle === 'onetime' ? false : autoRenew}
              onChange={(e) => patchBilling({ autoRenew: e.target.checked })}
            />
            <span>{tr('自动续费（到期后自动顺延周期天数与剩余价值）', 'Auto-renew (extend the cycle and update remaining value at expiry)')}</span>
          </label>

          {!monitorOnly && (
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div>
                <label className="block m-muted mb-1">{tr('优选域名 (可选)', 'Preferred domain (optional)')}</label>
                <input className="m-input w-full font-mono" value={publicHost} onChange={(e) => setPublicHost(e.target.value)} placeholder="jp.example.com" />
              </div>
              <div>
                <label className="block m-muted mb-1">{tr('公网 IPv4 (双栈入口)', 'Public IPv4 (dual-stack entry)')}</label>
                <input className="m-input w-full font-mono" value={ipv4} onChange={(e) => setIpv4(e.target.value)} placeholder={tr('留空自动上报', 'Leave blank for automatic reporting')} />
              </div>
              <div>
                <label className="block m-muted mb-1">{tr('公网 IPv6 (双栈入口)', 'Public IPv6 (dual-stack entry)')}</label>
                <input className="m-input w-full font-mono" value={ipv6} onChange={(e) => setIpv6(e.target.value)} placeholder={tr('留空自动上报', 'Leave blank for automatic reporting')} />
              </div>
            </div>
          )}
        </div>

        {/* Section 3: Probe Collection Cadence, Ping Mode, NIC & Traffic Offset Calibration */}
        <div className="pt-3 border-t m-border space-y-3">
          <div className="text-xs font-bold m-muted">{tr('探针采集频率、Ping 模式、统计网卡与流量校正', 'Monitor frequency, ping mode, network interface and traffic adjustments')}</div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label className="block m-muted mb-1">{tr('WSS 实时上报间隔', 'Live WSS report interval')}</label>
              <SkinSelect
                value={telemetrySec}
                onChange={setTelemetrySec}
                options={[
                  { value: '0', label: tr('跟随全局设置', 'Use global settings') },
                  { value: '1', label: tr('1 秒', '1 second') },
                  { value: '2', label: tr('2 秒', '2 seconds') },
                  { value: '3', label: tr('3 秒', '3 seconds') },
                  { value: '5', label: tr('5 秒', '5 seconds') },
                  { value: '10', label: tr('10 秒', '10 seconds') },
                ]}
                className="w-full"
                testId="server-telemetry-sec"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('流量账本上报间隔', 'Traffic report interval')}</label>
              <SkinSelect
                value={reportSec}
                onChange={setReportSec}
                options={[
                  { value: '0', label: tr('默认 (30 秒)', 'Default (30 seconds)') },
                  { value: '30', label: tr('30 秒', '30 seconds') },
                  { value: '60', label: tr('60 秒', '60 seconds') },
                  { value: '120', label: tr('120 秒', '120 seconds') },
                ]}
                className="w-full"
                testId="server-report-sec"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('Ping 模式覆盖', 'Ping mode override')}</label>
              <SkinSelect
                value={pingMode}
                onChange={setPingMode}
                options={[
                  { value: '', label: tr('跟随目标默认', 'Use target default') },
                  { value: 'tcping', label: tr('强制 TCP 模式', 'Force TCP') },
                  { value: 'icmp', label: tr('强制 ICMP 模式', 'Force ICMP') },
                ]}
                className="w-full"
                testId="server-ping-mode"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">{tr('统计网卡 (留空聚合)', 'Network interface (blank for all)')}</label>
              <input className="m-input w-full font-mono" value={nic} onChange={(e) => patchBilling({ nic: e.target.value })} placeholder="eth0" />
            </div>
            <div className="col-span-1 sm:col-span-2">
              <label className="block m-muted mb-1">{tr('下行流量校正偏移 (GB)', 'Download adjustment (GB)')}</label>
              <input type="number" step="any" className="m-input w-full font-mono" value={offsetRxGB} onChange={(e) => patchBilling({ offsetRxGB: e.target.value })} />
            </div>
            <div className="col-span-1 sm:col-span-2">
              <label className="block m-muted mb-1">{tr('上行流量校正偏移 (GB)', 'Upload adjustment (GB)')}</label>
              <input type="number" step="any" className="m-input w-full font-mono" value={offsetTxGB} onChange={(e) => patchBilling({ offsetTxGB: e.target.value })} />
            </div>
          </div>
        </div>

        {/* Section 4: Optional Per-Server Custom Latency Targets Override (CF-Server-Monitor Parity) */}
        <div className="pt-3 border-t m-border space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-xs font-bold">{tr('节点专属延迟监测目标（移除全部线路后继承全局设置）', 'Node latency targets (remove all routes to use global settings)')}</div>
              <div className="text-[11px] m-muted">{tr('支持为单台机器自定义三网/BGP 测试地址，格式支持 host[:port] 或 [IPv6]:port。', 'Set test addresses for individual carriers or BGP on this server. Use host[:port] or [IPv6]:port.')}</div>
            </div>
            {customTargets === null ? (
              <div role="alert" className="text-xs text-red-500">
                {tr('原线路配置无法完整读取。保存其他设置时会保留原配置。', 'Couldn\'t read all route settings. Saving other changes will preserve the original routes.')}
                <button type="button" className="ml-2 underline cursor-pointer" onClick={() => setCustomTargets([])}>
                  {tr('重置线路并重新编辑', 'Reset and edit routes')}
                </button>
              </div>
            ) : (
              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => setCustomTargets([...CF_DUALSTACK_TEMPLATE])}
                  className="px-2.5 py-1 rounded-lg m-subtle border m-border text-[11px] cursor-pointer hover:opacity-85"
                >
                  {tr('填入 CF 双栈模板', 'Use Cloudflare dual-stack preset')}
                </button>
                <button
                  type="button"
                  onClick={() => setCustomTargets([...customTargets, { name: '', host_port: '', probe_type: 'tcping' }])}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-cocoa text-[11px] font-medium cursor-pointer"
                >
                  <Plus className="w-3 h-3" />
                  {tr('添加线路', 'Add route')}
                </button>
                {customTargets.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setCustomTargets([])}
                    className="px-2.5 py-1 rounded-lg text-red-500 border border-red-500/30 text-[11px] cursor-pointer"
                  >
                    {tr('清空继承全局', 'Clear and use global settings')}
                  </button>
                )}
              </div>
            )}
          </div>

          {customTargets && customTargets.length > 0 && (
            <div className="space-y-2 p-3 rounded-2xl m-subtle border m-border">
              {customTargets.map((row, i) => (
                <div key={i} className="grid grid-cols-12 gap-2 items-center">
                  <input
                    className="col-span-3 m-input text-xs"
                    placeholder={tr('线路名 (如 河南电信)', 'Route name (e.g. Henan Telecom)')}
                    value={row.name}
                    onChange={(e) => {
                      const next = [...customTargets]
                      next[i] = { ...next[i], name: e.target.value }
                      setCustomTargets(next)
                    }}
                  />
                  <div className="col-span-3">
                    <SkinSelect
                      value={row.probe_type}
                      onChange={(v) => {
                        const next = [...customTargets]
                        next[i] = { ...next[i], probe_type: v === 'icmp' ? 'icmp' : 'tcping' }
                        setCustomTargets(next)
                      }}
                      options={[
                        { value: 'tcping', label: 'TCP' },
                        { value: 'icmp', label: 'ICMP' },
                      ]}
                      className="w-full"
                      testId={`custom-target-type-${i}`}
                    />
                  </div>
                  <input
                    className="col-span-5 m-input font-mono text-xs"
                    placeholder="host[:port] / [IPv6]:port"
                    value={row.host_port}
                    onChange={(e) => {
                      const next = [...customTargets]
                      next[i] = { ...next[i], host_port: e.target.value }
                      setCustomTargets(next)
                    }}
                  />
                  <button
                    type="button"
                    onClick={() => setCustomTargets(customTargets.filter((_, idx) => idx !== i))}
                    className="col-span-1 p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 flex justify-center cursor-pointer"
                    title={tr('移除线路', 'Removed routes')}
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>

        <label className="flex items-center gap-2 pt-1 cursor-pointer">
          <input type="checkbox" checked={pubVisible} onChange={(e) => setPubVisible(e.target.checked)} />
          <span>{tr('在公共探针页面 (/) 显示此服务器状态卡片', 'Show this server on the public monitor page (/)')}</span>
        </label>

        <div className="flex justify-end gap-2 pt-2">
          <button type="button" onClick={onClose} className="px-4 py-1.5 rounded-xl m-subtle cursor-pointer">
            {tr('取消', 'Cancel')}
          </button>
          <button type="submit" disabled={saving} className="px-5 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer">
            {saving ? tr('保存中...', 'Saving…') : existing ? tr('保存更改', 'Save changes') : tr('创建并生成安装命令', 'Create and generate installation command')}
          </button>
        </div>
      </form>
    </div>
  )
}
