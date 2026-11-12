import { Navigate, createBrowserRouter } from 'react-router'
import { AppShell } from './components/AppShell'
import { LibraryPage } from './library/LibraryPage'
import { Viewer } from './library/Viewer'
import { LandingPage } from './pages/LandingPage'
import { OnboardingPage } from './pages/OnboardingPage'
import { ProvidersPage } from './pages/ProvidersPage'
import { SettingsPage } from './pages/SettingsPage'

// No accounts for now: every route is open. "/" is the start page.
export const router = createBrowserRouter([
  { path: '/', element: <LandingPage /> },
  { path: '/connect', element: <OnboardingPage /> },
  {
    element: <AppShell />,
    children: [
      { path: '/library', element: <LibraryPage />, children: [{ path: 'photo/:id', element: <Viewer /> }] },
      { path: '/providers', element: <ProvidersPage /> },
      { path: '/settings', element: <SettingsPage /> },
    ],
  },
  { path: '*', element: <Navigate to="/" replace /> },
])
