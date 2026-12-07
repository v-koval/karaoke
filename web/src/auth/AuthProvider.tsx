import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { ApiError, apiFetch, isAbort } from '../api/client'
import {
  changePassword as requestPasswordChange,
  registerParticipant,
  type RegisterParticipantInput,
  type User,
} from '../api/identity'

export type { User } from '../api/identity'

export type AuthState =
  | { status: 'loading' }
  | { status: 'anonymous' }
  | { status: 'error' }
  | { status: 'authenticated'; user: User }

export interface AuthContextValue {
  state: AuthState
  login(email: string, password: string): Promise<User>
  register(input: RegisterParticipantInput): Promise<User>
  changePassword(currentPassword: string, newPassword: string): Promise<User>
  logout(): Promise<void>
  /** Marks the session as gone (a 401 from any request). */
  expire(): void
  /** Re-checks /v1/auth/me (after a load error). */
  refresh(): void
}

export const AuthContext = createContext<AuthContextValue | null>(null)

export const STAFF_ROLES = ['admin', 'editor']

export function AuthProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<AuthState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const probeGeneration = useRef(0)

  useEffect(() => {
    const ctrl = new AbortController()
    const generation = ++probeGeneration.current
    setState({ status: 'loading' })
    apiFetch<User>('/v1/auth/me', { signal: ctrl.signal })
      .then((user) => {
        if (generation === probeGeneration.current) setState({ status: 'authenticated', user })
      })
      .catch((err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted || generation !== probeGeneration.current) return
        const anonymous =
          err instanceof ApiError &&
          (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
        setState(anonymous ? { status: 'anonymous' } : { status: 'error' })
      })
    return () => ctrl.abort()
  }, [attempt])

  const acceptUser = useCallback((user: User) => {
    probeGeneration.current += 1
    setState({ status: 'authenticated', user })
  }, [])

  const login = useCallback(async (email: string, password: string) => {
    // Login is CSRF-exempt on the server and the old CSRF cookie may be stale.
    const user = await apiFetch<User>('/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ email, password }),
      csrf: false,
    })
    acceptUser(user)
    return user
  }, [acceptUser])

  const register = useCallback(async (input: RegisterParticipantInput) => {
    const user = await registerParticipant(input)
    acceptUser(user)
    return user
  }, [acceptUser])

  const changePassword = useCallback(async (currentPassword: string, newPassword: string) => {
    const user = await requestPasswordChange(currentPassword, newPassword)
    acceptUser(user)
    return user
  }, [acceptUser])

  const logout = useCallback(async () => {
    try {
      await apiFetch<void>('/v1/auth/logout', { method: 'POST' })
    } catch (err) {
      // An already-expired session is logged out anyway.
      if (!(err instanceof ApiError && err.status === 401)) throw err
    }
    probeGeneration.current += 1
    setState({ status: 'anonymous' })
  }, [])

  const expire = useCallback(() => {
    probeGeneration.current += 1
    setState({ status: 'anonymous' })
  }, [])
  const refresh = useCallback(() => setAttempt((n) => n + 1), [])

  const value = useMemo(
    () => ({ state, login, register, changePassword, logout, expire, refresh }),
    [state, login, register, changePassword, logout, expire, refresh],
  )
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
