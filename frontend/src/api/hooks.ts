import { useInfiniteQuery, useMutation, useQuery, useQueryClient, type InfiniteData } from '@tanstack/react-query'
import { api, unwrap, type Media, type MediaPage, type ProviderName } from './client'

export const keys = {
  account: ['provider-account'] as const,
  media: ['media'] as const,
  mediaItem: (id: string) => ['media', 'item', id] as const,
}

export function useProviderAccount() {
  return useQuery({
    queryKey: keys.account,
    queryFn: () => unwrap(api.GET('/providers/account')),
    staleTime: 60_000,
    // The worker can flag the account as needing re-authorization at any
    // time; keep checking so the reconnect banner appears promptly.
    refetchInterval: 60_000,
    refetchOnWindowFocus: true,
  })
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
    mutationFn: () => unwrap(api.DELETE('/providers/account')),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.account })
      void qc.invalidateQueries({ queryKey: keys.media })
    },
  })
}

const PAGE_SIZE = 200

function hasUnfinished(pages: { items: Media[] }[] | undefined) {
  return !!pages?.some((p) => p.items.some((m) => m.status === 'pending' || m.status === 'processing'))
}

/** The whole library, paged by cursor. Polls while anything is still processing. */
export function useLibrary() {
  return useInfiniteQuery({
    queryKey: keys.media,
    queryFn: ({ pageParam }) =>
      unwrap(api.GET('/media', { params: { query: { limit: PAGE_SIZE, cursor: pageParam } } })),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.nextCursor,
    refetchInterval: (q) => (hasUnfinished(q.state.data?.pages) ? 3000 : false),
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
      void qc.invalidateQueries({ queryKey: keys.account })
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
