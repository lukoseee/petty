import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { useNavigate, useOutletContext, useParams } from 'react-router'
import { ApiError, originalUrl, thumbnailUrl, type Media } from '../api/client'
import { keys, useDeleteMedia, useMediaItem } from '../api/hooks'
import { Spinner } from '../components/Spinner'
import { fullDate } from '../lib/dates'
import { formatBytes } from '../lib/format'

/** Full-screen viewer, rendered over the library grid. */
export function Viewer() {
  const { id = '' } = useParams()
  const items = useOutletContext<Media[]>()
  const navigate = useNavigate()
  const index = items.findIndex((m) => m.id === id)
  const del = useDeleteMedia()
  // Items outside the loaded pages (e.g. a deep link) are fetched directly;
  // an item we just deleted is not.
  const fallback = useMediaItem(id, index < 0 && del.variables !== id)
  const item = index >= 0 ? items[index] : fallback.data
  const prev = index > 0 ? items[index - 1] : undefined
  const next = index >= 0 && index < items.length - 1 ? items[index + 1] : undefined

  const close = useCallback(() => navigate('/library', { replace: true }), [navigate])
  const go = useCallback((m?: Media) => m && navigate(`/library/photo/${m.id}`, { replace: true }), [navigate])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') close()
      else if (e.key === 'ArrowLeft') go(prev)
      else if (e.key === 'ArrowRight') go(next)
    }
    window.addEventListener('keydown', onKey)
    const overflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = overflow
    }
  }, [close, go, prev, next])

  const onDelete = () => {
    if (!item || !window.confirm(`Delete "${item.filename}"? It will also be removed from your storage.`)) return
    const after = next ?? prev
    del.mutate(item.id, { onSuccess: () => (after ? go(after) : close()) })
  }

  return (
    <div className="fixed inset-0 z-50 flex flex-col bg-black" role="dialog" aria-modal="true" aria-label="Viewer">
      <div className="absolute inset-x-0 top-0 z-10 flex items-center gap-2 bg-gradient-to-b from-black/80 to-transparent px-3 py-3">
        <IconButton label="Close" onClick={close}>
          <path d="M6 6l12 12M18 6 6 18" />
        </IconButton>
        {item && (
          <div className="min-w-0 px-2">
            <div className="truncate text-sm font-medium">{item.filename}</div>
            <div className="text-xs text-neutral-400">
              {fullDate(item.takenAt)}
              {item.width && item.height ? ` · ${item.width}×${item.height}` : ''} · {formatBytes(item.sizeBytes)}
            </div>
          </div>
        )}
        <div className="ml-auto flex items-center gap-1">
          {item && (
            <IconButton label="Delete" onClick={onDelete} disabled={del.isPending}>
              <path d="M4 7h16M10 11v6M14 11v6M5 7l1 12a2 2 0 0 0 2 2h8a2 2 0 0 0 2-2l1-12M9 7V4h6v3" />
            </IconButton>
          )}
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 items-center justify-center">
        {!item ? (
          fallback.isError ? <p className="text-neutral-400">This item no longer exists.</p> : <Spinner className="h-8 w-8" />
        ) : item.kind === 'video' ? (
          <VideoView key={item.id} item={item} />
        ) : (
          <PhotoView key={item.id} item={item} />
        )}
        {prev && <NavButton side="left" onClick={() => go(prev)} />}
        {next && <NavButton side="right" onClick={() => go(next)} />}
      </div>

      {del.error && (
        <div className="absolute inset-x-0 bottom-6 flex justify-center">
          <p className="rounded-lg bg-red-500/20 px-3 py-2 text-sm text-red-200">
            {del.error instanceof ApiError ? del.error.message : 'Could not delete this item.'}
          </p>
        </div>
      )}
    </div>
  )
}

function useOriginalError() {
  const qc = useQueryClient()
  // The original is a redirect we cannot inspect from <img>/<video>; a
  // failure often means access to the account was lost, so refresh the
  // accounts to surface the reconnect banner if so.
  return useCallback(() => void qc.invalidateQueries({ queryKey: keys.accounts }), [qc])
}

function PhotoView({ item }: { item: Media }) {
  const [original, setOriginal] = useState(false)
  const [loading, setLoading] = useState(true)
  const [failed, setFailed] = useState(false)
  const onOriginalError = useOriginalError()
  const ready = item.status === 'ready'

  if (!item.hasThumbnail && !original) {
    return <Unavailable item={item} />
  }
  const src = original ? originalUrl(item.id) : thumbnailUrl(item.id, 'preview_1600')
  return (
    <>
      <img
        key={src}
        src={src}
        alt={item.filename}
        className="max-h-full max-w-full object-contain select-none"
        onLoad={() => setLoading(false)}
        onError={() => {
          setLoading(false)
          if (original) {
            setFailed(true)
            setOriginal(false)
            onOriginalError()
          }
        }}
      />
      {loading && (
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
          <Spinner className="h-8 w-8" />
        </div>
      )}
      <div className="absolute bottom-5 flex flex-col items-center gap-2">
        {failed && <p className="rounded bg-black/60 px-2 py-1 text-xs text-red-300">Couldn't load the original.</p>}
        {ready && !original && (
          <button
            type="button"
            onClick={() => {
              setFailed(false)
              setLoading(true)
              setOriginal(true)
            }}
            className="rounded-full bg-black/60 px-4 py-1.5 text-sm text-neutral-100 ring-1 ring-white/15 backdrop-blur hover:bg-black/80"
          >
            Load full original
          </button>
        )}
        {original && !loading && <p className="rounded bg-black/60 px-2 py-1 text-xs text-neutral-300">Showing original</p>}
      </div>
    </>
  )
}

function VideoView({ item }: { item: Media }) {
  const [failed, setFailed] = useState(false)
  const onOriginalError = useOriginalError()
  if (item.status !== 'ready') return <Unavailable item={item} />
  if (failed) return <p className="text-neutral-400">Couldn't play this video from your storage.</p>
  return (
    <video
      src={originalUrl(item.id)}
      poster={item.hasThumbnail ? thumbnailUrl(item.id, 'preview_1600') : undefined}
      controls
      autoPlay
      playsInline
      className="max-h-full max-w-full"
      onError={() => {
        setFailed(true)
        onOriginalError()
      }}
    />
  )
}

function Unavailable({ item }: { item: Media }) {
  return (
    <div className="flex flex-col items-center gap-3 text-neutral-400">
      {item.status === 'failed' ? (
        <p>This item couldn't be processed.{item.lastError ? ` (${item.lastError})` : ''}</p>
      ) : item.waitingForSpace ? (
        <p>Waiting for storage space. Free up space or connect another account.</p>
      ) : (
        <>
          <Spinner className="h-8 w-8" />
          <p>Still processing…</p>
        </>
      )}
    </div>
  )
}

function IconButton({ label, onClick, disabled, children }: { label: string; onClick: () => void; disabled?: boolean; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      onClick={onClick}
      disabled={disabled}
      className="rounded-full p-2 text-neutral-200 hover:bg-white/10 disabled:opacity-50"
    >
      <svg viewBox="0 0 24 24" className="h-5 w-5" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
        {children}
      </svg>
    </button>
  )
}

function NavButton({ side, onClick }: { side: 'left' | 'right'; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-label={side === 'left' ? 'Previous' : 'Next'}
      onClick={onClick}
      className={`absolute top-1/2 -translate-y-1/2 rounded-full bg-black/40 p-3 text-white opacity-70 hover:bg-black/70 hover:opacity-100 ${side === 'left' ? 'left-3' : 'right-3'}`}
    >
      <svg viewBox="0 0 24 24" className="h-6 w-6" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden>
        <path d={side === 'left' ? 'm15 18-6-6 6-6' : 'm9 18 6-6-6-6'} />
      </svg>
    </button>
  )
}
