import { formatBytes } from '../lib/format'

/** Used / total storage. Accounts that report no limit show a note instead. */
export function QuotaBar({ used, total }: { used: number; total: number }) {
  // Some accounts don't report a limit (Dropbox team accounts, OneDrive
  // accounts linked without drive read access).
  if (total <= 0) return <p className="text-sm text-neutral-400">Storage limit not reported by the provider.</p>
  const pct = total > 0 ? Math.min(100, (used / total) * 100) : 0
  return (
    <div>
      <div className="mb-2 flex justify-between text-sm text-neutral-400">
        <span>{formatBytes(used)} used</span>
        <span>{formatBytes(total)}</span>
      </div>
      <div className="h-2 overflow-hidden rounded-full bg-neutral-800">
        <div
          className={`h-full rounded-full ${pct > 90 ? 'bg-red-500' : 'bg-blue-500'}`}
          style={{ width: `${Math.max(pct, 1)}%` }}
        />
      </div>
    </div>
  )
}
