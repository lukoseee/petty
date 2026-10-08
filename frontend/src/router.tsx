import { Navigate, createBrowserRouter } from 'react-router'
import { AppShell } from './components/AppShell'
import { GuestOnly, RequireAuth } from './components/RouteGuards'
import { AuthPage } from './pages/AuthPage'
import { LibraryPage } from './library/LibraryPage'
import { Viewer } from './library/Viewer'
import { OnboardingPage } from './pages/OnboardingPage'
import { SettingsPage } from './pages/SettingsPage'

export const router = createBrowserRouter([
  {
    element: <GuestOnly />,
    children: [
      { path: '/login', element: <AuthPage mode="login" /> },
      { path: '/register', element: <AuthPage mode="register" /> },
    ],
  },
  {
    element: <RequireAuth />,
    children: [
      { path: '/welcome', element: <OnboardingPage /> },
      {
        element: <AppShell />,
        children: [
          { path: '/', element: <LibraryPage />, children: [{ path: 'photo/:id', element: <Viewer /> }] },
          { path: '/settings', element: <SettingsPage /> },
        ],
      },
    ],
  },
  { path: '*', element: <Navigate to="/" replace /> },
])
