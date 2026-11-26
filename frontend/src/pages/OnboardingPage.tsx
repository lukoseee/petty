import { Navigate, useSearchParams } from 'react-router'
import { useProviderAccounts, useProviders } from '../api/hooks'
import { ConnectButton } from '../components/ConnectButton'
import { LogoMark } from '../components/Logo'
import { FullPageSpinner } from '../components/Spinner'
import { providerOrder } from '../lib/providers'

const messages: Record<string, string> = {
  denied: 'Access was not granted.',
  error: 'Something went wrong. Try again.',
}

/** First run: connect a storage account. */
export function OnboardingPage() {
  const accounts = useProviderAccounts()
  const configured = useProviders().data ?? []
  const [params] = useSearchParams()
  const result = params.get('connect')

  if (accounts.isPending) return <FullPageSpinner />
  if (accounts.data?.length) return <Navigate to="/library" replace />

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm text-center">
        <LogoMark className="mx-auto h-12 w-12 text-ink-100" />
        <h1 className="mt-6 text-[28px] leading-tight font-semibold tracking-[-0.03em]">Connect your storage</h1>
        <p className="mt-2 text-ink-300">Photos stay in your own cloud.</p>
        {result && messages[result] && <p className="mt-5 text-sm text-danger">{messages[result]}</p>}
        <div className="mt-8 flex flex-col gap-2.5">
          {providerOrder
            .filter((p) => configured.includes(p))
            .map((p) => (
              <ConnectButton key={p} provider={p} className="h-11 w-full text-[15px]" />
            ))}
          {configured.length === 0 && <p className="text-sm text-ink-600">No providers are set up on this server.</p>}
        </div>
      </div>
    </div>
  )
}
