import { memo, useState } from 'react'
import { ApiError, thumbnailUrl, type Media } from '../api/client'
import { useRetryMedia } from '../api/hooks'
import { Spinner } from '../components/Spinner'
import { formatDuration } from '../lib/format'

interface TileProps {
  item: Media
  size: number
  onOpen: (id: string) => void
}

export const Tile = memo(function Tile({ item, size, onOpen }: TileProps) {
  const [loaded, setLoaded] = useState(false)
  const [broken, setBroken] = useState(false)
  const showImage = item.hasThumbnail && !broken

  return (
    <button
      type="button"
      onClick={() => onOpen(item.id)}
      style={{ width: size, height: size }}
      className="group relative shrink-0 overflow-hidden bg-neutral-900 focus-visible:outline-2 focus-visible:outline-blue-500"
      aria-label={item.filename}
      data-status={item.status}
    >
      {showImage && (
        <img
          src={thumbnailUrl(item.id)}
          alt=""
          loading="lazy"
          decoding="async"
          draggable={false}
          onLoad={() => setLoaded(true)}
          onError={() => setBroken(true)}
          className={`h-full w-full object-cover transition duration-300 group-hover:scale-[1.03] ${loaded ? 'opacity-100' : 'opacity-0'}`}
        />
      )}
      {!showImage && <Placeholder item={item} />}
      {item.kind === 'video' && item.status === 'ready' && (
        <span className="pointer-events-none absolute right-1.5 bottom-1.5 flex items-center gap-1 rounded bg-black/60 px-1.5 py-0.5 text-[11px] font-medium text-white">
          <svg viewBox="0 0 24 24" className="h-3 w-3" fill="currentColor" aria-hidden>
            <path d="M8 5v14l11-7z" />
          </svg>
          {item.durationMs != null && formatDuration(item.durationMs)}
        </span>
      )}
      {showImage && item.status !== 'ready' && item.status !== 'failed' && !item.waitingForSpace && (
        <span className="absolute top-1.5 right-1.5 rounded-full bg-black/60 p-1">
          <Spinner className="h-3.5 w-3.5" />
        </span>
      )}
      {showImage && item.waitingForSpace && (
        <span className="absolute inset-x-0 bottom-0">
          <WaitingForSpace item={item} />
        </span>
      )}
      <span className="pointer-events-none absolute inset-0 bg-black/0 transition group-hover:bg-black/10" />
    </button>
  )
})

function Placeholder({ item }: { item: Media }) {
  if (item.status === 'failed') return <FailedPlaceholder item={item} />
  if (item.waitingForSpace) {
    return (
      <div className="flex h-full w-full items-center justify-center">
        <WaitingForSpace item={item} />
      </div>
    )
  }
  if (item.status === 'pending' || item.status === 'processing') {
    return (
      <div className="flex h-full w-full flex-col items-center justify-center gap-2 text-xs text-neutral-500">
        <Spinner />
        <span>{item.status === 'pending' ? 'Waiting…' : 'Processing…'}</span>
      </div>
    )
  }
  return (
    <div className="flex h-full w-full items-center justify-center text-neutral-600">
      <svg viewBox="0 0 24 24" className="h-8 w-8" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden>
        <rect x="3" y="3" width="18" height="18" rx="2" />
        <circle cx="8.5" cy="8.5" r="1.5" />
        <path d="m21 15-5-5L5 21" />
      </svg>
    </div>
  )
}

/** The file is on the server but no account has room. */
function WaitingForSpace({ item }: { item: Media }) {
  return (
    <div className="flex w-full flex-col items-center gap-1.5 bg-black/70 p-2 text-center text-xs text-amber-200">
      <span>Waiting for storage space</span>
      <RetryButton item={item} />
    </div>
  )
}

function FailedPlaceholder({ item }: { item: Media }) {
  return (
    <div className="flex h-full w-full flex-col items-center justify-center gap-2 bg-red-950/30 p-2 text-center text-xs text-red-300">
      <svg viewBox="0 0 24 24" className="h-6 w-6" fill="none" stroke="currentColor" strokeWidth="1.8" aria-hidden>
        <circle cx="12" cy="12" r="9" />
        <path d="M12 7v6M12 16.5v.5" />
      </svg>
      <span className="line-clamp-2" title={item.lastError}>
        Couldn't process
      </span>
      <RetryButton item={item} />
    </div>
  )
}

function RetryButton({ item }: { item: Media }) {
  const retry = useRetryMedia()
  return (
    <>
      <span
        role="button"
        tabIndex={0}
        onClick={(e) => {
          e.stopPropagation()
          retry.mutate(item.id)
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.stopPropagation()
            retry.mutate(item.id)
          }
        }}
        className="rounded-md bg-white/10 px-2 py-1 text-neutral-100 hover:bg-white/20"
      >
        {retry.isPending ? 'Retrying…' : 'Retry'}
      </span>
      {retry.error instanceof ApiError && <span>{retry.error.message}</span>}
    </>
  )
}
