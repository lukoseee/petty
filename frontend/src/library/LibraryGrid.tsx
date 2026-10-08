import { useWindowVirtualizer } from '@tanstack/react-virtual'
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from 'react'
import type { Media } from '../api/client'
import { dayKey, dayLabel } from '../lib/dates'
import { Tile } from './Tile'

const GAP = 3
const TARGET_TILE = 190
const HEADER_HEIGHT = 52

type Row =
  | { kind: 'header'; key: string; label: string; count: number }
  | { kind: 'items'; key: string; items: Media[] }

/** Splits the (already date-sorted) items into day headers and rows of tiles. */
function buildRows(items: Media[], columns: number): Row[] {
  const rows: Row[] = []
  let i = 0
  while (i < items.length) {
    const day = dayKey(items[i]!.takenAt)
    let j = i
    while (j < items.length && dayKey(items[j]!.takenAt) === day) j++
    rows.push({ kind: 'header', key: `h-${day}`, label: dayLabel(items[i]!.takenAt), count: j - i })
    for (let k = i; k < j; k += columns) {
      const chunk = items.slice(k, Math.min(k + columns, j))
      rows.push({ kind: 'items', key: `r-${chunk[0]!.id}`, items: chunk })
    }
    i = j
  }
  return rows
}

function useWidth(ref: RefObject<HTMLElement | null>) {
  const [width, setWidth] = useState(0)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    setWidth(el.clientWidth)
    const ro = new ResizeObserver(([entry]) => entry && setWidth(entry.contentRect.width))
    ro.observe(el)
    return () => ro.disconnect()
  }, [ref])
  return width
}

interface Props {
  items: Media[]
  onOpen: (id: string) => void
  onEndReached: () => void
}

export function LibraryGrid({ items, onOpen, onEndReached }: Props) {
  const containerRef = useRef<HTMLDivElement>(null)
  const width = useWidth(containerRef)
  const columns = Math.max(2, Math.round((width + GAP) / (TARGET_TILE + GAP)))
  const tile = width > 0 ? Math.floor((width - GAP * (columns - 1)) / columns) : TARGET_TILE
  const rows = useMemo(() => buildRows(items, columns), [items, columns])

  const [scrollMargin, setScrollMargin] = useState(0)
  useLayoutEffect(() => {
    setScrollMargin(containerRef.current?.offsetTop ?? 0)
  }, [])

  // TanStack Virtual is not React Compiler-compatible; this component is
  // not memoized by the compiler, which is fine.
  // oxlint-disable-next-line react/incompatible-library
  const virtualizer = useWindowVirtualizer({
    count: rows.length,
    estimateSize: (i) => (rows[i]?.kind === 'header' ? HEADER_HEIGHT : tile + GAP),
    overscan: 6,
    scrollMargin,
    getItemKey: (i) => rows[i]?.key ?? i,
  })

  // Row heights change with the column count.
  useEffect(() => {
    virtualizer.measure()
  }, [tile, virtualizer])

  const virtualRows = virtualizer.getVirtualItems()
  const lastIndex = virtualRows.at(-1)?.index ?? 0
  useEffect(() => {
    if (rows.length > 0 && lastIndex >= rows.length - 8) onEndReached()
  }, [lastIndex, rows.length, onEndReached])

  return (
    <div ref={containerRef} className="relative w-full" style={{ height: virtualizer.getTotalSize() }}>
      {virtualRows.map((vr) => {
        const row = rows[vr.index]!
        return (
          <div
            key={vr.key}
            className="absolute top-0 left-0 w-full"
            style={{ height: vr.size, transform: `translateY(${vr.start - scrollMargin}px)` }}
          >
            {row.kind === 'header' ? (
              <h2 className="flex h-full items-end gap-2 pb-2.5 text-sm font-medium text-neutral-200">
                {row.label}
                <span className="font-normal text-neutral-500">{row.count}</span>
              </h2>
            ) : (
              <div className="flex" style={{ gap: GAP }}>
                {row.items.map((m) => (
                  <Tile key={m.id} item={m} size={tile} onOpen={onOpen} />
                ))}
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}
