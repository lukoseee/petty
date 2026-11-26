import { memo, useState, type MouseEvent } from 'react'
import { ApiError, thumbnailUrl, type Media } from '../api/client'
import { useRetryMedia } from '../api/hooks'
import { Icon } from '../components/Icon'
import { icons } from '../components/icons'
import { Spinner } from '../components/Spinner'
import { formatDuration } from '../lib/format'

interface TileProps {
  item: Media
  size: number
  onOpen: (id: string) => void
  selecting: boolean
  selected: boolean
  onToggle: (id: string, range: boolean) => void
}

export const Tile = memo(function Tile({ item, size, onOpen, selecting, selected, onToggle }: TileProps) {
  const [loaded, setLoaded] = useState(false)
  const [broken, setBroken] = useState(false)
  const showImage = item.hasThumbnail && !broken

  const onClick = (e: MouseEvent) => {
    if (selecting) onToggle(item.id, e.shiftKey)
    else onOpen(item.id)
  }

  return (
    <button
      type="button"
      onClick={onClick}
      style={{ width: size, height: size }}
      className="group relative shrink-0 overflow-hidden rounded-[6px] bg-ink-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ink-300"
      aria-label={item.filename}
      aria-pressed={selecting ? selected : undefined}
      data-status={item.status}
    >
      <span
        className={`absolute inset-0 overflow-hidden transition-transform duration-150 ease-out ${
          selected ? 'scale-[0.9] rounded-[6px]' : ''
        }`}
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
            className={`h-full w-full object-cover transition-opacity duration-300 ${loaded ? 'opacity-100' : 'opacity-0'}`}
          />
        )}
        {!showImage && <Placeholder item={item} />}
      </span>

      {item.kind === 'video' && item.status === 'ready' && (
        <span className="pointer-events-none absolute right-1.5 bottom-1.5 flex items-center gap-1 rounded-full bg-ink-950/70 px-2 py-0.5 text-[11px] font-medium text-ink-100 tabular-nums">
          <Icon className="h-2.5 w-2.5">{icons.play}</Icon>
          {item.durationMs != null && formatDuration(item.durationMs)}
        </span>
      )}
      {showImage && item.status !== 'ready' && item.status !== 'failed' && !item.waitingForSpace && (
        <span className="absolute top-1.5 right-1.5 rounded-full bg-ink-950/70 p-1">
          <Spinner className="h-3.5 w-3.5" />
        </span>
      )}
      {showImage && item.waitingForSpace && (
        <span className="absolute inset-x-0 bottom-0">
          <WaitingForSpace item={item} />
        </span>
      )}

      {!selecting && <span className="pointer-events-none absolute inset-0 bg-ink-950/0 transition-colors group-hover:bg-ink-950/15" />}
      {selecting && (
        <span
          className={`absolute top-2 left-2 flex h-[22px] w-[22px] items-center justify-center rounded-full transition-colors ${
            selected ? 'bg-ink-100 text-ink-950' : 'bg-ink-950/30 ring-[1.5px] ring-ink-100/90'
          }`}
        >
          {selected && (
            <Icon className="h-3.5 w-3.5" strokeWidth={2.6}>
              {icons.check}
            </Icon>
          )}
        </span>
      )}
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
      <div className="flex h-full w-full items-center justify-center">
        <Spinner />
      </div>
    )
  }
  return (
    <div className="flex h-full w-full items-center justify-center text-ink-600">
      <Icon className="h-7 w-7" strokeWidth={1.4}>
        {icons.photo}
      </Icon>
    </div>
  )
}

/** The file is on the server but no account has room. */
function WaitingForSpace({ item }: { item: Media }) {
  return (
    <div className="flex w-full flex-col items-center gap-1.5 bg-ink-950/80 p-2 text-center text-[11px] text-warn">
      <span>No space left</span>
      <RetryButton item={item} />
    </div>
  )
}

function FailedPlaceholder({ item }: { item: Media }) {
  return (
    <div className="flex h-full w-full flex-col items-center justify-center gap-2 p-2 text-center text-[11px] text-danger" title={item.lastError}>
      <Icon className="h-5 w-5">{icons.alert}</Icon>
      <RetryButton item={item} />
    </div>
  )
}

function RetryButton({ item }: { item: Media }) {
  const retry = useRetryMedia()
  const run = (e: { stopPropagation: () => void }) => {
    e.stopPropagation()
    retry.mutate(item.id)
  }
  return (
    <span
      role="button"
      tabIndex={0}
      onClick={run}
      onKeyDown={(e) => e.key === 'Enter' && run(e)}
      title={retry.error instanceof ApiError ? retry.error.message : undefined}
      className="rounded-full bg-ink-100/10 px-2.5 py-1 text-ink-100 hover:bg-ink-100/20"
    >
      {retry.isPending ? 'Retrying…' : 'Retry'}
    </span>
  )
}
