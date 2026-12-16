/** Plain links so /privacy and /terms are the static pages, not the app shell. */
export function SiteFooter() {
  return (
    <footer className="px-4 py-6 text-center text-[13px] text-ink-600">
      <a href="/privacy/" className="hover:text-ink-300">
        Privacy
      </a>
      <span className="px-2" aria-hidden>
        ·
      </span>
      <a href="/terms/" className="hover:text-ink-300">
        Terms
      </a>
    </footer>
  )
}
