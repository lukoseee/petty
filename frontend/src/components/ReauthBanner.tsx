import { useProviderAccounts } from '../api/hooks'
import { providerLabels } from '../lib/providers'
import { ConnectButton } from './ConnectButton'

/** Shown app-wide when a provider rejected our stored credentials. */
export function ReauthBanner() {
  const accounts = useProviderAccounts().data ?? []
  const lost = accounts.filter((a) => a.status === 'needs_reauth')
  if (lost.length === 0) return null
  const uploadsPaused = lost.length === accounts.length
  return (
    <div className="flex flex-col gap-2 bg-amber-500/15 px-4 py-2 text-sm text-amber-200">
      {lost.map((a) => (
        <div key={a.id} className="flex flex-wrap items-center justify-center gap-x-4 gap-y-2">
          <span>
            Unicloud lost access to {a.displayName}.
            {uploadsPaused ? ' New uploads are paused until you reconnect.' : ' Reconnect to open its files.'}
          </span>
          <ConnectButton provider={a.provider} label={`Reconnect ${providerLabels[a.provider]}`} className="px-3! py-1! text-sm" />
        </div>
      ))}
    </div>
  )
}
