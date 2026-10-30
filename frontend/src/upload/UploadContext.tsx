import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, ApiError, unwrap } from '../api/client'
import { keys } from '../api/hooks'
import { UploadCtx, type UploadTask } from './context'
import { xhrFetch } from './xhrFetch'

/** Files uploaded in parallel. Each file is its own request for per-file progress and errors. */
const CONCURRENCY = 3

function isMedia(f: File) {
  if (f.type.startsWith('image/') || f.type.startsWith('video/')) return true
  // Some platforms leave the type empty for HEIC and similar files; the server sniffs content anyway.
  return f.type === '' && /\.(heic|heif|avif|mov|mp4|m4v|3gp|jpe?g|png|gif|webp)$/i.test(f.name)
}

export function UploadProvider({ children }: { children: ReactNode }) {
  const qc = useQueryClient()
  const [tasks, setTasks] = useState<UploadTask[]>([])
  const queue = useRef<UploadTask[]>([])
  const active = useRef(0)

  const update = useCallback((id: string, patch: Partial<UploadTask>) => {
    setTasks((ts) => ts.map((t) => (t.id === id ? { ...t, ...patch } : t)))
  }, [])

  const pump = useCallback(function pump(): void {
    while (active.current < CONCURRENCY && queue.current.length > 0) {
      const task = queue.current.shift()!
      active.current++
      update(task.id, { status: 'uploading' })
      const form = new FormData()
      form.append('files', task.file, task.file.name)
      unwrap(
        api.POST('/media/upload', {
          // The typed body describes the multipart fields; the XHR transport sends `form`.
          body: { files: [task.file.name] },
          bodySerializer: () => form,
          fetch: xhrFetch(form, (loaded) => update(task.id, { loaded })),
        }),
      )
        .then((res) => {
          const dup = res.items.every((i) => i.duplicate)
          update(task.id, { status: dup ? 'duplicate' : 'done', loaded: task.file.size })
          void qc.invalidateQueries({ queryKey: keys.media })
        })
        .catch((e: unknown) => {
          if (e instanceof ApiError && e.code === 'storage_full') {
            update(task.id, { status: 'no_space' })
            return
          }
          const message =
            e instanceof ApiError ? e.message : e instanceof Error ? e.message : 'Upload failed'
          update(task.id, { status: 'error', error: message })
        })
        .finally(() => {
          active.current--
          pump()
        })
    }
  }, [qc, update])

  /**
   * Asks the server which files fit before sending any bytes. Those that do are
   * queued, the rest are handed back as "Didn't fit". If the check itself fails
   * everything is queued, since the upload makes the real decision anyway.
   */
  const admit = useCallback(
    async (list: UploadTask[], confirmPartial: boolean) => {
      let fits = list.map(() => true)
      try {
        const res = await unwrap(
          api.POST('/media/upload/check', { body: { sizes: list.map((t) => t.file.size) } }),
        )
        fits = res.fits
      } catch {
        // Fall through and let the uploads decide.
      }
      const fitting = list.filter((_, i) => fits[i])
      const rejected = list.filter((_, i) => !fits[i])
      if (
        confirmPartial &&
        rejected.length > 0 &&
        fitting.length > 0 &&
        !window.confirm(
          `${rejected.length} of ${list.length} files won't fit in your storage. Upload the ${fitting.length} that fit?`,
        )
      ) {
        const dropped = new Set(list.map((t) => t.id))
        setTasks((ts) => ts.filter((t) => !dropped.has(t.id)))
        return
      }
      const noSpace = new Set(rejected.map((t) => t.id))
      setTasks((ts) => ts.map((t) => (noSpace.has(t.id) ? { ...t, status: 'no_space', loaded: 0 } : t)))
      queue.current.push(...fitting)
      pump()
    },
    [pump],
  )

  const addFiles = useCallback(
    (files: Iterable<File>) => {
      const added: UploadTask[] = []
      const media: UploadTask[] = []
      for (const file of files) {
        const task: UploadTask = { id: crypto.randomUUID(), file, status: 'queued', loaded: 0 }
        if (!isMedia(file)) {
          task.status = 'error'
          task.error = 'Not a photo or video'
        } else {
          media.push(task)
        }
        added.push(task)
      }
      if (added.length === 0) return
      setTasks((ts) => [...ts, ...added])
      if (media.length > 0) void admit(media, true)
    },
    [admit],
  )

  const retryNoSpace = useCallback(() => {
    const again = tasks.filter((t) => t.status === 'no_space')
    if (again.length === 0) return
    const ids = new Set(again.map((t) => t.id))
    setTasks((ts) => ts.map((t) => (ids.has(t.id) ? { ...t, status: 'queued' } : t)))
    void admit(again, false)
  }, [tasks, admit])

  const clearFinished = useCallback(() => {
    setTasks((ts) => ts.filter((t) => t.status === 'queued' || t.status === 'uploading'))
  }, [])

  const value = useMemo(
    () => ({ tasks, addFiles, retryNoSpace, clearFinished }),
    [tasks, addFiles, retryNoSpace, clearFinished],
  )
  return <UploadCtx.Provider value={value}>{children}</UploadCtx.Provider>
}
