import { useProviderAccount } from '../api/hooks'
import { ConnectButton } from './ConnectButton'

/** Shown app-wide when the provider rejected our stored credentials. */
export function ReauthBanner() {
  const account = useProviderAccount()
  if (account.data?.status !== 'needs_reauth') return null
  return (
    <div className="flex flex-wrap items-center justify-center gap-x-4 gap-y-2 bg-amber-500/15 px-4 py-2 text-sm text-amber-200">
      <span>Unicloud lost access to your Dropbox. New uploads are paused until you reconnect.</span>
      <ConnectButton label="Reconnect Dropbox" className="px-3! py-1! text-sm" />
    </div>
  )
}
