import React, { useState } from 'react'
import { Plus, Trash2, X } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { SkinSelect } from '@shared/SkinSelect'
import { NodeSummary, ToastFn } from '../../types'

interface CustomTargetRow {
  target_id?: number
  name: string
  host_port: string
  probe_type: 'tcping' | 'icmp'
  interval_sec?: number
}

const CF_DUALSTACK_TEMPLATE: CustomTargetRow[] = [
  { name: '河南电信', host_port: 'ha-ct-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: '河南联通', host_port: 'ha-cu-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: '河南移动', host_port: 'ha-cm-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: '广东电信', host_port: 'gd-ct-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: '广东联通', host_port: 'gd-cu-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: '广东移动', host_port: 'gd-cm-dualstack.ip.zstaticcdn.com:443', probe_type: 'tcping' },
  { name: 'BGP 综合', host_port: 'ip.zstaticcdn.com:443', probe_type: 'tcping' },
]

export const ServerFormModal: React.FC<{
  existing: NodeSummary | null
  notify: ToastFn
  onClose: () => void
  onSaved: (createdRes?: any) => void
}> = ({ existing, notify, onClose, onSaved }) => {
  const initialTags = (() => {
    try {
      const arr = JSON.parse(existing?.tags_json || '[]')
      return Array.isArray(arr) ? arr.join(', ') : ''
    } catch {
      return ''
    }
  })()

  const initialCustomTargets = ((): CustomTargetRow[] => {
    try {
      const raw = existing?.custom_targets_json?.trim()
      if (!raw) return []
      const arr = JSON.parse(raw)
      if (!Array.isArray(arr)) return []
      return arr
        .filter((x: any) => x && (x.name || x.host_port))
        .map((x: any) => {
          const targetId = Number(x.target_id)
          const intervalSec = Number(x.interval_sec)
          return {
            ...(Number.isInteger(targetId) && targetId > 0 ? { target_id: targetId } : {}),
            name: String(x.name || ''),
            host_port: String(x.host_port || ''),
            probe_type: x.probe_type === 'icmp' ? 'icmp' : 'tcping',
            ...(Number.isInteger(intervalSec) && intervalSec > 0 ? { interval_sec: intervalSec } : {}),
          }
        })
    } catch {
      return []
    }
  })()

  const [name, setName] = useState(existing?.name || '')
  const [groupName, setGroupName] = useState(existing?.group_name || 'Default')
  const [region, setRegion] = useState(existing?.region_code || 'AUTO')
  const [remark, setRemark] = useState(existing?.remark || '')
  const [monitorOnly, setMonitorOnly] = useState(!!existing?.monitor_only)
  const [publicHost, setPublicHost] = useState(existing?.public_host || '')
  const [ipv4, setIpv4] = useState(existing?.public_ipv4 || '')
  const [ipv6, setIpv6] = useState(existing?.public_ipv6 || '')
  const [mult, setMult] = useState(existing?.traffic_multiplier ?? 1.0)
  const [quotaGB, setQuotaGB] = useState(existing ? Math.round((existing.monthly_quota_bytes || 0) / 1073741824) : 1000)
  const [calcMode, setCalcMode] = useState(existing?.traffic_calc_mode || 'both')
  const [offsetRxGB, setOffsetRxGB] = useState(existing ? Number(((existing.traffic_offset_rx || 0) / 1073741824).toFixed(2)) : 0)
  const [offsetTxGB, setOffsetTxGB] = useState(existing ? Number(((existing.traffic_offset_tx || 0) / 1073741824).toFixed(2)) : 0)
  const [nicInterface, setNicInterface] = useState(existing?.nic_interface || '')
  const [telemetrySec, setTelemetrySec] = useState(String(existing?.telemetry_sec || 0))
  const [reportSec, setReportSec] = useState(String(existing?.report_sec || 0))
  const [pingMode, setPingMode] = useState(existing?.ping_mode || '')
  const [customTargets, setCustomTargets] = useState<CustomTargetRow[]>(initialCustomTargets)
  const [tagsText, setTagsText] = useState(initialTags)
  const [resetDay, setResetDay] = useState(existing?.quota_reset_day || 1)
  const [currency, setCurrency] = useState(existing?.billing_currency || 'USD')
  const [amount, setAmount] = useState(existing?.billing_amount || 0)
  const [cycle, setCycle] = useState(existing?.billing_cycle || 'monthly')
  const [expireDate, setExpireDate] = useState(existing?.billing_expire_at ? existing.billing_expire_at.slice(0, 10) : '')
  const [autoRenew, setAutoRenew] = useState(!!existing?.billing_auto_renew)
  const [pubVisible, setPubVisible] = useState(existing ? existing.public_visible : true)
  const [saving, setSaving] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!name.trim()) {
      notify('请输入服务器名称', 'err')
      return
    }
    let expireISO: string | null = null
    if (cycle !== 'onetime' && expireDate.trim()) {
      const parsedDate = new Date(expireDate.trim())
      if (Number.isNaN(parsedDate.getTime())) {
        notify('到期日期格式无效，请重新选择', 'err')
        return
      }
      expireISO = parsedDate.toISOString()
    }
    setSaving(true)
    const parsedTags = tagsText
      .split(/[,，]+/)
      .map((s) => s.trim())
      .filter(Boolean)
    const validCustom = customTargets
      .map((t) => ({
        ...(Number.isInteger(t.target_id) && (t.target_id as number) > 0 ? { target_id: t.target_id } : {}),
        name: t.name.trim(),
        host_port: t.host_port.trim(),
        probe_type: t.probe_type === 'icmp' ? 'icmp' : 'tcping',
        ...(Number.isInteger(t.interval_sec) && (t.interval_sec as number) > 0 ? { interval_sec: t.interval_sec } : {}),
      }))
      .filter((t) => t.name && t.host_port)
    const parsedMult = Number(mult)
    const payload: Record<string, any> = {
      name: name.trim(),
      group_name: groupName.trim() || 'Default',
      region_code: region,
      remark: remark.trim(),
      monitor_only: monitorOnly,
      nic_interface: nicInterface.trim(),
      telemetry_sec: Number(telemetrySec) || 0,
      report_sec: Number(reportSec) || 0,
      ping_mode: pingMode,
      custom_targets_json: validCustom.length > 0 ? JSON.stringify(validCustom) : '',
      traffic_multiplier: Number.isFinite(parsedMult) && parsedMult >= 0 ? parsedMult : 1.0,
      monthly_quota_bytes: quotaGB > 0 ? Math.round(quotaGB * 1073741824) : 0,
      traffic_calc_mode: calcMode,
      traffic_offset_rx: Math.round((Number(offsetRxGB) || 0) * 1073741824),
      traffic_offset_tx: Math.round((Number(offsetTxGB) || 0) * 1073741824),
      quota_reset_day: Number(resetDay) || 1,
      billing_currency: currency,
      billing_amount: Number(amount) || 0,
      billing_cycle: cycle,
      billing_expire_at: expireISO,
      billing_auto_renew: cycle === 'onetime' ? false : autoRenew,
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
    try {
      if (existing) {
        await apiFetch(`./api/nodes/${existing.id}`, {
          method: 'PUT',
          body: JSON.stringify(payload),
        })
        notify('服务器与探针配置已更新并热同步')
        onSaved()
      } else {
        const res = await apiFetch('./api/nodes', {
          method: 'POST',
          body: JSON.stringify(payload),
        })
        onSaved(res)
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
        onSubmit={submit}
        data-server-form="true"
        className="m-card w-full max-w-3xl p-6 space-y-5 text-[13px] max-h-[90vh] overflow-y-auto no-scrollbar"
      >
        <div className="flex items-center justify-between">
          <div className="text-base font-bold">{existing ? `编辑服务器与探针配置 · ${existing.name}` : '添加纳管服务器'}</div>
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
              <div className="font-semibold text-xs">完整纳管节点（代理核心 + 探针）</div>
              <div className="text-[11px] m-muted mt-0.5">支持下发入站协议、链式转发、用户流量计量与探针监控</div>
            </button>
            <button
              type="button"
              data-monitor-only-toggle="true"
              onClick={() => setMonitorOnly(true)}
              className={`p-3 rounded-2xl border text-left transition cursor-pointer ${
                monitorOnly ? 'm-teal-pill border-[var(--m-teal)]' : 'm-border opacity-75 hover:opacity-100'
              }`}
            >
              <div className="font-semibold text-xs">纯监控轻量探针（Monitor-Only）</div>
              <div className="text-[11px] opacity-80 mt-0.5">跳过代理核心启动，极低内存，适合 NAS、建站机或展示机</div>
            </button>
          </div>
        )}

        {/* Section 1: Basic Identity & Internal Remark */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block m-muted mb-1">主机名 / 展示名称 *</label>
            <input className="m-input w-full" value={name} onChange={(e) => setName(e.target.value)} placeholder="如: 日本东京-CN2" />
          </div>
          <div>
            <label className="block m-muted mb-1">分组名称</label>
            <input className="m-input w-full" value={groupName} onChange={(e) => setGroupName(e.target.value)} />
          </div>
          <div>
            <label className="block m-muted mb-1">探针展示标签（逗号分隔，公开可见）</label>
            <input className="m-input w-full" value={tagsText} onChange={(e) => setTagsText(e.target.value)} placeholder="如: CN2 GIA, BGP" />
          </div>
          <div>
            <label className="block m-muted mb-1">地区代码 CN/US/GB（支持自动获取）</label>
            <SkinSelect
              value={region}
              onChange={setRegion}
              options={[
                { value: 'AUTO', label: 'AUTO（接入后自动识别地区）' },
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
            <label className="block m-muted mb-1">内部备注（仅在管理端显示，绝不暴露到公共探针）</label>
            <textarea
              rows={2}
              data-server-remark="true"
              className="m-input w-full resize-none"
              value={remark}
              onChange={(e) => setRemark(e.target.value)}
              placeholder="可记录供应商后台地址、优惠码、续费提醒或机器用途..."
            />
          </div>
        </div>

        {/* Section 2: Billing, Quota & Network Addresses */}
        <div className="pt-3 border-t m-border space-y-3">
          <div className="text-xs font-bold m-muted">计费周期、月流量配额与双栈入口</div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label className="block m-muted mb-1">币种</label>
              <SkinSelect
                value={currency}
                onChange={setCurrency}
                options={[
                  { value: 'USD', label: '$ 美元 (USD)' },
                  { value: 'CNY', label: '¥ 人民币 (CNY)' },
                  { value: 'EUR', label: '€ 欧元 (EUR)' },
                  { value: 'GBP', label: '£ 英镑 (GBP)' },
                  { value: 'HKD', label: 'HK$ 港币 (HKD)' },
                  { value: 'JPY', label: 'JP¥ 日元 (JPY)' },
                  { value: 'TWD', label: 'NT$ 台币 (TWD)' },
                  { value: 'SGD', label: 'S$ 新元 (SGD)' },
                  { value: 'AUD', label: 'A$ 澳元 (AUD)' },
                  { value: 'CAD', label: 'C$ 加元 (CAD)' },
                ]}
                className="w-full"
                testId="server-currency"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">价格</label>
              <input type="number" step="0.01" className="m-input w-full font-mono" value={amount} onChange={(e) => setAmount(Number(e.target.value))} />
            </div>
            <div>
              <label className="block m-muted mb-1">计费周期</label>
              <SkinSelect
                value={cycle}
                onChange={setCycle}
                options={[
                  { value: 'monthly', label: '月付' },
                  { value: 'quarterly', label: '季付' },
                  { value: 'semiannual', label: '半年付' },
                  { value: 'yearly', label: '年付' },
                  { value: 'biennial', label: '两年付' },
                  { value: 'triennial', label: '三年付' },
                  { value: 'onetime', label: '永久买断' },
                  { value: 'free', label: '免费' },
                ]}
                className="w-full"
                testId="server-cycle"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">到期时间</label>
              <input
                type="date"
                disabled={cycle === 'onetime'}
                className="m-input w-full disabled:opacity-50"
                value={cycle === 'onetime' ? '' : expireDate}
                onChange={(e) => setExpireDate(e.target.value)}
              />
            </div>
            <div>
              <label className="block m-muted mb-1">流量限制 (GB, 0=不限)</label>
              <input type="number" className="m-input w-full font-mono" value={quotaGB} onChange={(e) => setQuotaGB(Number(e.target.value))} />
            </div>
            <div>
              <label className="block m-muted mb-1">月流量计算类型</label>
              <SkinSelect
                value={calcMode}
                onChange={setCalcMode}
                options={[
                  { value: 'both', label: '上行 + 下行' },
                  { value: 'up_only', label: '仅上行 (出站)' },
                  { value: 'down_only', label: '仅下行 (入站)' },
                  { value: 'max', label: '取单向最大' },
                ]}
                className="w-full"
                testId="server-traffic-calc-mode"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">流量重置日 (1-28)</label>
              <input type="number" min={1} max={28} className="m-input w-full font-mono" value={resetDay} onChange={(e) => setResetDay(Number(e.target.value))} />
            </div>
            <div>
              <label className="block m-muted mb-1">计费倍率</label>
              <input type="number" step="0.1" className="m-input w-full font-mono" value={mult} onChange={(e) => setMult(Number(e.target.value))} />
            </div>
          </div>

          <label className="inline-flex items-center gap-2 px-3 py-1.5 rounded-xl m-subtle border m-border text-xs cursor-pointer">
            <input
              type="checkbox"
              disabled={cycle === 'onetime'}
              checked={cycle === 'onetime' ? false : autoRenew}
              onChange={(e) => setAutoRenew(e.target.checked)}
            />
            <span>自动续费（到期后自动顺延周期天数与剩余价值）</span>
          </label>

          {!monitorOnly && (
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div>
                <label className="block m-muted mb-1">优选域名 (可选)</label>
                <input className="m-input w-full font-mono" value={publicHost} onChange={(e) => setPublicHost(e.target.value)} placeholder="jp.example.com" />
              </div>
              <div>
                <label className="block m-muted mb-1">公网 IPv4 (双栈入口)</label>
                <input className="m-input w-full font-mono" value={ipv4} onChange={(e) => setIpv4(e.target.value)} placeholder="留空自动上报" />
              </div>
              <div>
                <label className="block m-muted mb-1">公网 IPv6 (双栈入口)</label>
                <input className="m-input w-full font-mono" value={ipv6} onChange={(e) => setIpv6(e.target.value)} placeholder="留空自动上报" />
              </div>
            </div>
          )}
        </div>

        {/* Section 3: Probe Collection Cadence, Ping Mode, NIC & Traffic Offset Calibration */}
        <div className="pt-3 border-t m-border space-y-3">
          <div className="text-xs font-bold m-muted">探针采集频率、Ping 模式、统计网卡与流量校正</div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
            <div>
              <label className="block m-muted mb-1">WSS 实时上报间隔</label>
              <SkinSelect
                value={telemetrySec}
                onChange={setTelemetrySec}
                options={[
                  { value: '0', label: '跟随全局设置' },
                  { value: '1', label: '1 秒' },
                  { value: '2', label: '2 秒' },
                  { value: '3', label: '3 秒' },
                  { value: '5', label: '5 秒' },
                  { value: '10', label: '10 秒' },
                ]}
                className="w-full"
                testId="server-telemetry-sec"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">流量账本上报间隔</label>
              <SkinSelect
                value={reportSec}
                onChange={setReportSec}
                options={[
                  { value: '0', label: '默认 (30 秒)' },
                  { value: '30', label: '30 秒' },
                  { value: '60', label: '60 秒' },
                  { value: '120', label: '120 秒' },
                ]}
                className="w-full"
                testId="server-report-sec"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">Ping 模式覆盖</label>
              <SkinSelect
                value={pingMode}
                onChange={setPingMode}
                options={[
                  { value: '', label: '跟随目标默认' },
                  { value: 'tcping', label: '强制 TCP 模式' },
                  { value: 'icmp', label: '强制 ICMP 模式' },
                ]}
                className="w-full"
                testId="server-ping-mode"
              />
            </div>
            <div>
              <label className="block m-muted mb-1">统计网卡 (留空聚合)</label>
              <input className="m-input w-full font-mono" value={nicInterface} onChange={(e) => setNicInterface(e.target.value)} placeholder="eth0" />
            </div>
            <div className="col-span-1 sm:col-span-2">
              <label className="block m-muted mb-1">下行流量校正偏移 (GB)</label>
              <input type="number" step="0.1" className="m-input w-full font-mono" value={offsetRxGB} onChange={(e) => setOffsetRxGB(Number(e.target.value))} />
            </div>
            <div className="col-span-1 sm:col-span-2">
              <label className="block m-muted mb-1">上行流量校正偏移 (GB)</label>
              <input type="number" step="0.1" className="m-input w-full font-mono" value={offsetTxGB} onChange={(e) => setOffsetTxGB(Number(e.target.value))} />
            </div>
          </div>
        </div>

        {/* Section 4: Optional Per-Server Custom Latency Targets Override (CF-Server-Monitor Parity) */}
        <div className="pt-3 border-t m-border space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-xs font-bold">节点专属延迟监测目标（可选，留空继承全局设置）</div>
              <div className="text-[11px] m-muted">支持为单台机器自定义三网/BGP 测试地址，格式支持 host[:port] 或 [IPv6]:port。</div>
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                onClick={() => setCustomTargets([...CF_DUALSTACK_TEMPLATE])}
                className="px-2.5 py-1 rounded-lg m-subtle border m-border text-[11px] cursor-pointer hover:opacity-85"
              >
                填入 CF 双栈模板
              </button>
              <button
                type="button"
                onClick={() => setCustomTargets((prev) => [...prev, { name: '', host_port: '', probe_type: 'tcping' }])}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg m-cocoa text-[11px] font-medium cursor-pointer"
              >
                <Plus className="w-3 h-3" />
                添加线路
              </button>
              {customTargets.length > 0 && (
                <button
                  type="button"
                  onClick={() => setCustomTargets([])}
                  className="px-2.5 py-1 rounded-lg text-red-500 border border-red-500/30 text-[11px] cursor-pointer"
                >
                  清空继承全局
                </button>
              )}
            </div>
          </div>

          {customTargets.length > 0 && (
            <div className="space-y-2 p-3 rounded-2xl m-subtle border m-border">
              {customTargets.map((row, i) => (
                <div key={i} className="grid grid-cols-12 gap-2 items-center">
                  <input
                    className="col-span-3 m-input text-xs"
                    placeholder="线路名 (如 河南电信)"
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
                    onClick={() => setCustomTargets((prev) => prev.filter((_, idx) => idx !== i))}
                    className="col-span-1 p-1.5 rounded-lg text-red-500 hover:bg-red-500/10 flex justify-center cursor-pointer"
                    title="移除线路"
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
          <span>在公共探针页面 (/) 显示此服务器状态卡片</span>
        </label>

        <div className="flex justify-end gap-2 pt-2">
          <button type="button" onClick={onClose} className="px-4 py-1.5 rounded-xl m-subtle cursor-pointer">
            取消
          </button>
          <button type="submit" disabled={saving} className="px-5 py-1.5 rounded-xl m-cocoa font-medium cursor-pointer">
            {saving ? '保存中...' : existing ? '保存更改' : '创建并生成安装命令'}
          </button>
        </div>
      </form>
    </div>
  )
}
