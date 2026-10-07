import { Navigate, createBrowserRouter } from 'react-router'
import { GuestOnly, RequireAuth } from './components/RouteGuards'
import { AuthPage } from './pages/AuthPage'
import { Home } from './pages/Home'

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
    children: [{ path: '/', element: <Home /> }],
  },
  { path: '*', element: <Navigate to="/" replace /> },
])
