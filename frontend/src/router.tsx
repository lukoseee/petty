import { Navigate, createBrowserRouter } from 'react-router'
import { AppShell } from './components/AppShell'
import { LibraryPage } from './library/LibraryPage'
import { Viewer } from './library/Viewer'
import { LandingPage } from './pages/LandingPage'
import { PrivacyPage, TermsPage } from './pages/LegalPage'
import { OnboardingPage } from './pages/OnboardingPage'
import { SettingsPage } from './pages/SettingsPage'
import { StoragePage } from './pages/StoragePage'

// The API does not require a session yet. "/" sends Log in to /auth/login.
export const router = createBrowserRouter([
  { path: '/', element: <LandingPage /> },
  { path: '/privacy', element: <PrivacyPage /> },
  { path: '/terms', element: <TermsPage /> },
  { path: '/connect', element: <OnboardingPage /> },
  {
    element: <AppShell />,
    children: [
      { path: '/library', element: <LibraryPage />, children: [{ path: 'photo/:id', element: <Viewer /> }] },
      { path: '/storage', element: <StoragePage /> },
      { path: '/settings', element: <SettingsPage /> },
      { path: '/providers', element: <Navigate to="/storage" replace /> },
    ],
  },
  { path: '*', element: <Navigate to="/" replace /> },
])
