import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type ReactNode,
} from "react";
import {
  Outlet,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router";
import type { ProviderName } from "../api/client";
import { useDeleteMany, useLibrary, useProviderAccounts } from "../api/hooks";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { Icon } from "../components/Icon";
import { icons } from "../components/icons";
import { ProviderIcon } from "../components/ProviderIcon";
import { Spinner } from "../components/Spinner";
import { providerLabels, providerOrder } from "../lib/providers";
import { useUploads } from "../upload/context";
import { LibraryGrid } from "./LibraryGrid";

export function LibraryPage() {
  const [params, setParams] = useSearchParams();
  const accounts = useProviderAccounts().data ?? [];
  const linkedProviders = providerOrder.filter((p) =>
    accounts.some((a) => a.provider === p),
  );
  const filterParam = params.get("from") as ProviderName | null;
  const filter =
    filterParam && linkedProviders.includes(filterParam)
      ? filterParam
      : undefined;

  const library = useLibrary(filter);
  const navigate = useNavigate();
  const { search } = useLocation();
  const { addFiles } = useUploads();
  const inputRef = useRef<HTMLInputElement>(null);

  const items = useMemo(
    () => library.data?.pages.flatMap((p) => p.items) ?? [],
    [library.data],
  );
  const { hasNextPage, isFetchingNextPage, fetchNextPage } = library;
  const onEndReached = useCallback(() => {
    if (hasNextPage && !isFetchingNextPage) void fetchNextPage();
  }, [hasNextPage, isFetchingNextPage, fetchNextPage]);

  // Selection.
  const [selecting, setSelecting] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const anchor = useRef<number | null>(null);
  const exitSelect = useCallback(() => {
    setSelecting(false);
    setSelected(new Set());
    anchor.current = null;
  }, [setSelecting, setSelected]);
  const onToggle = useCallback(
    (id: string, range: boolean) => {
      const index = items.findIndex((m) => m.id === id);
      setSelected((prev) => {
        const next = new Set(prev);
        if (range && anchor.current != null && index >= 0) {
          const [a, b] = [
            Math.min(anchor.current, index),
            Math.max(anchor.current, index),
          ];
          for (let i = a; i <= b; i++) next.add(items[i]!.id);
        } else if (next.has(id)) {
          next.delete(id);
        } else {
          next.add(id);
        }
        return next;
      });
      anchor.current = index;
    },
    [items, setSelected],
  );
  const onOpen = useCallback(
    (id: string) => navigate(`/library/photo/${id}${search}`),
    [navigate, search],
  );
  useEffect(() => {
    if (!selecting) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && exitSelect();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [selecting, exitSelect]);

  const setFilter = (p?: ProviderName) => {
    exitSelect();
    const next = new URLSearchParams(params);
    if (p) next.set("from", p);
    else next.delete("from");
    setParams(next, { replace: true });
  };

  // "?connect=..." after the OAuth round trip: just tidy the URL.
  useEffect(() => {
    if (params.has("connect")) {
      const next = new URLSearchParams(params);
      next.delete("connect");
      setParams(next, { replace: true });
    }
  }, [params, setParams]);

  const drag = useFileDrop(addFiles);

  return (
    <main
      className="mx-auto max-w-[1800px] px-3 pb-32 sm:px-5"
      {...drag.handlers}
    >
      <div className="flex flex-wrap items-center gap-3 pt-7 pb-4">
        <h1 className="text-[28px] leading-none font-semibold tracking-[-0.03em]">
          Media
        </h1>
        {items.length > 0 && (
          <span className="text-sm text-ink-600 tabular-nums">
            {items.length.toLocaleString()}
            {hasNextPage ? "+" : ""}
          </span>
        )}
        <div className="ml-auto flex items-center gap-2">
          {items.length > 0 && (
            <button
              type="button"
              className="btn btn-ghost"
              onClick={() => (selecting ? exitSelect() : setSelecting(true))}
            >
              {selecting ? "Done" : "Select"}
            </button>
          )}
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => inputRef.current?.click()}
          >
            <Icon className="h-4 w-4" strokeWidth={2}>
              {icons.upload}
            </Icon>
            Upload
          </button>
        </div>
        <input
          ref={inputRef}
          type="file"
          multiple
          accept="image/*,video/*,.heic,.heif"
          className="hidden"
          data-testid="file-input"
          onChange={(e) => {
            if (e.target.files) addFiles(e.target.files);
            e.target.value = "";
          }}
        />
      </div>

      {linkedProviders.length > 1 && (
        <div className="-mx-1 mb-4 flex gap-1.5 overflow-x-auto px-1 pb-1">
          <Chip active={!filter} onClick={() => setFilter()}>
            All
          </Chip>
          {linkedProviders.map((p) => (
            <Chip key={p} active={filter === p} onClick={() => setFilter(p)}>
              <ProviderIcon provider={p} className="h-3.5 w-3.5" />
              {providerLabels[p]}
            </Chip>
          ))}
        </div>
      )}

      {library.isPending ? (
        <div className="flex justify-center py-32">
          <Spinner className="h-7 w-7" />
        </div>
      ) : library.isError ? (
        <div className="py-32 text-center text-ink-300">
          <button
            type="button"
            className="btn btn-ghost"
            onClick={() => void library.refetch()}
          >
            Couldn't load photos. Retry
          </button>
        </div>
      ) : items.length === 0 ? (
        <EmptyState
          filtered={!!filter}
          onPick={() => inputRef.current?.click()}
        />
      ) : (
        <LibraryGrid
          items={items}
          onOpen={onOpen}
          onEndReached={onEndReached}
          selecting={selecting}
          selected={selected}
          onToggle={onToggle}
        />
      )}

      {isFetchingNextPage && (
        <div className="flex justify-center py-8">
          <Spinner />
        </div>
      )}

      {selecting && (
        <SelectionBar
          ids={selected}
          onSelectAll={() => setSelected(new Set(items.map((m) => m.id)))}
          onDone={exitSelect}
        />
      )}

      {drag.active && (
        <div className="animate-fade-in pointer-events-none fixed inset-0 z-50 flex items-center justify-center bg-ink-950/75">
          <div className="glass flex flex-col items-center gap-3 rounded-2xl px-14 py-10">
            <Icon className="h-8 w-8 text-ink-100" strokeWidth={1.6}>
              {icons.upload}
            </Icon>
            <p className="text-lg font-medium tracking-tight">Drop to upload</p>
          </div>
        </div>
      )}

      <Outlet context={items} />
    </main>
  );
}

function Chip({
  active,
  onClick,
  children,
}: {
  active: boolean;
  onClick: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={`inline-flex h-8 shrink-0 items-center gap-1.5 rounded-[9px] px-3.5 text-[13px] font-medium transition-colors ${
        active
          ? "bg-ink-100 text-ink-950"
          : "bg-ink-900 text-ink-300 hover:text-ink-100"
      }`}
    >
      {children}
    </button>
  );
}

function SelectionBar({
  ids,
  onSelectAll,
  onDone,
}: {
  ids: Set<string>;
  onSelectAll: () => void;
  onDone: () => void;
}) {
  const del = useDeleteMany();
  const [confirming, setConfirming] = useState(false);
  const [failed, setFailed] = useState(0);
  const n = ids.size;
  const noun = n === 1 ? "item" : "items";

  const onDelete = () => {
    del.mutate([...ids], {
      onSuccess: (left) => {
        setConfirming(false);
        setFailed(left.length);
        if (left.length === 0) onDone();
      },
    });
  };

  return (
    <>
      <div className="fixed inset-x-0 bottom-5 z-40 flex justify-center px-3">
        <div className="glass animate-rise-in flex items-center gap-1.5 rounded-2xl p-1.5 pl-5">
          <span className="mr-2 text-sm font-medium tabular-nums">
            {n === 0 ? "Select items" : `${n} selected`}
            {failed > 0 && (
              <span className="ml-2 text-danger">{failed} failed</span>
            )}
          </span>
          <button
            type="button"
            className="btn btn-ghost h-9"
            onClick={onSelectAll}
          >
            All
          </button>
          <button
            type="button"
            className="btn btn-danger h-9"
            disabled={n === 0 || del.isPending}
            onClick={() => setConfirming(true)}
          >
            {del.isPending ? (
              <Spinner className="h-4 w-4" />
            ) : (
              <Icon className="h-4 w-4">{icons.trash}</Icon>
            )}
            Delete
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-icon h-9 w-9"
            aria-label="Cancel selection"
            onClick={onDone}
          >
            <Icon className="h-4 w-4">{icons.close}</Icon>
          </button>
        </div>
      </div>
      {confirming && (
        <ConfirmDialog
          title={`Delete ${n} ${noun}?`}
          confirmLabel={del.isPending ? "Deleting…" : "Delete"}
          busy={del.isPending}
          onConfirm={onDelete}
          onCancel={() => setConfirming(false)}
        >
          {n === 1 ? "It is" : "They are"} also removed from your cloud storage.
        </ConfirmDialog>
      )}
    </>
  );
}

function EmptyState({
  filtered,
  onPick,
}: {
  filtered: boolean;
  onPick: () => void;
}) {
  return (
    <div className="flex flex-col items-center py-36 text-center">
      <div className="surface mb-5 flex h-16 w-16 items-center justify-center rounded-xl text-ink-300">
        <Icon className="h-7 w-7" strokeWidth={1.5}>
          {icons.photo}
        </Icon>
      </div>
      <p className="text-lg font-medium tracking-tight">
        {filtered ? "Nothing here yet" : "Drop photos here"}
      </p>
      {!filtered && (
        <button type="button" onClick={onPick} className="btn btn-primary mt-5">
          Choose files
        </button>
      )}
    </div>
  );
}

/** Window-wide drag and drop of files. */
function useFileDrop(addFiles: (files: Iterable<File>) => void) {
  const [active, setActive] = useState(false);
  const depth = useRef(0);
  const hasFiles = (e: DragEvent) => e.dataTransfer.types.includes("Files");
  return {
    active,
    handlers: {
      onDragEnter: (e: DragEvent) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        depth.current++;
        setActive(true);
      },
      onDragOver: (e: DragEvent) => hasFiles(e) && e.preventDefault(),
      onDragLeave: (e: DragEvent) => {
        if (!hasFiles(e)) return;
        depth.current = Math.max(0, depth.current - 1);
        if (depth.current === 0) setActive(false);
      },
      onDrop: (e: DragEvent) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        depth.current = 0;
        setActive(false);
        addFiles(e.dataTransfer.files);
      },
    },
  };
}
