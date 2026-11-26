import { useState } from 'react'
import { Icon } from '../components/Icon'
import { icons } from '../components/icons'
import { formatBytes } from '../lib/format'
import { useUploads, type UploadTask } from './context'

/** Floating upload progress (bottom right). */
export function UploadPanel() {
  const { tasks, retryNoSpace, clearFinished } = useUploads()
  const [open, setOpen] = useState(false)
  if (tasks.length === 0) return null

  const running = tasks.filter((t) => t.status === 'queued' || t.status === 'uploading')
  const failed = tasks.filter((t) => t.status === 'error').length
  const noSpace = tasks.filter((t) => t.status === 'no_space').length
  const loaded = tasks.reduce((n, t) => n + (t.status === 'uploading' ? t.loaded : t.status === 'queued' ? 0 : t.file.size), 0)
  const size = tasks.reduce((n, t) => n + t.file.size, 0)
  const pct = size > 0 ? Math.min(100, (loaded / size) * 100) : 100
  const title =
    running.length > 0
      ? `Uploading ${running.length}`
      : noSpace > 0
        ? `${noSpace} didn't fit`
        : failed > 0
          ? `${failed} failed`
          : 'Uploaded'

  return (
    <div className="glass animate-rise-in fixed right-4 bottom-5 z-40 w-[19rem] overflow-hidden rounded-3xl">
      <div className="flex items-center gap-2 py-2 pr-2 pl-5">
        <button type="button" onClick={() => setOpen((o) => !o)} className="min-w-0 flex-1 py-1 text-left text-sm font-medium tracking-tight">
          {title}
          {running.length > 0 && <span className="ml-2 text-ink-300 tabular-nums">{Math.round(pct)}%</span>}
        </button>
        {noSpace > 0 && running.length === 0 && (
          <button type="button" onClick={retryNoSpace} className="btn btn-ghost h-8">
            Retry
          </button>
        )}
        {running.length === 0 && (
          <button type="button" onClick={clearFinished} className="btn btn-ghost btn-icon h-8 w-8" aria-label="Close">
            <Icon className="h-4 w-4">{icons.close}</Icon>
          </button>
        )}
      </div>
      {running.length > 0 && (
        <div className="mx-5 mb-3 h-1 overflow-hidden rounded-full bg-ink-800">
          <div className="h-full rounded-full bg-ink-100 transition-[width] duration-300" style={{ width: `${pct}%` }} />
        </div>
      )}
      {open && (
        <ul className="max-h-72 overflow-y-auto border-t border-ink-100/[0.06] py-1">
          {tasks.map((t) => (
            <TaskRow key={t.id} task={t} />
          ))}
        </ul>
      )}
    </div>
  )
}

function TaskRow({ task }: { task: UploadTask }) {
  const pct = task.file.size > 0 ? Math.min(100, (task.loaded / task.file.size) * 100) : 0
  return (
    <li className="flex items-center gap-3 px-5 py-2 text-sm" data-upload-status={task.status} title={task.error}>
      <span className="min-w-0 flex-1 truncate text-ink-100">{task.file.name}</span>
      <span className="shrink-0 text-xs text-ink-600 tabular-nums">
        {task.status === 'queued' && formatBytes(task.file.size)}
        {task.status === 'uploading' && `${Math.round(pct)}%`}
        {task.status === 'done' && (
          <Icon className="h-4 w-4 text-ink-300" strokeWidth={2.2}>
            {icons.check}
          </Icon>
        )}
        {task.status === 'duplicate' && 'Already added'}
        {task.status === 'error' && <span className="text-danger">Failed</span>}
        {task.status === 'no_space' && <span className="text-warn">No space</span>}
      </span>
    </li>
  )
}
