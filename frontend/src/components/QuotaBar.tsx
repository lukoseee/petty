/** A thin usage bar. Over 90% full it turns to the warning colour. */
export function QuotaBar({ used, total, className = '' }: { used: number; total: number; className?: string }) {
  const pct = total > 0 ? Math.min(100, (used / total) * 100) : 0
  return (
    <div className={`h-1.5 overflow-hidden rounded-full bg-ink-800 ${className}`} role="meter" aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100}>
      <div className={`h-full rounded-full ${pct > 90 ? 'bg-warn' : 'bg-ink-100'}`} style={{ width: `${total > 0 ? Math.max(pct, 0.8) : 0}%` }} />
    </div>
  )
}
