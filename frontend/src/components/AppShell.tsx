import type { ReactNode } from 'react'
import { Link, NavLink, Navigate, Outlet, useLocation } from 'react-router'
import { useProviderAccounts } from '../api/hooks'
import { Logo } from './Logo'
import { UploadPanel } from '../upload/UploadPanel'
import { UploadProvider } from '../upload/UploadContext'
import { ReauthBanner } from './ReauthBanner'
import { FullPageSpinner } from './Spinner'

/** Layout for the signed-in app. Sends users without linked storage to onboarding. */
export function AppShell() {
  const accounts = useProviderAccounts()
  const location = useLocation()

  if (accounts.isPending) return <FullPageSpinner />
  if (accounts.data?.length === 0 && location.pathname !== '/settings' && location.pathname !== '/providers') {
    return <Navigate to={`/connect${location.search}`} replace />
  }

  return (
    <UploadProvider>
    <div className="min-h-screen">
      <header className="sticky top-0 z-30 border-b border-white/5 bg-neutral-950/80 backdrop-blur">
        <ReauthBanner />
        <div className="mx-auto flex h-14 max-w-[1800px] items-center gap-6 px-4 sm:px-6">
          <Link to="/library" aria-label="Library">
            <Logo className="text-lg" />
          </Link>
          <nav className="ml-auto flex items-center gap-1 text-sm">
            <NavItem to="/library">Photos</NavItem>
            <NavItem to="/providers">Providers</NavItem>
            <NavItem to="/settings">Settings</NavItem>
          </nav>
        </div>
      </header>
      <Outlet />
      <UploadPanel />
    </div>
    </UploadProvider>
  )
}

function NavItem({ to, children }: { to: string; children: ReactNode }) {
  return (
    <NavLink
      to={to}
      className={({ isActive }) =>
        `rounded-lg px-3 py-1.5 ${isActive ? 'bg-white/10 text-white' : 'text-neutral-400 hover:text-white'}`
      }
    >
      {children}
    </NavLink>
  )
}
