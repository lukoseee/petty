import { useNavigate } from 'react-router'
import { Logo } from '../components/Logo'

/**
 * Start page. Unicloud has no accounts for now, so "Log in" simply enters the
 * app: the library, or the Connect Dropbox step if nothing is linked yet.
 */
export function LandingPage() {
  const navigate = useNavigate()
  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm text-center">
        <Logo className="text-3xl" />
        <p className="mt-4 text-neutral-400">
          One photo library. Your files stay in your own Dropbox.
        </p>
        <button
          type="button"
          autoFocus
          onClick={() => navigate('/library')}
          className="mt-8 w-full rounded-lg bg-blue-600 px-4 py-2.5 font-medium hover:bg-blue-500"
        >
          Log in
        </button>
      </div>
    </div>
  )
}
