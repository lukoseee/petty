import { Link } from 'react-router'
import type { ProviderAccount } from '../api/client'
import { useProviderAccounts, useProviderQuota, useProviders, useUnlinkAccount } from '../api/hooks'
import { ConnectButton, ProviderIcon } from '../components/ConnectButton'
import { Spinner } from '../components/Spinner'
import { formatBytes } from '../lib/format'
import { providerLabels } from '../lib/providers'

export function SettingsPage() {
  const accounts = useProviderAccounts()
  const providers = useProviders()
  const linked = accounts.data ?? []

  return (
    <main className="mx-auto max-w-2xl space-y-6 px-4 py-10">
      <h1 className="text-2xl font-semibold">Settings</h1>

      <section className="rounded-2xl bg-neutral-900 p-6 ring-1 ring-white/5">
        <h2 className="mb-4 text-sm font-medium uppercase tracking-wide text-neutral-500">Storage</h2>
        {accounts.isPending ? (
          <Spinner />
        ) : (
          <div className="space-y-6">
            {linked.length === 0 && <p className="text-sm text-neutral-400">No storage connected.</p>}
            {linked.length > 1 && (
              <p className="text-sm text-neutral-400">New uploads go to the first account below with room.</p>
            )}
            {linked.map((a) => (
              <AccountCard key={a.id} account={a} isLast={linked.length === 1} />
            ))}
            <div className="flex flex-wrap gap-3">
              {providers.data?.map((name) => (
                <ConnectButton
                  key={name}
                  provider={name}
                  label={linked.some((a) => a.provider === name) ? `Connect another ${providerLabels[name]}` : undefined}
                />
              ))}
            </div>
          </div>
        )}
      </section>

      <Link to="/library" className="inline-block text-sm text-neutral-400 hover:text-white">
        ← Back to library
      </Link>
    </main>
  )
}

function AccountCard({ account, isLast }: { account: ProviderAccount; isLast: boolean }) {
  const unlink = useUnlinkAccount()
  const quota = useProviderQuota(account.id, account.status === 'active')
  const label = providerLabels[account.provider]

  const onUnlink = () => {
    const queued = isLast
      ? 'Pending uploads will be deleted too.'
      : 'Pending uploads will move to your other storage.'
    if (
      window.confirm(
        `Disconnect ${account.displayName}? Files already in ${label} will stay there. Unicloud will delete their library entries, thumbnails, and previews. ${queued} Reconnecting does not bring them back.`,
      )
    ) {
      unlink.mutate(account.id)
    }
  }

  return (
    <div className="space-y-5">
      <div className="flex items-center gap-3">
        <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-blue-500/10 text-blue-400">
          <ProviderIcon provider={account.provider} />
        </div>
        <div className="min-w-0">
          <div className="truncate font-medium">{account.displayName}</div>
          <div className="text-sm text-neutral-400">
            {label} ·{' '}
            {account.status === 'needs_reauth' ? (
              <span className="text-amber-300">needs reconnecting</span>
            ) : (
              <span className="text-emerald-400">connected</span>
            )}
          </div>
        </div>
      </div>

      {quota.data && <QuotaBar used={quota.data.usedBytes} total={quota.data.totalBytes} />}

      <div className="flex flex-wrap gap-3">
        {account.status === 'needs_reauth' && (
          <ConnectButton provider={account.provider} label={`Reconnect ${label}`} />
        )}
        <button
          type="button"
          onClick={onUnlink}
          disabled={unlink.isPending}
          className="rounded-lg px-4 py-2 text-sm text-red-300 ring-1 ring-red-400/30 hover:bg-red-500/10 disabled:opacity-60"
        >
          {unlink.isPending ? 'Disconnecting…' : 'Disconnect'}
        </button>
      </div>
    </div>
  )
}

function QuotaBar({ used, total }: { used: number; total: number }) {
  // Some accounts don't report a limit (OneDrive without file-read permission,
  // Dropbox team accounts).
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
