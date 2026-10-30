import { useState } from 'react'
import { formatBytes } from '../lib/format'
import { useUploads, type UploadTask } from './context'

/** Floating per-file progress panel (bottom right). */
export function UploadPanel() {
  const { tasks, retryNoSpace, clearFinished } = useUploads()
  const [collapsed, setCollapsed] = useState(false)
  if (tasks.length === 0) return null

  const running = tasks.filter((t) => t.status === 'queued' || t.status === 'uploading').length
  const failed = tasks.filter((t) => t.status === 'error').length
  const noSpace = tasks.filter((t) => t.status === 'no_space').length
  const title =
    running > 0
      ? `Uploading ${running} item${running === 1 ? '' : 's'}`
      : noSpace > 0
        ? `${noSpace} file${noSpace === 1 ? '' : 's'} didn't fit`
        : failed > 0
          ? `${failed} upload${failed === 1 ? '' : 's'} failed`
          : 'Uploads complete'

  return (
    <div className="fixed right-4 bottom-4 z-40 w-80 overflow-hidden rounded-xl bg-neutral-900 shadow-2xl ring-1 ring-white/10">
      <div className="flex items-center gap-2 border-b border-white/5 px-4 py-3">
        <span className="text-sm font-medium">{title}</span>
        <div className="ml-auto flex gap-1">
          <button type="button" onClick={() => setCollapsed((c) => !c)} className="rounded px-2 text-neutral-400 hover:text-white" aria-label={collapsed ? 'Expand' : 'Collapse'}>
            {collapsed ? '▴' : '▾'}
          </button>
          {running === 0 && (
            <button type="button" onClick={clearFinished} className="rounded px-2 text-neutral-400 hover:text-white" aria-label="Close">
              ✕
            </button>
          )}
        </div>
      </div>
      {noSpace > 0 && running === 0 && (
        <div className="flex items-center gap-3 border-b border-white/5 px-4 py-2.5 text-xs text-neutral-400">
          <span className="min-w-0 flex-1">Free up space or connect another account, then retry.</span>
          <button
            type="button"
            onClick={retryNoSpace}
            className="shrink-0 rounded-md bg-white/10 px-2 py-1 text-neutral-100 hover:bg-white/20"
          >
            Retry
          </button>
        </div>
      )}
      {!collapsed && (
        <ul className="max-h-72 overflow-y-auto">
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
    <li className="px-4 py-2.5" data-upload-status={task.status}>
      <div className="flex items-center gap-2 text-sm">
        <span className="min-w-0 flex-1 truncate text-neutral-200" title={task.file.name}>
          {task.file.name}
        </span>
        <span className="shrink-0 text-xs text-neutral-500">
          {task.status === 'queued' && 'Waiting'}
          {task.status === 'uploading' && `${Math.round(pct)}%`}
          {task.status === 'done' && <span className="text-emerald-400">✓</span>}
          {task.status === 'duplicate' && 'Already in library'}
          {task.status === 'error' && <span className="text-red-400">Failed</span>}
          {task.status === 'no_space' && <span className="text-amber-300">Didn't fit</span>}
        </span>
      </div>
      {task.status === 'uploading' && (
        <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-neutral-800">
          <div className="h-full bg-blue-500 transition-[width]" style={{ width: `${pct}%` }} />
        </div>
      )}
      {task.status === 'error' && <p className="mt-0.5 text-xs text-red-300">{task.error}</p>}
      {task.status !== 'error' && task.status !== 'uploading' && (
        <p className="text-xs text-neutral-600">{formatBytes(task.file.size)}</p>
      )}
    </li>
  )
}
