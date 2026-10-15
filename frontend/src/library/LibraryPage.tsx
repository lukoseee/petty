import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from 'react'
import { Outlet, useNavigate, useSearchParams } from 'react-router'
import { useLibrary } from '../api/hooks'
import { Spinner } from '../components/Spinner'
import { useUploads } from '../upload/context'
import { LibraryGrid } from './LibraryGrid'

export function LibraryPage() {
  const library = useLibrary()
  const navigate = useNavigate()
  const { addFiles } = useUploads()
  const inputRef = useRef<HTMLInputElement>(null)
  const [dragging, setDragging] = useState(false)
  const dragDepth = useRef(0)
  const [params, setParams] = useSearchParams()

  const items = useMemo(() => library.data?.pages.flatMap((p) => p.items) ?? [], [library.data])
  const { hasNextPage, isFetchingNextPage, fetchNextPage } = library
  const onEndReached = useCallback(() => {
    if (hasNextPage && !isFetchingNextPage) void fetchNextPage()
  }, [hasNextPage, isFetchingNextPage, fetchNextPage])
  const onOpen = useCallback((id: string) => navigate(`/library/photo/${id}`), [navigate])

  // "?connect=connected" after the OAuth round trip: show once, then tidy the URL.
  const [notice, setNotice] = useState(() => (params.get('connect') === 'connected' ? 'Dropbox connected.' : null))
  useEffect(() => {
    if (params.has('connect')) {
      params.delete('connect')
      setParams(params, { replace: true })
    }
  }, [params, setParams])

  const hasFiles = (e: DragEvent) => e.dataTransfer.types.includes('Files')
  const onDragEnter = (e: DragEvent) => {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragDepth.current++
    setDragging(true)
  }
  const onDragLeave = (e: DragEvent) => {
    if (!hasFiles(e)) return
    dragDepth.current = Math.max(0, dragDepth.current - 1)
    if (dragDepth.current === 0) setDragging(false)
  }
  const onDrop = (e: DragEvent) => {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragDepth.current = 0
    setDragging(false)
    addFiles(e.dataTransfer.files)
  }

  return (
    <main
      className="mx-auto max-w-[1800px] px-4 pb-24 sm:px-6"
      onDragEnter={onDragEnter}
      onDragOver={(e) => hasFiles(e) && e.preventDefault()}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      <div className="flex items-center gap-4 pt-6 pb-2">
        <h1 className="text-2xl font-semibold">Photos</h1>
        {items.length > 0 && (
          <span className="text-sm text-neutral-500">
            {items.length.toLocaleString()}
            {hasNextPage ? '+' : ''} items
          </span>
        )}
        <button
          type="button"
          onClick={() => inputRef.current?.click()}
          className="ml-auto inline-flex items-center gap-2 rounded-lg bg-white/10 px-3.5 py-2 text-sm font-medium hover:bg-white/15"
        >
          <svg viewBox="0 0 24 24" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden>
            <path d="M12 16V4m0 0-4 4m4-4 4 4M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3" />
          </svg>
          Upload
        </button>
        <input
          ref={inputRef}
          type="file"
          multiple
          accept="image/*,video/*,.heic,.heif"
          className="hidden"
          data-testid="file-input"
          onChange={(e) => {
            if (e.target.files) addFiles(e.target.files)
            e.target.value = ''
          }}
        />
      </div>

      {notice && (
        <div className="mb-2 flex items-center justify-between rounded-lg bg-emerald-500/10 px-3 py-2 text-sm text-emerald-300">
          {notice}
          <button type="button" onClick={() => setNotice(null)} className="text-emerald-300/70 hover:text-emerald-200" aria-label="Dismiss">
            ✕
          </button>
        </div>
      )}

      {library.isPending ? (
        <div className="flex justify-center py-24">
          <Spinner className="h-8 w-8" />
        </div>
      ) : library.isError ? (
        <div className="py-24 text-center text-neutral-400">
          Couldn't load your library.{' '}
          <button type="button" className="text-blue-400 hover:underline" onClick={() => void library.refetch()}>
            Try again
          </button>
        </div>
      ) : items.length === 0 ? (
        <EmptyState onPick={() => inputRef.current?.click()} />
      ) : (
        <LibraryGrid items={items} onOpen={onOpen} onEndReached={onEndReached} />
      )}

      {isFetchingNextPage && (
        <div className="flex justify-center py-6">
          <Spinner />
        </div>
      )}

      {dragging && (
        <div className="pointer-events-none fixed inset-0 z-50 flex items-center justify-center bg-neutral-950/80 backdrop-blur-sm">
          <div className="rounded-2xl border-2 border-dashed border-blue-400/60 px-16 py-12 text-center">
            <p className="text-lg font-medium">Drop to upload</p>
            <p className="mt-1 text-sm text-neutral-400">Photos and videos</p>
          </div>
        </div>
      )}

      <Outlet context={items} />
    </main>
  )
}

function EmptyState({ onPick }: { onPick: () => void }) {
  return (
    <div className="mt-10 flex flex-col items-center rounded-2xl border border-dashed border-white/10 px-6 py-24 text-center">
      <div className="mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-white/5 text-neutral-400">
        <svg viewBox="0 0 24 24" className="h-7 w-7" fill="none" stroke="currentColor" strokeWidth="1.6" aria-hidden>
          <rect x="3" y="3" width="18" height="18" rx="3" />
          <circle cx="8.5" cy="8.5" r="1.8" />
          <path d="m21 15-5-5L5 21" />
        </svg>
      </div>
      <h2 className="text-lg font-medium">Your library is empty</h2>
      <p className="mt-1 text-sm text-neutral-400">Drag photos and videos here, or</p>
      <button type="button" onClick={onPick} className="mt-4 rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium hover:bg-blue-500">
        Choose files
      </button>
    </div>
  )
}
