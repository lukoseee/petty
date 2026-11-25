import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { keys, useProviderAccounts } from '../api/hooks'
import { providerLabels } from '../lib/providers'
import { ConnectButton } from './ConnectButton'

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
  const uploadsPaused = lost.length === accounts.length
  return (
    <div className="flex flex-col gap-2 bg-amber-500/15 px-4 py-2 text-sm text-amber-200">
      {lost.map((a) => (
        <div key={a.id} className="flex flex-wrap items-center justify-center gap-x-4 gap-y-2">
          <span>
            Unicloud lost access to {a.displayName}.
            {a.provider === 'dropbox' &&
              ' Its photos were removed from your library (deleting the Dropbox app folder disconnects Unicloud). Reconnect to bring back any still in Dropbox.'}
            {(a.provider === 'gdrive' || a.provider === 'box') &&
              ' If its Unicloud folder was deleted, its photos were removed from your library. Reconnect to continue.'}
            {a.provider === 'onedrive' &&
              ' If its app folder was moved to the recycle bin or deleted, its photos were removed from your library. To bring them back, restore the folder first, then reconnect.'}
            {uploadsPaused && ' New uploads are paused until you reconnect.'}
          </span>
          <ConnectButton provider={a.provider} label={`Reconnect ${providerLabels[a.provider]}`} className="px-3! py-1! text-sm" />
        </div>
      ))}
    </div>
  )
}
