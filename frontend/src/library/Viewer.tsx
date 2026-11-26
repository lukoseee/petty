import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { useLocation, useNavigate, useOutletContext, useParams } from 'react-router'
import { ApiError, originalUrl, thumbnailUrl, type Media } from '../api/client'
import { keys, useDeleteMedia, useMediaItem } from '../api/hooks'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Icon } from '../components/Icon'
import { icons } from '../components/icons'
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

  const { search } = useLocation()
  const close = useCallback(() => navigate(`/library${search}`, { replace: true }), [navigate, search])
  const go = useCallback((m?: Media) => m && navigate(`/library/photo/${m.id}${search}`, { replace: true }), [navigate, search])
  const [confirming, setConfirming] = useState(false)

  useEffect(() => {
    if (confirming) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') close()
      else if (e.key === 'ArrowLeft') go(prev)
      else if (e.key === 'ArrowRight') go(next)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [close, go, prev, next, confirming])

  useEffect(() => {
    const overflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    return () => {
      document.body.style.overflow = overflow
    }
  }, [])

  const onDelete = () => {
    if (!item) return
    const after = next ?? prev
    del.mutate(item.id, {
      onSuccess: () => {
        setConfirming(false)
        if (after) go(after)
        else close()
      },
    })
  }

  return (
    <div className="animate-fade-in fixed inset-0 z-50 flex flex-col bg-ink-950" role="dialog" aria-modal="true" aria-label="Viewer">
      <div className="absolute inset-x-0 top-0 z-10 p-3">
        <div className="glass flex items-center gap-2 rounded-full p-1.5">
          <IconButton label="Close" onClick={close}>
            {icons.close}
          </IconButton>
          {item && (
            <div className="min-w-0 px-1">
              <div className="truncate text-sm font-medium tracking-tight">{item.filename}</div>
              <div className="truncate text-xs text-ink-300 tabular-nums">
                {fullDate(item.takenAt)}
                {item.width && item.height ? ` · ${item.width}×${item.height}` : ''} · {formatBytes(item.sizeBytes)}
              </div>
            </div>
          )}
          <div className="ml-auto flex items-center">
            {item && (
              <IconButton label="Delete" onClick={() => setConfirming(true)} disabled={del.isPending}>
                {icons.trash}
              </IconButton>
            )}
          </div>
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 items-center justify-center">
        {!item ? (
          fallback.isError ? <p className="text-ink-300">This item no longer exists</p> : <Spinner className="h-7 w-7" />
        ) : item.kind === 'video' ? (
          <VideoView key={item.id} item={item} />
        ) : (
          <PhotoView key={item.id} item={item} />
        )}
        {prev && <NavButton side="left" onClick={() => go(prev)} />}
        {next && <NavButton side="right" onClick={() => go(next)} />}
      </div>

      {del.error && !confirming && (
        <div className="absolute inset-x-0 bottom-6 flex justify-center">
          <p className="glass rounded-full px-4 py-2 text-sm text-danger">
            {del.error instanceof ApiError ? del.error.message : 'Could not delete this item.'}
          </p>
        </div>
      )}

      {confirming && item && (
        <ConfirmDialog
          title="Delete this item?"
          confirmLabel={del.isPending ? 'Deleting…' : 'Delete'}
          busy={del.isPending}
          onConfirm={onDelete}
          onCancel={() => setConfirming(false)}
        >
          It is also removed from your cloud storage.
        </ConfirmDialog>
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
        {failed && <p className="glass rounded-full px-3 py-1 text-xs text-danger">Couldn't load the original</p>}
        {ready && !original && (
          <button
            type="button"
            onClick={() => {
              setFailed(false)
              setLoading(true)
              setOriginal(true)
            }}
            className="glass btn h-9 rounded-full"
          >
            Original
          </button>
        )}
        {original && !loading && <p className="glass rounded-full px-3 py-1 text-xs text-ink-300">Original</p>}
      </div>
    </>
  )
}

function VideoView({ item }: { item: Media }) {
  const [failed, setFailed] = useState(false)
  const onOriginalError = useOriginalError()
  if (item.status !== 'ready') return <Unavailable item={item} />
  if (failed) return <p className="text-ink-300">Couldn't play this video</p>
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
    <div className="flex flex-col items-center gap-3 text-ink-300">
      {item.status === 'failed' ? (
        <p>This item couldn't be processed.{item.lastError ? ` (${item.lastError})` : ''}</p>
      ) : item.waitingForSpace ? (
        <p>Waiting for storage space</p>
      ) : (
        <>
          <Spinner className="h-8 w-8" />
          <p>Processing…</p>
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
      className="btn btn-icon text-ink-100 hover:bg-ink-100/10"
    >
      <Icon>{children}</Icon>
    </button>
  )
}

function NavButton({ side, onClick }: { side: 'left' | 'right'; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-label={side === 'left' ? 'Previous' : 'Next'}
      onClick={onClick}
      className={`glass absolute top-1/2 flex h-11 w-11 -translate-y-1/2 items-center justify-center rounded-full text-ink-100 opacity-80 transition-opacity hover:opacity-100 ${
        side === 'left' ? 'left-4' : 'right-4'
      }`}
    >
      <Icon>{side === 'left' ? icons.left : icons.right}</Icon>
    </button>
  )
}
