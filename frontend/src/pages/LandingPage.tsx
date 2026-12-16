import { SiteFooter } from '../components/SiteFooter'
import { LogoMark } from '../components/Logo'

/** Public start page. The text is also in index.html so it is visible without JavaScript. */
export function LandingPage() {
  return (
    <div className="flex min-h-screen flex-col">
      <div className="mx-auto flex w-full max-w-2xl flex-1 flex-col px-5 py-16">
        <div className="text-center">
          <LogoMark className="mx-auto h-20 w-20 text-ink-100" />
          <h1 className="mt-6 text-[44px] leading-none font-semibold tracking-[-0.05em]">petty</h1>
          <p className="mt-3 text-ink-300">
            A private library for photos and videos you already keep in your own cloud storage. You can read this page without an account.
          </p>
        </div>
        <div className="mt-16 space-y-8 text-[15px] leading-relaxed text-ink-300">
          <section>
            <h2 className="text-[20px] font-semibold tracking-tight text-ink-100">What it does</h2>
            <p className="mt-2">
              Connect Dropbox, Google Drive, OneDrive, or Box. Petty creates a folder named Petty in that account and shows the photos and videos in it as one library. The original files stay in the account you connected. Petty keeps thumbnails and previews on its server so browsing does not download every original. Uploads from this site go into the same folder.
            </p>
          </section>
          <section>
            <h2 className="text-[20px] font-semibold tracking-tight text-ink-100">Your account</h2>
            <p className="mt-2">
              Signing in keeps your library separate from other people. It is not required to read this page, the <a href="/privacy/" className="text-ink-100 underline">privacy notice</a>, or the <a href="/terms/" className="text-ink-100 underline">terms</a>. An account is an email address and a password.
            </p>
          </section>
          <div className="text-center">
            <a href="/auth/login" className="btn btn-primary h-11 px-8 text-[15px]">
              Log in
            </a>
          </div>
        </div>
      </div>
      <SiteFooter />
    </div>
  )
}
