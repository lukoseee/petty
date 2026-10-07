import { Navigate, Outlet } from 'react-router'
import { useMe } from '../api/hooks'
import { FullPageSpinner } from './Spinner'

export function RequireAuth() {
  const me = useMe()
  if (me.isPending) return <FullPageSpinner />
  if (!me.data) return <Navigate to="/login" replace />
  return <Outlet />
}

export function GuestOnly() {
  const me = useMe()
  if (me.isPending) return <FullPageSpinner />
  if (me.data) return <Navigate to="/" replace />
  return <Outlet />
}
