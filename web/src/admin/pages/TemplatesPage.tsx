import React, { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ExternalLink, Eye, FileCode2, Globe, Plus, Save, ShieldCheck, Trash2 } from 'lucide-react'
import { apiFetch } from '@shared/format'
import { useConfirm } from '@shared/ConfirmDialog'
import { SplitPaneSkeleton } from '@shared/PageSkeleton'
import { SkinSelect } from '@shared/SkinSelect'
import { clearSwrCache, fetchSwr, hasSwrCache, readSwrCache } from '@shared/swrCache'
import { CustomRuleProvider, GroupSpec, RuleSourceInfo, SubTemplateModel, ToastFn } from '../types'
import { groupReferences, nextTemplateName, renameGroup, ruleFormatSelection, schedulePreview, templateDraft, type TemplatePreview } from './templateContent'

const DEFAULT_GROUP: GroupSpec = {
  name: '自动测速',
  type: 'url-test',
  include_all: true,
  filter: '',
  exclude_filter: '',
  interval: 300,
  tolerance: 50,
}

const MIRROR_PRESETS = [
  { id: 'fastly_jsdelivr', label: 'Fastly jsDelivr 国内加速（推荐）' },
  { id: 'github_raw', label: 'GitHub Raw 官方直连' },
  { id: 'custom', label: '自定义 GitHub 反代前缀' },
]

const previewFamily = (family: string) => family === 'surge' || family === 'singbox' ? family : 'clash'

export const TemplatesPage: React.FC<{ notify: ToastFn }> = ({ notify }) => {
  const confirm = useConfirm()
  const cachedTemplates = readSwrCache<SubTemplateModel[]>('./api/templates')
  const firstCached = cachedTemplates && cachedTemplates.length > 0 ? cachedTemplates[0] : null
  const [list, setList] = useState<SubTemplateModel[]>(() => cachedTemplates || [])
  const [ruleSources, setRuleSources] = useState<RuleSourceInfo[]>(() => readSwrCache<RuleSourceInfo[]>('./api/templates/rule-sources') || [])
  const [loaded, setLoaded] = useState<boolean>(() => hasSwrCache('./api/templates'))
  const [selected, setSelected] = useState<SubTemplateModel | null>(() => firstCached)
  const [name, setName] = useState(() => firstCached?.Name || '')
  const [family, setFamily] = useState(() => firstCached?.ClientFamily || 'clash')
  const [ruleSource, setRuleSource] = useState(() => firstCached?.RuleSource || 'metacubex_official')
  const [cdnMirror, setCdnMirror] = useState(() => {
    const m = firstCached?.CDNMirror || 'fastly_jsdelivr'
    return m === 'fastly_jsdelivr' || m === 'github_raw' ? m : 'custom'
  })
  const [customMirror, setCustomMirror] = useState(() => {
    const m = firstCached?.CDNMirror || 'fastly_jsdelivr'
    return m === 'fastly_jsdelivr' || m === 'github_raw' ? '' : m
  })
  const [userVisible, setUserVisible] = useState(() => firstCached?.UserVisible ?? true)
  const [initialDraft] = useState(() => templateDraft(firstCached))
  const [groups, setGroups] = useState(initialDraft.groups)
  const [customRules, setCustomRules] = useState(initialDraft.customRules)
  const [rename, setRename] = useState<{ index: number; input: string } | null>(null)
  const [writing, setWriting] = useState<'save' | 'create' | 'delete' | null>(null)
  const [repairGroups, setRepairGroups] = useState(initialDraft.repairGroups)
  const [repairRules, setRepairRules] = useState(initialDraft.repairRules)
  const needsRepair = repairGroups !== null || repairRules !== null
  const [previewFmt, setPreviewFmt] = useState<'clash' | 'singbox' | 'surge'>(() => previewFamily(family))
  const [refresh, setRefresh] = useState(0)
  const [preview, setPreview] = useState<TemplatePreview | null>(null)
  const [previewError, setPreviewError] = useState('')

  const effectiveMirror = cdnMirror === 'custom' ? customMirror.trim() || 'fastly_jsdelivr' : cdnMirror

  // --- 读取或保存期间仍允许修改，晚到的列表只能更新导航，不能覆盖新草稿 ---
  const revision = useRef(0)
  const loadSequence = useRef(0)
  useLayoutEffect(() => {
    revision.current++
  }, [selected, name, family, ruleSource, cdnMirror, customMirror, userVisible, groups, customRules, repairGroups, repairRules, rename])

  const load = async (selectId?: number, expected = revision.current) => {
    const sequence = ++loadSequence.current
    try {
      const [ts, srcs] = await Promise.all([
        fetchSwr<SubTemplateModel[]>('./api/templates'),
        fetchSwr<RuleSourceInfo[]>('./api/templates/rule-sources'),
      ])
      if (sequence !== loadSequence.current) return
      const rows = ts || []
      setList(rows)
      setRuleSources(srcs || [])
      const target = rows.find((t) => t.ID === (selectId || selected?.ID)) || rows[0]
      if (target && expected === revision.current) pickTemplate(target)
    } catch (err: any) {
      if (sequence !== loadSequence.current || err?.name === 'AbortError') return
      notify(err.message, 'err')
    } finally {
      if (sequence === loadSequence.current) setLoaded(true)
    }
  }

  const pickTemplate = (t: SubTemplateModel) => {
    setRename(null)
    if (t.ID !== selected?.ID || t.ClientFamily !== family) setPreviewFmt(previewFamily(t.ClientFamily))
    setSelected(t)
    setName(t.Name)
    setFamily(t.ClientFamily || 'clash')
    setRuleSource(t.RuleSource || 'metacubex_official')
    const m = t.CDNMirror || 'fastly_jsdelivr'
    if (m === 'fastly_jsdelivr' || m === 'github_raw') {
      setCdnMirror(m)
      setCustomMirror('')
    } else {
      setCdnMirror('custom')
      setCustomMirror(m)
    }
    setUserVisible(t.UserVisible)
    const draft = templateDraft(t)
    setGroups(draft.groups)
    setCustomRules(draft.customRules)
    setRepairGroups(draft.repairGroups)
    setRepairRules(draft.repairRules)
  }

  const applyRepair = () => {
    const draft = templateDraft({
      GroupsSpecJSON: repairGroups ?? '[]',
      CustomRulesJSON: repairRules ?? '[]',
    })
    if (draft.repairGroups !== null || draft.repairRules !== null) {
      notify('请检查列表 JSON 中的组名、固定成员和规则目标，名称应为文本，固定成员应为文本数组', 'err')
      return
    }
    if (repairGroups !== null) setGroups(draft.groups)
    if (repairRules !== null) setCustomRules(draft.customRules)
    setRepairGroups(null)
    setRepairRules(null)
  }

  useEffect(() => {
    load()
    return () => { loadSequence.current++ }
  }, [])

  useEffect(() => {
    setPreview(null)
    setPreviewError('')
    if (!selected || needsRepair) return
    return schedulePreview(
      (signal) => apiFetch<TemplatePreview>('./api/templates/preview', {
        method: 'POST',
        signal,
        body: JSON.stringify({
          format: previewFmt,
          groups,
          rule_source: ruleSource,
          cdn_mirror: effectiveMirror,
          custom_rules: customRules,
        }),
      }),
      setPreview,
      setPreviewError,
    )
  }, [selected?.ID, needsRepair, previewFmt, ruleSource, effectiveMirror, groups, customRules, refresh])

  const createNew = async () => {
    if (writing) return
    const expected = revision.current
    setWriting('create')
    try {
      const names = new Set(list.map((item) => item.Name))
      let index = list.length + 1
      while (names.has(`自定义模板 ${index}`)) index++
      const res = await apiFetch<SubTemplateModel>('./api/templates', {
        method: 'POST',
        body: JSON.stringify({
          Name: `自定义模板 ${index}`,
          ClientFamily: 'clash',
          RuleSource: 'metacubex_official',
          CDNMirror: 'fastly_jsdelivr',
          UserVisible: true,
          GroupsSpecJSON: JSON.stringify([
            { name: '节点选择', type: 'select', include_all: true, proxies: ['自动测速', 'DIRECT'] },
            DEFAULT_GROUP,
            { name: 'AI 服务', type: 'select', include_all: true, proxies: ['节点选择'] },
            { name: '流媒体', type: 'select', include_all: true, proxies: ['节点选择'] },
          ]),
          CustomRulesJSON: '[]',
        }),
      })
      notify('已新建可视化分流模板')
      clearSwrCache(['./api/templates'])
      await load(res.ID, expected)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setWriting(null)
    }
  }

  const saveCurrent = async () => {
    if (!selected || needsRepair || writing) return
    const expected = revision.current
    setWriting('save')
    try {
      await apiFetch(`./api/templates/${selected.ID}`, {
        method: 'PUT',
        body: JSON.stringify({
          name: name.trim(),
          client_family: family,
          rule_source: ruleSource,
          cdn_mirror: effectiveMirror,
          user_visible: userVisible,
          groups_spec_json: JSON.stringify(groups),
          custom_rules_json: JSON.stringify(customRules),
        }),
      })
      notify(expected === revision.current ? '分流模板与上游规则源已保存' : '已保存提交时的内容，后续修改未保存')
      clearSwrCache(['./api/templates'])
      await load(selected.ID, expected)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setWriting(null)
    }
  }

  const deleteCurrent = async () => {
    if (!selected || selected.IsBuiltin || writing) return
    const expected = revision.current
    if (!(await confirm({
      title: '删除订阅模板',
      message: `确认删除模板「${selected.Name}」？套餐和用户中指向此模板的设置会一并清除，订阅将按剩余配置选择模板。`,
      confirmLabel: '确认删除',
      danger: true,
    }))) return
    if (expected !== revision.current) return
    setWriting('delete')
    try {
      await apiFetch(`./api/templates/${selected.ID}`, { method: 'DELETE' })
      clearSwrCache(['./api/templates', './api/plans', './api/users'])
      setList((prev) => prev.filter((item) => item.ID !== selected.ID))
      notify('模板已删除')
      if (expected === revision.current) {
        const next = list.find((item) => item.ID !== selected.ID)
        if (next) pickTemplate(next)
        else setSelected(null)
      }
      await load(undefined, expected)
    } catch (err: any) {
      notify(err.message, 'err')
    } finally {
      setWriting(null)
    }
  }

  const updateGroup = (idx: number, patch: Partial<GroupSpec>) => {
    setGroups((prev) => prev.map((g, i) => (i === idx ? { ...g, ...patch } : g)))
  }

  const finishRename = () => {
    if (!rename) return
    const next = renameGroup({ groups, customRules }, rename.index, rename.input, family)
    setRename(null)
    if (next.error !== undefined) {
      notify(next.error, 'err')
      return
    }
    setGroups(next.groups)
    setCustomRules(next.customRules)
  }

  const removeGroup = async (index: number) => {
    const { parents, rules } = groupReferences({ groups, customRules }, index, family)
    if (parents.length || rules.length) {
      const affected = [
        ...parents.map((group) => `策略组「${group.name}」`),
        ...rules.map((rule) => `规则「${rule.name || '未命名'}」`),
      ]
      notify(`请先修改${affected.join('、')}中的引用，再删除此组`, 'err')
      return
    }
    const expected = revision.current
    if (index === 0 && !(await confirm({
      title: '删除主策略组',
      message: groups.length > 1 ? `保存后，默认流量将改由「${groups[1].name}」处理。` : '保存后将恢复默认策略组。',
      confirmLabel: '删除主策略组',
      danger: true,
    }))) return
    if (expected === revision.current) setGroups((prev) => prev.filter((_, i) => i !== index))
  }

  const updateCustomRule = (idx: number, patch: Partial<CustomRuleProvider>) => {
    setCustomRules((prev) => prev.map((r, i) => {
      if (i !== idx) return r
      const next = { ...r, ...patch }
      const fmt = (next.format || '').trim().toLowerCase()
      const looksMrs = fmt === 'mrs' || ((fmt === '' || fmt === 'yaml') && /\.mrs(?:[?#]|$)/i.test((next.url || '').trim()))
      if (looksMrs && (!next.behavior || next.behavior === 'classical')) {
        next.behavior = 'domain'
      }
      return next
    }))
  }

  return (
    <div className="space-y-4" inert={writing === 'delete'}>
      {/* Template Pills */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-1.5">
          {list.map((t) => (
            <button
              key={t.ID}
              onClick={() => { if (selected?.ID !== t.ID) pickTemplate(t) }}
              className={`px-3.5 py-1.5 rounded-full text-xs font-medium transition ${
                selected?.ID === t.ID ? 'm-cocoa shadow-sm' : 'm-card m-muted'
              }`}
            >
              {t.Name}
              {t.IsBuiltin && <span className="ml-1 opacity-70 text-[10px]">内置</span>}
            </button>
          ))}
        </div>

        <button
          onClick={createNew}
          disabled={!!writing}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-full m-cocoa text-xs font-medium"
        >
          <Plus className="w-3.5 h-3.5" />
          新建分流模板
        </button>
      </div>

      {!loaded && !selected ? (
        <SplitPaneSkeleton />
      ) : selected ? (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
          {/* Left: Upstream GitHub Rule-Set Source + Visual Group Builder */}
          <div className="lg:col-span-7 m-card p-5 space-y-5 text-xs">
            <div className="flex flex-wrap items-center justify-between gap-2 pb-3 border-b m-border">
              <div className="flex items-center gap-2">
                <FileCode2 className="w-4 h-4" style={{ color: 'var(--m-rose)' }} />
                <span className="text-sm font-semibold">GitHub 高星上游规则集与策略组编排</span>
              </div>
              <div className="flex items-center gap-2">
                {!selected.IsBuiltin && (
                  <button onClick={deleteCurrent} disabled={!!writing} className="px-3 py-1.5 rounded-xl text-red-500 hover:bg-red-500/10">
                    删除模板
                  </button>
                )}
                <button
                  onClick={saveCurrent}
                  disabled={needsRepair || !!writing}
                  className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-xl m-cocoa font-medium disabled:opacity-50"
                >
                  <Save className="w-3.5 h-3.5" />
                  {writing === 'save' ? '正在保存…' : '保存模板'}
                </button>
              </div>
            </div>

            {previewError && !needsRepair && (
              <div className="rounded-2xl m-subtle p-4 space-y-2">
                <p role="alert">{previewError}</p>
                <button
                  onClick={() => {
                    setRepairGroups(JSON.stringify(groups, null, 2))
                    setRepairRules(JSON.stringify(customRules, null, 2))
                  }}
                  className="px-3 py-1.5 rounded-xl m-cocoa"
                >
                  编辑列表 JSON
                </button>
              </div>
            )}
            {needsRepair && (
              <div className="rounded-2xl m-subtle p-4 space-y-3">
                <p role="alert">请修正下方列表并重新载入，确认预览后再保存。空列表请填写 []。</p>
                {repairGroups !== null && (
                  <label className="block space-y-1">
                    <span>策略组 JSON</span>
                    <textarea className="m-input w-full font-mono" rows={6}
                      value={repairGroups} onChange={(e) => setRepairGroups(e.target.value)} />
                  </label>
                )}
                {repairRules !== null && (
                  <label className="block space-y-1">
                    <span>自定义规则 JSON</span>
                    <textarea className="m-input w-full font-mono" rows={6}
                      value={repairRules} onChange={(e) => setRepairRules(e.target.value)} />
                  </label>
                )}
                <button onClick={applyRepair} className="px-3 py-1.5 rounded-xl m-cocoa">重新载入列表</button>
              </div>
            )}

            {/* Basic Meta */}
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 items-end">
              <div>
                <label className="block m-muted mb-1">模板名称</label>
                <input className="m-input w-full" value={name} onChange={(e) => setName(e.target.value)} />
              </div>
              <div>
                <label className="block m-muted mb-1">主要客户端族</label>
                <SkinSelect
                  value={family}
                  onChange={(value) => {
                    setFamily(value)
                    setPreviewFmt(previewFamily(value))
                  }}
                  options={[
                    { value: 'clash', label: 'Clash / Mihomo (YAML)' },
                    { value: 'singbox', label: 'sing-box (JSON)' },
                    { value: 'surge', label: 'Surge (Conf)' },
                    { value: 'base64', label: 'v2rayN / Shadowrocket (Base64)' },
                  ]}
                  className="w-full"
                  testId="tpl-family"
                />
              </div>
              <label className="flex items-center gap-2 px-3 py-2 rounded-xl m-subtle cursor-pointer">
                <input
                  type="checkbox"
                  checked={userVisible}
                  onChange={(e) => setUserVisible(e.target.checked)}
                />
                <span>好友自助门户可见</span>
              </label>
            </div>

            {/* Upstream High-Star GitHub Rule-Set Source Picker */}
            <div className="space-y-2.5">
              <div className="flex items-center justify-between">
                <span className="font-semibold flex items-center gap-1.5">
                  <ShieldCheck className="w-3.5 h-3.5" style={{ color: 'var(--m-teal)' }} />
                  开源上游分流规则源（每日自动同步，客户端直拉官方 rule-providers / .srs）
                </span>
              </div>
              <div className="grid grid-cols-1 gap-2">
                {ruleSources.map((src) => {
                  const active = ruleSource === src.id
                  return (
                    <div
                      key={src.id}
                      onClick={() => setRuleSource(src.id)}
                      className={`p-3 rounded-2xl border cursor-pointer transition ${
                        active ? 'border-[var(--m-rose)] m-rose-pill' : 'm-border m-subtle hover:opacity-90'
                      }`}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-2">
                          <span className="font-semibold text-xs">{src.name}</span>
                          <span className="px-2 py-0.5 rounded-full text-[10px] font-mono bg-black/10">
                            {src.format_label}
                          </span>
                        </div>
                        <a
                          href={src.repo_url}
                          target="_blank"
                          rel="noreferrer"
                          onClick={(e) => e.stopPropagation()}
                          className="inline-flex items-center gap-1 text-[11px] font-mono underline opacity-80 hover:opacity-100"
                        >
                          {src.repo}
                          <ExternalLink className="w-3 h-3" />
                        </a>
                      </div>
                      <div className="text-[11px] opacity-80 mt-1">{src.description}</div>
                      <div className="text-[10px] opacity-70 mt-1">
                        更新频率：{src.update_freq} · 内含 {src.rule_count} 组上游规则集 · sing-box 同步使用 {src.singbox_repo}
                      </div>
                    </div>
                  )
                })}
              </div>

              {/* GitHub Mirror Accelerator */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-1">
                <div>
                  <label className="block m-muted mb-1 flex items-center gap-1">
                    <Globe className="w-3 h-3" />
                    GitHub 规则集拉取加速源
                  </label>
                  <SkinSelect
                    value={cdnMirror}
                    onChange={setCdnMirror}
                    options={MIRROR_PRESETS.map((m) => ({ value: m.id, label: m.label }))}
                    className="w-full"
                    testId="tpl-cdn-mirror"
                  />
                </div>
                {cdnMirror === 'custom' && (
                  <div>
                    <label className="block m-muted mb-1">自定义反代前缀（将拼接在 raw.githubusercontent.com 前）</label>
                    <input
                      className="m-input w-full font-mono"
                      value={customMirror}
                      onChange={(e) => setCustomMirror(e.target.value)}
                      placeholder="例如: https://gh-proxy.com/"
                    />
                  </div>
                )}
              </div>
            </div>

            {/* Extra Custom Remote Rule Providers */}
            <div hidden={needsRepair} className="space-y-2 pt-2 border-t m-border">
              <div className="flex items-center justify-between">
                <span className="font-semibold">自定义远程规则集</span>
                <button
                  type="button"
                  onClick={() =>
                    setCustomRules((prev) => [
                      ...prev,
                      {
                        name: nextTemplateName(prev, 'custom_'),
                        url: '',
                        behavior: 'classical',
                        format: '',
                        target_group: groups[0]?.name || '节点选择',
                      },
                    ])
                  }
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-full m-subtle font-medium"
                >
                  <Plus className="w-3 h-3" />
                  添加远程规则 URL
                </button>
              </div>
              <p className="text-[11px] m-muted">
                Mihomo 和 sing-box 在基础保护规则之后优先匹配兼容的自定义规则。Surge 默认使用 MetaCubeX 每日规则集（仅在选择 blackmatrix7 时回退至归档源），暂不加载自定义规则。规则地址会随订阅发送，请勿填写私人凭据。
              </p>
              {customRules.map((cr, idx) => (
                <div key={idx} className="p-3 rounded-xl m-subtle grid grid-cols-12 gap-2 items-center">
                  <input
                    className="col-span-4 m-input font-mono text-[11px]"
                    style={{ background: 'var(--m-card)' }}
                    placeholder="标识名"
                    value={cr.name ?? ''}
                    onChange={(e) => updateCustomRule(idx, { name: e.target.value })}
                  />
                  <input
                    className="col-span-8 m-input font-mono text-[11px]"
                    style={{ background: 'var(--m-card)' }}
                    placeholder="https://... (.mrs / .srs / .yaml)"
                    value={cr.url ?? ''}
                    onChange={(e) => updateCustomRule(idx, { url: e.target.value })}
                  />
                  <div className="col-span-4">
                    <SkinSelect
                      ariaLabel="规则文件格式"
                      value={ruleFormatSelection(cr.format)}
                      onChange={(format) => updateCustomRule(idx, { format })}
                      options={[
                        { value: '', label: '自动识别（默认 YAML）' },
                        { value: 'yml', label: 'Mihomo · YAML' },
                        { value: 'mrs', label: 'Mihomo · MRS' },
                        { value: 'text', label: 'Mihomo · 文本' },
                        { value: 'binary', label: 'sing-box · SRS' },
                        { value: 'source', label: 'sing-box · JSON' },
                      ]}
                      size="sm"
                      className="w-full"
                    />
                  </div>
                  <div className="col-span-3">
                    {(() => {
                      const fmt = (cr.format || '').trim().toLowerCase()
                      const isMrs = fmt === 'mrs' || ((fmt === '' || fmt === 'yaml') && /\.mrs(?:[?#]|$)/i.test((cr.url || '').trim()))
                      return (
                        <SkinSelect
                          ariaLabel="Mihomo 匹配类型"
                          value={isMrs && (!cr.behavior || cr.behavior === 'classical') ? 'domain' : (cr.behavior || 'classical')}
                          onChange={(v) => updateCustomRule(idx, { behavior: v })}
                          options={isMrs ? [
                            { value: 'domain', label: 'domain' },
                            { value: 'ipcidr', label: 'ipcidr' },
                          ] : [
                            { value: 'classical', label: 'classical' },
                            { value: 'domain', label: 'domain' },
                            { value: 'ipcidr', label: 'ipcidr' },
                          ]}
                          size="sm"
                          className="w-full"
                        />
                      )
                    })()}
                  </div>
                  <input
                    className="col-span-4 m-input text-[11px]"
                    style={{ background: 'var(--m-card)' }}
                    placeholder="目标策略组"
                    value={cr.target_group ?? ''}
                    onChange={(e) => updateCustomRule(idx, { target_group: e.target.value })}
                  />
                  <button
                    type="button"
                    onClick={() => setCustomRules((prev) => prev.filter((_, i) => i !== idx))}
                    className="col-span-1 p-1 text-red-500 justify-self-end"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              ))}
            </div>

            {/* Visual Proxy Groups */}
            <div hidden={needsRepair} className="space-y-3 pt-2 border-t m-border">
              <div className="flex items-center justify-between">
                <span className="font-semibold">代理策略组列表 ({groups.length})</span>
                <button
                  onClick={() => setGroups((prev) => [...prev, { ...DEFAULT_GROUP, name: nextTemplateName(prev, '策略组 ') }])}
                  className="inline-flex items-center gap-1 px-3 py-1 rounded-full m-rose-pill font-medium"
                >
                  <Plus className="w-3 h-3" />
                  添加策略组
                </button>
              </div>
              <p className="text-[11px] m-muted">
                改名后按回车或离开输入框，固定成员和规则目标会同步更新。DIRECT 表示直连，删除其他成员前请检查顺序。
              </p>

              {groups.map((g, idx) => (
                <div key={idx} className="p-3.5 rounded-2xl m-subtle space-y-2.5">
                  <div className="grid grid-cols-12 gap-2 items-center">
                    <input
                      className="col-span-5 m-input font-medium"
                      style={{ background: 'var(--m-card)' }}
                      value={rename?.index === idx ? rename.input : g.name}
                      onChange={(e) => setRename({ index: idx, input: e.target.value })}
                      onBlur={finishRename}
                      onKeyDown={(e) => {
                        if (e.nativeEvent.isComposing) return
                        if (e.key === 'Enter') e.currentTarget.blur()
                        if (e.key === 'Escape') setRename(null)
                      }}
                      placeholder="策略组名称 (含 AI/流媒体/Telegram 将自动承接对应上游规则)"
                    />
                    <div className="col-span-4">
                      <SkinSelect
                        value={g.type}
                        onChange={(v) => updateGroup(idx, { type: v as any })}
                        options={[
                          { value: 'select', label: '手动选择 (select)' },
                          { value: 'url-test', label: '延迟自动测速 (url-test)' },
                          { value: 'fallback', label: '故障自动切换 (fallback)' },
                          { value: 'load-balance', label: '负载均衡 (load-balance)' },
                        ]}
                        className="w-full"
                      />
                    </div>
                    <label className="col-span-2 inline-flex items-center gap-1 text-[11px] cursor-pointer">
                      <input
                        type="checkbox"
                        checked={g.include_all}
                        onChange={(e) => updateGroup(idx, { include_all: e.target.checked })}
                      />
                      全节点
                    </label>
                    <button
                      onClick={() => removeGroup(idx)}
                      aria-label={`删除策略组${g.name}`}
                      className="col-span-1 p-1.5 text-red-500 justify-self-end"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                  <label className="block space-y-1 text-[11px] m-muted">
                    <span>固定成员（每行一个组名或节点名，按顺序优先选择）</span>
                    <textarea
                      className="m-input w-full font-mono text-[11px]"
                      style={{ background: 'var(--m-card)' }}
                      rows={Math.min(5, Math.max(1, g.proxies?.length || 0))}
                      value={g.proxies?.join('\n') ?? ''}
                      onChange={(e) => updateGroup(idx, { proxies: e.target.value ? e.target.value.split('\n') : [] })}
                    />
                  </label>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                    <input
                      className="m-input font-mono text-[11px]"
                      style={{ background: 'var(--m-card)' }}
                      value={g.filter || ''}
                      onChange={(e) => updateGroup(idx, { filter: e.target.value })}
                      placeholder="包含正则 (如: 日本|JP|香港|HK)"
                    />
                    <input
                      className="m-input font-mono text-[11px]"
                      style={{ background: 'var(--m-card)' }}
                      value={g.exclude_filter || ''}
                      onChange={(e) => updateGroup(idx, { exclude_filter: e.target.value })}
                      placeholder="排除正则 (如: 过期|备用)"
                    />
                  </div>
                  <div className="flex flex-wrap items-center gap-4 text-[11px] m-muted">
                    <label className="inline-flex items-center gap-1 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={!!g.only_self_host}
                        onChange={(e) => updateGroup(idx, { only_self_host: e.target.checked, only_external: false })}
                      />
                      仅含自建节点
                    </label>
                    <label className="inline-flex items-center gap-1 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={!!g.only_external}
                        onChange={(e) => updateGroup(idx, { only_external: e.target.checked, only_self_host: false })}
                      />
                      仅含外部机场节点
                    </label>
                  </div>
                </div>
              ))}
            </div>
          </div>

          {/* Right: Live Rendered Subscription Preview */}
          <div className="lg:col-span-5 m-card p-5 flex flex-col space-y-3 lg:sticky lg:top-20 self-start">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-sm font-semibold">实时订阅编译预览</div>
                <div className="text-[11px] m-muted">
                  {needsRepair ? '等待修复模板' : previewError ? '预览失败' : preview
                    ? (preview.total_node_count != null && preview.total_node_count !== preview.node_count
                      ? `已编译 ${preview.node_count} / ${preview.total_node_count} 个兼容节点`
                      : `已编译 ${preview.node_count} 个节点`)
                    : '正在生成预览…'}
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-1">
                {([['clash', 'Mihomo YAML'], ['singbox', 'sing-box'], ['surge', 'Surge']] as const).map(([format, label]) => (
                  <button
                    key={format}
                    aria-pressed={previewFmt === format}
                    onClick={() => setPreviewFmt(format)}
                    className={`px-2.5 py-1 rounded-full text-[11px] whitespace-nowrap ${
                      previewFmt === format ? 'm-cocoa' : 'm-subtle m-muted'
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>

            <button
              disabled={needsRepair}
              onClick={() => setRefresh((value) => value + 1)}
              className="inline-flex items-center justify-center gap-1.5 py-1.5 rounded-xl m-subtle text-xs font-medium hover:opacity-80"
            >
              <Eye className="w-3.5 h-3.5" />
              刷新编译预览
            </button>

            <pre
              className="p-4 rounded-2xl text-[11px] font-mono leading-relaxed overflow-auto h-[640px] whitespace-pre-wrap break-all"
              style={{ background: '#1e1917', color: '#f3eae1' }}
            >
              {previewError || preview?.preview || '# 暂无预览内容'}
            </pre>
          </div>
        </div>
      ) : null}
    </div>
  )
}
