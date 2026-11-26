import type { ReactNode } from 'react'
import type { ProviderAccount, ProviderName } from '../api/client'
import { useAccountQuotas, useProviderAccounts, useProviders } from '../api/hooks'
import { ConnectButton } from '../components/ConnectButton'
import { ProviderIcon } from '../components/ProviderIcon'
import { Spinner } from '../components/Spinner'
import { formatBytes } from '../lib/format'
import { accountColor, providerLabels, providerOrder } from '../lib/providers'

/** Storage across all accounts, each account's usage, and providers to add. */
export function StoragePage() {
  const accounts = useProviderAccounts()
  const linked = accounts.data ?? []
  const quotas = useAccountQuotas(linked)

  const rows = linked.map((account, i) => {
    const q = quotas[i]?.data
    const nth = linked.slice(0, i).filter((a) => a.provider === account.provider).length
    return {
      account,
      color: accountColor(account.provider, nth),
      used: q?.usedBytes ?? 0,
      total: q?.totalBytes ?? 0,
      library: q?.libraryBytes ?? 0,
      loading: !!quotas[i]?.isPending && account.status === 'active',
    }
  })
  const counted = rows.filter((r) => r.total > 0)
  const used = counted.reduce((n, r) => n + r.used, 0)
  const total = counted.reduce((n, r) => n + r.total, 0)
  const loading = accounts.isPending || rows.some((r) => r.loading)

  return (
    <main className="mx-auto max-w-3xl px-4 pt-7 pb-24 sm:px-5">
      <h1 className="text-[28px] leading-none font-semibold tracking-[-0.03em]">Storage</h1>

      <section className="surface mt-6 rounded-2xl p-6 sm:p-7">
        {loading && total === 0 ? (
          <div className="flex h-24 items-center">
            <Spinner />
          </div>
        ) : (
          <div className="flex flex-col items-center gap-6">
            <Donut segments={counted.map((r) => ({ key: r.account.id, value: r.used, color: r.color, label: providerLabels[r.account.provider] }))} total={total}>
              <div className="text-[30px] leading-none font-semibold tracking-[-0.04em] tabular-nums">
                {total > 0 ? Math.round((used / total) * 100) : 0}%
              </div>
              <div className="mt-1.5 text-xs text-ink-300">used</div>
            </Donut>
            <dl className="grid w-full max-w-sm grid-cols-3 gap-4 text-center">
              <Stat label="Used" value={formatBytes(used)} />
              <Stat label="Free" value={formatBytes(Math.max(total - used, 0))} />
              <Stat label="Total" value={formatBytes(total)} />
            </dl>
          </div>
        )}

        {rows.length > 0 && (
          <ul className="mt-7 divide-y divide-ink-100/[0.06]">
            {rows.map((r) => (
              <AccountRow key={r.account.id} {...r} />
            ))}
          </ul>
        )}
      </section>

      <AddStorage linked={linked} />
    </main>
  )
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="label">{label}</dt>
      <dd className="mt-1 text-lg font-semibold tracking-tight tabular-nums">{value}</dd>
    </div>
  )
}

interface Segment {
  key: string
  value: number
  color: string
  label: string
}

/**
 * A donut chart (plain SVG strokes): one arc per account, in its colour, and
 * the free space as the track. Arcs are separated by a small gap.
 */
function Donut({ segments, total, children }: { segments: Segment[]; total: number; children: ReactNode }) {
  const size = 176
  const stroke = 16
  const radius = (size - stroke) / 2
  const circumference = 2 * Math.PI * radius
  const shown = segments.filter((s) => s.value > 0)
  const gap = shown.length > 1 ? 3 : 0
  let offset = 0
  return (
    <div className="relative shrink-0" style={{ width: size, height: size }}>
      <svg viewBox={`0 0 ${size} ${size}`} className="-rotate-90" width={size} height={size} role="img" aria-label="Storage used by account">
        <circle cx={size / 2} cy={size / 2} r={radius} fill="none" stroke="var(--color-ink-800)" strokeWidth={stroke} />
        {total > 0 &&
          shown.map((s) => {
            const length = Math.max((s.value / total) * circumference, 2.5)
            const arc = (
              <circle
                key={s.key}
                cx={size / 2}
                cy={size / 2}
                r={radius}
                fill="none"
                stroke={s.color}
                strokeWidth={stroke}
                strokeDasharray={`${Math.max(length - gap, 1)} ${circumference}`}
                strokeDashoffset={-offset}
              >
                <title>{`${s.label}: ${formatBytes(s.value)}`}</title>
              </circle>
            )
            offset += length
            return arc
          })}
      </svg>
      <div className="absolute inset-0 flex flex-col items-center justify-center text-center">{children}</div>
    </div>
  )
}

function AccountRow({
  account,
  used,
  total,
  library,
  loading,
  color,
}: {
  account: ProviderAccount
  used: number
  total: number
  library: number
  loading: boolean
  color: string
}) {
  const lost = account.status === 'needs_reauth'
  return (
    <li className="py-4 first:pt-0 last:pb-0">
      <div className="flex items-center gap-3">
        <span className="h-2.5 w-2.5 shrink-0 rounded-full" style={{ background: color }} />
        <ProviderIcon provider={account.provider} className="h-4 w-4 shrink-0 text-ink-300" />
        <div className="min-w-0 flex-1">
          <div className="truncate text-[15px] font-medium tracking-tight">{providerLabels[account.provider]}</div>
          <div className="truncate text-xs text-ink-600">{account.displayName}</div>
        </div>
        {lost ? (
          <ConnectButton provider={account.provider} label="Reconnect" variant="primary" showIcon={false} className="h-8" />
        ) : account.folderInTrash ? (
          <span className="text-sm text-warn" title="The folder is in the trash. Restore it to bring the photos back.">
            Folder in trash
          </span>
        ) : loading ? (
          <Spinner className="h-4 w-4" />
        ) : (
          <span className="text-sm text-ink-300 tabular-nums">
            {formatBytes(used)}
            {total > 0 && <span className="text-ink-600"> / {formatBytes(total)}</span>}
          </span>
        )}
      </div>
      {!lost && !account.folderInTrash && !loading && (
        <div className="mt-3 ml-5">
          {total > 0 && <SplitBar library={library} other={Math.max(used - library, 0)} total={total} color={color} />}
          <div className="mt-2 flex gap-4 text-xs text-ink-300 tabular-nums">
            <span className="flex items-center gap-1.5">
              <span className="h-1.5 w-1.5 rounded-full" style={{ background: color }} />
              Petty {formatBytes(library)}
            </span>
            <span className="flex items-center gap-1.5">
              <span className="h-1.5 w-1.5 rounded-full bg-ink-600" />
              Other files {formatBytes(Math.max(used - library, 0))}
            </span>
          </div>
        </div>
      )}
    </li>
  )
}

/**
 * An account's storage: Petty's photos highlighted in the account's colour,
 * then the files that were already there, then free space (the track).
 */
function SplitBar({ library, other, total, color }: { library: number; other: number; total: number; color: string }) {
  const pct = (n: number) => `${Math.min(100, (n / total) * 100)}%`
  return (
    <div className="flex h-1.5 overflow-hidden rounded-full bg-ink-800">
      <div className="h-full" style={{ width: library > 0 ? `max(${pct(library)}, 3px)` : 0, background: color }} />
      <div className="h-full bg-ink-600" style={{ width: pct(other) }} />
    </div>
  )
}

function AddStorage({ linked }: { linked: ProviderAccount[] }) {
  const configured = useProviders().data ?? []
  return (
    <section className="mt-10">
      <h2 className="label mb-3">Add storage</h2>
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {providerOrder.map((p) => (
          <ProviderTile key={p} provider={p} available={configured.includes(p)} linked={linked.some((a) => a.provider === p)} />
        ))}
      </div>
    </section>
  )
}

function ProviderTile({ provider, available, linked }: { provider: ProviderName; available: boolean; linked: boolean }) {
  return (
    <div className={`surface flex flex-col items-start gap-6 rounded-xl p-4 ${available ? '' : 'opacity-45'}`}>
      <ProviderIcon provider={provider} className="h-6 w-6 text-ink-100" />
      <div className="w-full">
        <div className="mb-3 text-[15px] font-medium tracking-tight">{providerLabels[provider]}</div>
        {available ? (
          <ConnectButton provider={provider} label={linked ? 'Connect another' : 'Connect'} showIcon={false} className="h-8 w-full" />
        ) : (
          <span className="flex h-8 items-center text-xs text-ink-600">Not set up</span>
        )}
      </div>
    </div>
  )
}
