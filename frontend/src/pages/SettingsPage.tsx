import { useState } from 'react'
import type { ProviderAccount } from '../api/client'
import { useProviderAccounts, useUnlinkAccount } from '../api/hooks'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { ConnectButton } from '../components/ConnectButton'
import { LogoMark } from '../components/Logo'
import { ProviderIcon } from '../components/ProviderIcon'
import { Spinner } from '../components/Spinner'
import { providerLabels } from '../lib/providers'

export function SettingsPage() {
  const accounts = useProviderAccounts()
  const linked = accounts.data ?? []

  return (
    <main className="mx-auto max-w-3xl px-4 pt-7 pb-24 sm:px-5">
      <h1 className="text-[28px] leading-none font-semibold tracking-[-0.03em]">Settings</h1>

      <h2 className="label mt-8 mb-3">Accounts</h2>
      <section className="surface rounded-3xl px-5 py-2">
        {accounts.isPending ? (
          <div className="py-5">
            <Spinner />
          </div>
        ) : linked.length === 0 ? (
          <p className="py-5 text-sm text-ink-300">No storage connected</p>
        ) : (
          <ul className="divide-y divide-ink-100/[0.06]">
            {linked.map((a) => (
              <AccountRow key={a.id} account={a} isLast={linked.length === 1} />
            ))}
          </ul>
        )}
      </section>
      {linked.length > 1 && <p className="mt-3 px-1 text-xs text-ink-600">Uploads fill accounts in this order.</p>}

      <h2 className="label mt-10 mb-3">About</h2>
      <section className="surface flex items-center gap-4 rounded-3xl p-5">
        <div className="flex h-12 w-12 items-center justify-center rounded-2xl bg-ink-950 text-ink-100">
          <LogoMark className="h-7 w-7" />
        </div>
        <div>
          <div className="font-semibold tracking-tight">Petty</div>
          <div className="text-sm text-ink-300">Your photos stay in your own cloud storage.</div>
        </div>
      </section>
    </main>
  )
}

function AccountRow({ account, isLast }: { account: ProviderAccount; isLast: boolean }) {
  const unlink = useUnlinkAccount()
  const [confirming, setConfirming] = useState(false)
  const label = providerLabels[account.provider]
  const lost = account.status === 'needs_reauth'

  return (
    <li className="flex items-center gap-3 py-3.5">
      <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-ink-950 text-ink-100">
        <ProviderIcon provider={account.provider} className="h-[18px] w-[18px]" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="truncate text-[15px] font-medium tracking-tight">{label}</div>
        <div className="truncate text-xs text-ink-600">
          {lost ? <span className="text-warn">Disconnected</span> : account.folderInTrash ? <span className="text-warn">Folder in trash</span> : account.displayName}
        </div>
      </div>
      {lost && <ConnectButton provider={account.provider} label="Reconnect" variant="primary" showIcon={false} className="h-8" />}
      <button type="button" className="btn btn-ghost h-8 text-ink-300" onClick={() => setConfirming(true)} disabled={unlink.isPending}>
        {unlink.isPending ? <Spinner className="h-4 w-4" /> : 'Remove'}
      </button>
      {confirming && (
        <ConfirmDialog
          title={`Remove ${label}?`}
          confirmLabel="Remove"
          busy={unlink.isPending}
          onConfirm={() => unlink.mutate(account.id, { onSettled: () => setConfirming(false) })}
          onCancel={() => setConfirming(false)}
        >
          Its files stay in {label}, but leave your Petty library.{' '}
          {isLast ? 'Pending uploads are cancelled.' : 'Pending uploads move to your other storage.'}
        </ConfirmDialog>
      )}
    </li>
  )
}
