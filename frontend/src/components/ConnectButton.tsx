import type { ProviderName } from '../api/client'
import { useConnectProvider } from '../api/hooks'
import { providerLabels } from '../lib/providers'
import { ProviderIcon } from './ProviderIcon'
import { Spinner } from './Spinner'

/** Starts linking an account at the provider (leaves the page for its consent screen). */
export function ConnectButton({
  provider,
  label = providerLabels[provider],
  variant = 'ghost',
  showIcon = true,
  className = '',
}: {
  provider: ProviderName
  label?: string
  variant?: 'ghost' | 'primary'
  showIcon?: boolean
  className?: string
}) {
  const connect = useConnectProvider(provider)
  const busy = connect.isPending || connect.isSuccess
  return (
    <button
      type="button"
      onClick={() => connect.mutate()}
      disabled={busy}
      title={connect.isError ? 'Could not start the connection. Try again.' : undefined}
      className={`btn btn-${variant} ${className}`}
    >
      {busy ? <Spinner className="h-4 w-4" /> : showIcon && <ProviderIcon provider={provider} className="h-4 w-4" />}
      {label}
    </button>
  )
}
