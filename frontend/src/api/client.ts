import createClient from 'openapi-fetch'
import type { components, paths } from './schema.gen'

export type Media = components['schemas']['Media']
export type MediaPage = components['schemas']['MediaPage']
export type ProviderAccount = components['schemas']['ProviderAccount']
export type ProviderName = components['schemas']['ProviderName']
export type UploadResponse = components['schemas']['UploadResponse']
export type ThumbnailSize = components['schemas']['ThumbnailSize']
export type Me = components['schemas']['Me']
type ErrorBody = components['schemas']['Error']

/** Typed client generated from api/openapi.yaml. All API calls go through it. */
export const api = createClient<paths>({ baseUrl: '/api', credentials: 'same-origin' })

export class ApiError extends Error {
  readonly status: number
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

function isErrorBody(v: unknown): v is ErrorBody {
  return typeof v === 'object' && v !== null && 'error' in v
}

type FetchResult<T> = { data?: T; error?: unknown; response: Response }

/** Awaits an openapi-fetch call and returns its data, throwing ApiError on failure. */
export async function unwrap<T>(call: Promise<FetchResult<T>>): Promise<T> {
  const { data, error, response } = await call
  if (!response.ok) {
    if (response.status === 401 && window.location.pathname !== '/') {
      window.location.assign('/auth/login')
    }
    if (isErrorBody(error)) {
      throw new ApiError(response.status, error.error.code, error.error.message)
    }
    throw new ApiError(response.status, 'http_error', `Request failed (${response.status})`)
  }
  return data as T
}

/** URL of a thumbnail; used directly as <img src> so the browser can cache it. */
export function thumbnailUrl(id: string, size: ThumbnailSize = 'thumb_400'): string {
  return `/api/media/${encodeURIComponent(id)}/thumbnail?size=${size}`
}

/** URL that 302-redirects to the original at the storage provider. */
export function originalUrl(id: string): string {
  return `/api/media/${encodeURIComponent(id)}/original`
}
