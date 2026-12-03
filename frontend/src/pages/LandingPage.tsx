import { LogoMark } from '../components/Logo'

/** Start page. /auth/login sends the browser to Keycloak when a client is configured. */
export function LandingPage() {
  return (
    <div className="flex min-h-screen flex-col items-center justify-center px-4 text-center">
      <LogoMark className="h-20 w-20 text-ink-100" />
      <h1 className="mt-6 text-[44px] leading-none font-semibold tracking-[-0.05em]">petty</h1>
      <p className="mt-3 text-ink-300">All your clouds, one library.</p>
      <a href="/auth/login" className="btn btn-primary mt-10 h-11 px-8 text-[15px]">
        Log in
      </a>
    </div>
  )
}
