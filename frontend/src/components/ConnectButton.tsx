import { ApiError, type ProviderName } from '../api/client'
import { useConnectProvider } from '../api/hooks'
import { providerLabels } from '../lib/providers'
import { Spinner } from './Spinner'

export function DropboxIcon({ className = 'h-5 w-5' }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" className={className} fill="currentColor" aria-hidden>
      <path d="M6 2 0 5.9l6 3.8 6-3.8L6 2Zm12 0-6 3.9 6 3.8 6-3.8L18 2ZM0 13.6l6 3.8 6-3.8-6-3.9-6 3.9Zm18-3.9-6 3.9 6 3.8 6-3.8-6-3.9ZM6 18.7l6 3.8 6-3.8-6-3.8-6 3.8Z" />
    </svg>
  )
}

export function ConnectButton({
  provider = 'dropbox',
  label = `Connect ${providerLabels[provider]}`,
  className = '',
}: {
  provider?: ProviderName
  label?: string
  className?: string
}) {
  const connect = useConnectProvider(provider)
  return (
    <div className="flex flex-col items-center gap-2">
      <button
        type="button"
        onClick={() => connect.mutate()}
        disabled={connect.isPending || connect.isSuccess}
        className={`inline-flex items-center justify-center gap-2 rounded-lg bg-blue-600 px-4 py-2 font-medium hover:bg-blue-500 disabled:opacity-60 ${className}`}
      >
        {connect.isPending || connect.isSuccess ? <Spinner className="h-4 w-4" /> : <DropboxIcon className="h-4 w-4" />}
        {label}
      </button>
      {connect.error && (
        <p className="text-sm text-red-300">
          {connect.error instanceof ApiError ? connect.error.message : 'Could not start the connection.'}
        </p>
      )}
    </div>
  )
}
