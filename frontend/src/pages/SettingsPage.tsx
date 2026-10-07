import { useNavigate } from 'react-router'
import { useLogout, useMe, useProviderAccount, useUnlinkAccount } from '../api/hooks'
import { ConnectButton, DropboxIcon } from '../components/ConnectButton'
import { Spinner } from '../components/Spinner'
import { formatBytes } from '../lib/format'

export function SettingsPage() {
  const me = useMe()
  const account = useProviderAccount()
  const unlink = useUnlinkAccount()
  const logout = useLogout()
  const navigate = useNavigate()
  const acct = account.data

  const onUnlink = () => {
    if (
      window.confirm(
        'Disconnect Dropbox? Your files stay in Dropbox. Originals will be unavailable and new uploads will wait until you connect again.',
      )
    ) {
      unlink.mutate()
    }
  }

  return (
    <main className="mx-auto max-w-2xl space-y-6 px-4 py-10">
      <h1 className="text-2xl font-semibold">Settings</h1>

      <section className="rounded-2xl bg-neutral-900 p-6 ring-1 ring-white/5">
        <h2 className="mb-4 text-sm font-medium uppercase tracking-wide text-neutral-500">Storage</h2>
        {account.isPending ? (
          <Spinner />
        ) : acct?.linked ? (
          <div className="space-y-5">
            <div className="flex items-center gap-3">
              <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-blue-500/10 text-blue-400">
                <DropboxIcon />
              </div>
              <div className="min-w-0">
                <div className="truncate font-medium">{acct.displayName}</div>
                <div className="text-sm text-neutral-400">
                  Dropbox ·{' '}
                  {acct.status === 'needs_reauth' ? (
                    <span className="text-amber-300">needs reconnecting</span>
                  ) : (
                    <span className="text-emerald-400">connected</span>
                  )}
                </div>
              </div>
            </div>

            {acct.quota && <QuotaBar used={acct.quota.usedBytes} total={acct.quota.totalBytes} />}

            <div className="flex flex-wrap gap-3">
              {acct.status === 'needs_reauth' && <ConnectButton label="Reconnect Dropbox" />}
              <button
                type="button"
                onClick={onUnlink}
                disabled={unlink.isPending}
                className="rounded-lg px-4 py-2 text-sm text-red-300 ring-1 ring-red-400/30 hover:bg-red-500/10 disabled:opacity-60"
              >
                {unlink.isPending ? 'Disconnecting…' : 'Disconnect Dropbox'}
              </button>
            </div>
          </div>
        ) : (
          <div className="flex flex-col items-start gap-3">
            <p className="text-sm text-neutral-400">No storage connected.</p>
            <ConnectButton />
          </div>
        )}
      </section>

      <section className="rounded-2xl bg-neutral-900 p-6 ring-1 ring-white/5">
        <h2 className="mb-4 text-sm font-medium uppercase tracking-wide text-neutral-500">Account</h2>
        <div className="flex items-center justify-between gap-4">
          <span className="truncate text-neutral-300">{me.data?.email}</span>
          <button
            type="button"
            onClick={() => logout.mutate(undefined, { onSettled: () => navigate('/login', { replace: true }) })}
            className="rounded-lg px-4 py-2 text-sm ring-1 ring-white/15 hover:bg-white/5"
          >
            Sign out
          </button>
        </div>
      </section>
    </main>
  )
}

function QuotaBar({ used, total }: { used: number; total: number }) {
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
