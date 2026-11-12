import { Link } from 'react-router'
import { useCombinedQuota, useProviderAccounts } from '../api/hooks'
import { QuotaBar } from '../components/QuotaBar'
import { Spinner } from '../components/Spinner'

export function SettingsPage() {
  const accounts = useProviderAccounts()
  const linked = accounts.data ?? []
  const combined = useCombinedQuota(linked)

  return (
    <main className="mx-auto max-w-2xl space-y-6 px-4 py-10">
      <h1 className="text-2xl font-semibold">Settings</h1>

      <section className="rounded-2xl bg-neutral-900 p-6 ring-1 ring-white/5">
        <h2 className="mb-4 text-sm font-medium uppercase tracking-wide text-neutral-500">Storage</h2>
        {accounts.isPending || (linked.length > 0 && combined.isPending) ? (
          <Spinner />
        ) : linked.length === 0 ? (
          <p className="text-sm text-neutral-400">No storage connected.</p>
        ) : (
          <div className="space-y-4">
            {combined.total > 0 ? (
              <QuotaBar used={combined.used} total={combined.total} />
            ) : (
              <p className="text-sm text-neutral-400">None of your linked accounts report a storage limit.</p>
            )}
            <p className="text-sm text-neutral-400">
              Across {linked.length} linked account{linked.length === 1 ? '' : 's'}. A file must fit in one account, so
              the largest single file you can add may be smaller than the free total.
            </p>
            {combined.unreported.length > 0 && (
              <p className="text-sm text-amber-300/90">
                Not included (no limit reported or unavailable): {combined.unreported.join(', ')}.
              </p>
            )}
          </div>
        )}
        <Link to="/providers" className="mt-5 inline-block text-sm text-blue-400 hover:text-blue-300">
          Manage providers →
        </Link>
      </section>

      <Link to="/library" className="inline-block text-sm text-neutral-400 hover:text-white">
        ← Back to library
      </Link>
    </main>
  )
}
