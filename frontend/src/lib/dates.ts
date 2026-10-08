const dayFmt = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric' })
const dayYearFmt = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric', year: 'numeric' })
const fullFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

/** Local calendar day key, e.g. "2026-10-07". */
export function dayKey(iso: string): string {
  const d = new Date(iso)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

export function dayLabel(iso: string, now = new Date()): string {
  const d = new Date(iso)
  const key = dayKey(iso)
  if (key === dayKey(now.toISOString())) return 'Today'
  const y = new Date(now)
  y.setDate(now.getDate() - 1)
  if (key === dayKey(y.toISOString())) return 'Yesterday'
  return (d.getFullYear() === now.getFullYear() ? dayFmt : dayYearFmt).format(d)
}

export function fullDate(iso: string): string {
  return fullFmt.format(new Date(iso))
}
