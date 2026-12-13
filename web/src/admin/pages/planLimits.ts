const BYTES_PER_GB = 1024 ** 3
const KBPS_PER_MBPS = 1000

/** 保留小数及输入框的空值，只有明确填写 0 才表示不限。 */
export function planLimitDraft(bytes: number, kbps: number) {
  return { quotaGB: String(bytes / BYTES_PER_GB), speedMbps: String(kbps / KBPS_PER_MBPS) }
}

function toBaseUnit(text: string, scale: number, label: string) {
  const value = Number(text)
  const units = Math.round(value * scale)
  if (!text.trim() || value < 0 || !Number.isSafeInteger(units) || (units === 0 && !/^0+(\.0*)?$/.test(text))) {
    throw new Error(`${label}无效，请填写 0 或可换算为正整数的数值`)
  }
  return units
}

/** 未改动的限额不回传，避免覆盖其他管理员的设置或损失大整数精度。 */
export function planLimitFields(draft: ReturnType<typeof planLimitDraft>, initial?: ReturnType<typeof planLimitDraft>) {
  return {
    TrafficLimitBytes: draft.quotaGB === initial?.quotaGB
      ? undefined : toBaseUnit(draft.quotaGB, BYTES_PER_GB, '流量额度'),
    SpeedLimitKbps: draft.speedMbps === initial?.speedMbps
      ? undefined : toBaseUnit(draft.speedMbps, KBPS_PER_MBPS, '限速'),
  }
}

/** 只比较可直接提交的标量字段，嵌套配置已在编辑页序列化。 */
export function changedPlanFields<T extends Record<string, unknown>>(fields: T, initial: T) {
  return Object.fromEntries(Object.entries(fields).filter(([key, value]) => value !== initial[key]))
}
