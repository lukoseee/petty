import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { keys, useProviderAccounts } from '../api/hooks'
import { providerLabels } from '../lib/providers'
import { ConnectButton } from './ConnectButton'
import { Icon } from './Icon'
import { icons } from './icons'

/** Shown app-wide when a provider rejected our stored credentials. */
export function ReauthBanner() {
  const accounts = useProviderAccounts().data ?? []
  const lost = accounts.filter((a) => a.status === 'needs_reauth')
  // Losing access (or a folder going to the trash) can remove or hide
  // photos, so refresh the library as soon as an account's state changes.
  const qc = useQueryClient()
  const state = accounts.map((a) => `${a.id}:${a.status}:${a.folderInTrash}`).join()
  const seen = useRef('')
  useEffect(() => {
    if (seen.current && seen.current !== state) void qc.invalidateQueries({ queryKey: keys.media })
    seen.current = state
  }, [state, qc])
  if (lost.length === 0) return null

  return (
    <div className="mx-auto mt-2 flex max-w-[1800px] flex-col gap-2">
      {lost.map((a) => (
        <div key={a.id} className="glass animate-rise-in flex items-center gap-3 rounded-full py-1.5 pr-1.5 pl-4 text-sm">
          <span className="text-warn">
            <Icon className="h-4 w-4">{icons.alert}</Icon>
          </span>
          <span className="min-w-0 flex-1 truncate">
            {providerLabels[a.provider]} disconnected
            <span className="hidden text-ink-300 sm:inline"> · {a.displayName}</span>
          </span>
          <ConnectButton provider={a.provider} label="Reconnect" variant="primary" showIcon={false} className="h-8" />
        </div>
      ))}
    </div>
  )
}
