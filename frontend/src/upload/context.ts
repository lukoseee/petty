import { createContext, useContext } from 'react'

export type UploadStatus = 'queued' | 'uploading' | 'done' | 'duplicate' | 'error' | 'no_space'

export interface UploadTask {
  id: string
  file: File
  status: UploadStatus
  loaded: number
  error?: string
}

export interface UploadContextValue {
  tasks: UploadTask[]
  addFiles: (files: Iterable<File>) => void
  /** Tries again the files that didn't fit. */
  retryNoSpace: () => void
  clearFinished: () => void
}

export const UploadCtx = createContext<UploadContextValue | null>(null)

export function useUploads(): UploadContextValue {
  const ctx = useContext(UploadCtx)
  if (!ctx) throw new Error('useUploads must be used inside UploadProvider')
  return ctx
}
