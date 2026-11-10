import { Navigate, useSearchParams } from 'react-router'
import { useProviderAccounts, useProviders } from '../api/hooks'
import { ConnectButton } from '../components/ConnectButton'
import { Logo } from '../components/Logo'
import { FullPageSpinner } from '../components/Spinner'

const messages: Record<string, string> = {
  denied: 'Access was not granted. Connect a storage account to continue.',
  error: 'Something went wrong while connecting your storage. Please try again.',
}

export function OnboardingPage() {
  const accounts = useProviderAccounts()
  const providers = useProviders()
  const [params] = useSearchParams()
  const result = params.get('connect')

  if (accounts.isPending) return <FullPageSpinner />
  if (accounts.data?.length) return <Navigate to="/library" replace />

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-md text-center">
        <Logo className="mb-10 text-2xl" />
        <div className="rounded-2xl bg-neutral-900 p-8 ring-1 ring-white/5">
          <div className="mx-auto mb-5 flex h-14 w-14 items-center justify-center rounded-2xl bg-blue-500/10 text-blue-400">
            <svg viewBox="0 0 24 24" className="h-7 w-7" fill="none" stroke="currentColor" strokeWidth="1.8" aria-hidden>
              <rect x="3" y="3" width="18" height="18" rx="3" />
              <circle cx="8.5" cy="8.5" r="1.8" />
              <path d="m21 15-5-5L5 21" />
            </svg>
          </div>
          <h1 className="text-xl font-semibold">Connect your storage</h1>
          <p className="mt-2 text-sm leading-relaxed text-neutral-400">
            Your photos and videos stay in your own cloud storage. Unicloud keeps small previews so your library
            loads fast, and fetches originals straight from your storage when you open them.
          </p>
          {result && messages[result] && (
            <p className="mt-5 rounded-lg bg-red-500/10 px-3 py-2 text-sm text-red-300">{messages[result]}</p>
          )}
          <div className="mt-6">
            <div className="flex flex-col items-center gap-3">
              {(providers.data ?? ['dropbox']).map((name) => (
                <ConnectButton key={name} provider={name} />
              ))}
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
