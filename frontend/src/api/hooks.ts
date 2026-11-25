import {
  useInfiniteQuery,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query'
import { ApiError, api, unwrap, type Media, type MediaPage, type ProviderAccount, type ProviderName } from './client'

export const keys = {
  accounts: ['provider-accounts'] as const,
  providers: ['providers'] as const,
  quota: (id: string) => ['provider-quota', id] as const,
  media: ['media'] as const,
  mediaItem: (id: string) => ['media', 'item', id] as const,
}

/** Linked accounts, in the order uploads fill them. */
export function useProviderAccounts() {
  return useQuery({
    queryKey: keys.accounts,
    queryFn: () => unwrap(api.GET('/providers/accounts')),
    select: (data) => data.accounts,
    staleTime: 5_000,
    // The backend can flag an account as needing re-authorization at any
    // time (e.g. a Dropbox app folder deleted); a cheap database read, so
    // check often enough for the reconnect banner to appear promptly.
    refetchInterval: 5_000,
    refetchOnWindowFocus: true,
  })
}

/** Providers configured on this server, which accounts can be linked from. */
export function useProviders() {
  return useQuery({
    queryKey: keys.providers,
    queryFn: () => unwrap(api.GET('/providers')),
    select: (data) => data.providers,
    staleTime: 5 * 60_000,
  })
}

function quotaQuery(qc: QueryClient, id: string, enabled: boolean) {
  return {
    queryKey: keys.quota(id),
    queryFn: async () => {
      try {
        return await unwrap(api.GET('/providers/accounts/{id}/quota', { params: { path: { id } } }))
      } catch (err) {
        // 409: the provider rejected the credentials and the server flagged
        // the account, so refresh the accounts to show the reconnect banner.
        if (err instanceof ApiError && err.status === 409) void qc.invalidateQueries({ queryKey: keys.accounts })
        throw err
      }
    },
    enabled,
    // Uploads land in the account in the background, so re-read it soon.
    staleTime: 30_000,
    refetchInterval: 60_000,
    retry: false,
  }
}

/** Live storage usage of one account; only fetched where it is shown. */
export function useProviderQuota(id: string, enabled: boolean) {
  return useQuery(quotaQuery(useQueryClient(), id, enabled))
}

/**
 * Storage across all linked accounts. Accounts without a reported limit (or
 * whose quota could not be read) are left out of both totals and listed in
 * `unreported`.
 */
export function useCombinedQuota(accounts: ProviderAccount[]) {
  const qc = useQueryClient()
  const results = useQueries({
    queries: accounts.map((a) => quotaQuery(qc, a.id, a.status === 'active')),
  })
  let used = 0
  let total = 0
  const unreported: string[] = []
  let isPending = false
  accounts.forEach((account, i) => {
    const r = results[i]
    const active = account.status === 'active'
    if (r?.data && r.data.totalBytes > 0) {
      used += r.data.usedBytes
      total += r.data.totalBytes
    } else if (active && r?.isPending) {
      isPending = true
    } else {
      unreported.push(account.displayName)
    }
  })
  return { used, total, unreported, isPending }
}

/** Starts the OAuth flow by navigating to the provider's consent page. */
export function useConnectProvider(name: ProviderName) {
  return useMutation({
    mutationFn: () => unwrap(api.GET('/providers/{name}/connect', { params: { path: { name } } })),
    onSuccess: ({ url }) => window.location.assign(url),
  })
}

export function useUnlinkAccount() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => unwrap(api.DELETE('/providers/accounts/{id}', { params: { path: { id } } })),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.accounts })
      void qc.invalidateQueries({ queryKey: keys.media })
    },
  })
}

const PAGE_SIZE = 200

function hasUnfinished(pages: { items: Media[] }[] | undefined) {
  // Items waiting for space retry only every few minutes, so no need to poll for them.
  return !!pages?.some((p) =>
    p.items.some((m) => (m.status === 'pending' || m.status === 'processing') && !m.waitingForSpace),
  )
}

/** The whole library, paged by cursor. Polls quickly while anything is processing, slowly otherwise. */
export function useLibrary() {
  return useInfiniteQuery({
    queryKey: keys.media,
    queryFn: ({ pageParam }) =>
      unwrap(api.GET('/media', { params: { query: { limit: PAGE_SIZE, cursor: pageParam } } })),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.nextCursor,
    // Fast while uploads are processing; otherwise a slow check so files added
    // or deleted directly in a storage account (synced by the backend from
    // webhooks) show up without a reload.
    refetchInterval: (q) => (hasUnfinished(q.state.data?.pages) ? 3000 : 30_000),
    refetchOnWindowFocus: true,
  })
}

export function useMediaItem(id: string, enabled: boolean) {
  return useQuery({
    queryKey: keys.mediaItem(id),
    queryFn: () => unwrap(api.GET('/media/{id}', { params: { path: { id } } })),
    enabled,
  })
}

export function useDeleteMedia() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => unwrap(api.DELETE('/media/{id}', { params: { path: { id } } })),
    onSuccess: (_d, id) => {
      // Drop it from the cached pages right away, then refetch in the background.
      qc.setQueryData<InfiniteData<MediaPage>>(keys.media, (data) =>
        data && { ...data, pages: data.pages.map((p) => ({ ...p, items: p.items.filter((m) => m.id !== id) })) },
      )
      void qc.invalidateQueries({ queryKey: keys.media })
      void qc.invalidateQueries({ queryKey: keys.accounts })
      void qc.invalidateQueries({ queryKey: ['provider-quota'] })
    },
  })
}

export function useRetryMedia() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => unwrap(api.POST('/media/{id}/retry', { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.media }),
  })
}
