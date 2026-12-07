import type { ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router-dom'
import { useAuth } from './AuthProvider'

/** Blocks every protected API page until a temporary password is replaced. */
export function PasswordGate({ children }: { children: ReactNode }) {
  const { state } = useAuth()
  const location = useLocation()
  if (state.status === 'authenticated' && state.user.must_change_password) {
    return (
      <Navigate
        to="/account/password"
        replace
        state={{ from: location.pathname + location.search }}
      />
    )
  }
  return children
}
