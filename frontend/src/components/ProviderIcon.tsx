import type { ProviderName } from '../api/client'

/** Simple one-colour marks for the providers, drawn in currentColor. */
export function ProviderIcon({ provider, className = 'h-5 w-5' }: { provider: ProviderName; className?: string }) {
  switch (provider) {
    case 'dropbox':
      return (
        <svg viewBox="0 0 24 24" className={className} fill="currentColor" aria-hidden>
          <path d="M6 2.5 0.5 6l5.5 3.5L11.5 6 6 2.5Zm12 0L12.5 6l5.5 3.5L23.5 6 18 2.5ZM0.5 13 6 16.5l5.5-3.5L6 9.5 0.5 13Zm17.5-3.5L12.5 13l5.5 3.5 5.5-3.5L18 9.5ZM6 17.7l6 3.8 6-3.8-6-3.8-6 3.8Z" />
        </svg>
      )
    case 'gdrive':
      return (
        <svg viewBox="0 0 24 24" className={className} fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinejoin="round" aria-hidden>
          <path d="M8.6 3.5h6.8l6.6 11.3-3.4 5.7H5.4L2 14.8 8.6 3.5Z" />
          <path d="M8.6 3.5 15.2 14.8H22M5.4 20.5l6.6-11.3M15.4 3.5 8.8 14.8" />
        </svg>
      )
    case 'onedrive':
      return (
        <svg viewBox="0 0 24 24" className={className} fill="currentColor" aria-hidden>
          <path d="M10 6.5a5.5 5.5 0 0 1 5.2 3.7A4.5 4.5 0 1 1 18 19H6.2a4 4 0 0 1-.8-7.9A5.5 5.5 0 0 1 10 6.5Z" />
        </svg>
      )
    case 'box':
      return (
        <svg viewBox="0 0 24 24" className={className} fill="none" stroke="currentColor" strokeWidth="1.9" aria-hidden>
          <path d="M3 6.5v8" strokeLinecap="round" />
          <circle cx="6.2" cy="14.3" r="3.2" />
          <circle cx="13.2" cy="14.3" r="3.2" />
          <path d="m18.4 11 4 6.6m0-6.6-4 6.6" strokeLinecap="round" />
        </svg>
      )
    default:
      return (
        <svg viewBox="0 0 24 24" className={className} fill="currentColor" aria-hidden>
          <path d="M10 6.5a5.5 5.5 0 0 1 5.2 3.7A4.5 4.5 0 1 1 18 19H6.2a4 4 0 0 1-.8-7.9A5.5 5.5 0 0 1 10 6.5Z" />
        </svg>
      )
  }
}
