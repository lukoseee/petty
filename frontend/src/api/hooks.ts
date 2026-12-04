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
  library: (provider?: ProviderName) => ['media', 'list', provider ?? 'all'] as const,
  mediaItem: (id: string) => ['media', 'item', id] as const,
  me: ['me'] as const,
}

/** Name and email saved from the id token at login. */
export function useMe() {
  return useQuery({
    queryKey: keys.me,
    queryFn: () => unwrap(api.GET('/me')),
    staleTime: Infinity,
  })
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

/** Live storage usage of each account, in the same order. */
export function useAccountQuotas(accounts: ProviderAccount[]) {
  const qc = useQueryClient()
  return useQueries({ queries: accounts.map((a) => quotaQuery(qc, a.id, a.status === 'active')) })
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

/**
 * The library (or the part stored at one provider), paged by cursor. Polls
 * quickly while anything is processing, slowly otherwise.
 */
export function useLibrary(provider?: ProviderName) {
  return useInfiniteQuery({
    queryKey: keys.library(provider),
    queryFn: ({ pageParam }) =>
      unwrap(api.GET('/media', { params: { query: { limit: PAGE_SIZE, cursor: pageParam, provider } } })),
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

/** Drops deleted items from every cached library page right away. */
function dropFromLibraries(qc: QueryClient, ids: Set<string>) {
  qc.setQueriesData<InfiniteData<MediaPage>>({ queryKey: ['media', 'list'] }, (data) =>
    data && { ...data, pages: data.pages.map((p) => ({ ...p, items: p.items.filter((m) => !ids.has(m.id)) })) },
  )
}

function afterDelete(qc: QueryClient) {
  void qc.invalidateQueries({ queryKey: keys.media })
  void qc.invalidateQueries({ queryKey: keys.accounts })
  void qc.invalidateQueries({ queryKey: ['provider-quota'] })
}

export function useDeleteMedia() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => unwrap(api.DELETE('/media/{id}', { params: { path: { id } } })),
    onSuccess: (_d, id) => {
      dropFromLibraries(qc, new Set([id]))
      afterDelete(qc)
    },
  })
}

/**
 * Deletes several items, a few at a time (each delete also removes the file
 * from its storage). Resolves with the ids that could not be deleted.
 */
export function useDeleteMany() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (ids: string[]) => {
      const failed: string[] = []
      const deleted = new Set<string>()
      let next = 0
      const worker = async () => {
        while (next < ids.length) {
          const id = ids[next++]!
          try {
            await unwrap(api.DELETE('/media/{id}', { params: { path: { id } } }))
            deleted.add(id)
          } catch (err) {
            // Already gone counts as deleted.
            if (err instanceof ApiError && err.status === 404) deleted.add(id)
            else failed.push(id)
          }
        }
      }
      await Promise.all(Array.from({ length: Math.min(4, ids.length) }, worker))
      dropFromLibraries(qc, deleted)
      return failed
    },
    onSettled: () => afterDelete(qc),
  })
}

export function useRetryMedia() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => unwrap(api.POST('/media/{id}/retry', { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: keys.media }),
  })
}
