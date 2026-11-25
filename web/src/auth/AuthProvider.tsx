import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { ApiError, apiFetch, isAbort } from '../api/client'

// Mirrors internal/auth User.
export interface User {
  id: string
  email: string
  role: string
}

export type AuthState =
  | { status: 'loading' }
  | { status: 'anonymous' }
  | { status: 'error' }
  | { status: 'authenticated'; user: User }

export interface AuthContextValue {
  state: AuthState
  login(email: string, password: string): Promise<User>
  logout(): Promise<void>
  /** Marks the session as gone (a 401 from any request). */
  expire(): void
  /** Re-checks /v1/auth/me (after a load error). */
  refresh(): void
}

const AuthContext = createContext<AuthContextValue | null>(null)

export const STAFF_ROLES = ['admin', 'editor']

export function AuthProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<AuthState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const ctrl = new AbortController()
    setState({ status: 'loading' })
    apiFetch<User>('/v1/auth/me', { signal: ctrl.signal })
      .then((user) => setState({ status: 'authenticated', user }))
      .catch((err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        setState(err instanceof ApiError && err.status === 401 ? { status: 'anonymous' } : { status: 'error' })
      })
    return () => ctrl.abort()
  }, [attempt])

  const login = useCallback(async (email: string, password: string) => {
    // Login is CSRF-exempt on the server and the old CSRF cookie may be stale.
    const user = await apiFetch<User>('/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ email, password }),
      csrf: false,
    })
    setState({ status: 'authenticated', user })
    return user
  }, [])

  const logout = useCallback(async () => {
    try {
      await apiFetch<void>('/v1/auth/logout', { method: 'POST' })
    } catch (err) {
      // An already-expired session is logged out anyway.
      if (!(err instanceof ApiError && err.status === 401)) throw err
    }
    setState({ status: 'anonymous' })
  }, [])

  const expire = useCallback(() => setState({ status: 'anonymous' }), [])
  const refresh = useCallback(() => setAttempt((n) => n + 1), [])

  const value = useMemo(() => ({ state, login, logout, expire, refresh }), [state, login, logout, expire, refresh])
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error('useAuth must be used inside AuthProvider')
  return ctx
}

export function useOptionalAuth(): AuthContextValue | null {
  return useContext(AuthContext)
}
