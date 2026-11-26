import { useWindowVirtualizer } from '@tanstack/react-virtual'
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from 'react'
import type { Media } from '../api/client'
import { Tile } from './Tile'

const GAP = 4
const TARGET_TILE = 200
type Row = { key: string; items: Media[] }

/** Splits the items into rows of tiles, in the order the server returned them. */
function buildRows(items: Media[], columns: number): Row[] {
  const rows: Row[] = []
  for (let k = 0; k < items.length; k += columns) {
    const chunk = items.slice(k, k + columns)
    rows.push({ key: `r-${chunk[0]!.id}`, items: chunk })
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
  selecting: boolean
  selected: Set<string>
  /** range: extend the selection from the last toggled tile (shift-click). */
  onToggle: (id: string, range: boolean) => void
}

export function LibraryGrid({ items, onOpen, onEndReached, selecting, selected, onToggle }: Props) {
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
    estimateSize: () => tile + GAP,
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
            <div className="flex" style={{ gap: GAP }}>
              {row.items.map((m) => (
                <Tile
                  key={m.id}
                  item={m}
                  size={tile}
                  onOpen={onOpen}
                  selecting={selecting}
                  selected={selected.has(m.id)}
                  onToggle={onToggle}
                />
              ))}
            </div>
          </div>
        )
      })}
    </div>
  )
}
