/** 在最新列表中重放一次相邻移动，保留其他字段、增删记录和已经生效的排序。 */
export function applyListMove<T>(rows: T[], before: number, after: number, getId: (item: T) => number): T[] {
  const left = rows.findIndex(item => getId(item) === before)
  const right = rows.findIndex(item => getId(item) === after)
  if (left < 0 || right <= left) return rows
  const next = [...rows]
  next[left] = rows[right]
  next[right] = rows[left]
  return next
}
