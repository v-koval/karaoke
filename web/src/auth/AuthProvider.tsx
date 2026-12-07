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
  const logoutGeneration = useRef(0)
  const rotationBarrier = useRef<Promise<void> | null>(null)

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

  const waitForRotations = useCallback(async () => {
    for (;;) {
      const pending = rotationBarrier.current
      if (!pending) return
      await pending
      if (rotationBarrier.current === pending) {
        rotationBarrier.current = null
        return
      }
      // A newer rotation was registered while this one settled.
    }
  }, [])

  const login = useCallback(async (email: string, password: string) => {
    await waitForRotations()
    // Login is CSRF-exempt on the server and the old CSRF cookie may be stale.
    const user = await apiFetch<User>('/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ email, password }),
      csrf: false,
    })
    acceptUser(user)
    return user
  }, [acceptUser, waitForRotations])

  const register = useCallback(async (input: RegisterParticipantInput) => {
    await waitForRotations()
    const user = await registerParticipant(input)
    acceptUser(user)
    return user
  }, [acceptUser, waitForRotations])

  const revokeSession = useCallback(async () => {
    try {
      await apiFetch<void>('/v1/auth/logout', { method: 'POST' })
    } catch (err) {
      // An already-expired session is logged out anyway.
      if (!(err instanceof ApiError && err.status === 401)) throw err
    }
  }, [])

  const changePassword = useCallback(async (currentPassword: string, newPassword: string) => {
    const generation = logoutGeneration.current
    const previous = rotationBarrier.current
    let release!: () => void
    const settled = new Promise<void>((resolve) => {
      release = resolve
    })
    // Register the whole rotation plus cleanup before issuing any request.
    rotationBarrier.current = previous ? previous.then(() => settled) : settled
    try {
      const user = await requestPasswordChange(currentPassword, newPassword)
      if (generation !== logoutGeneration.current) {
        // The late response issued a new cookie after the explicit logout. Revoke
        // that session too; merely ignoring the user would leave it authenticated.
        await revokeSession()
        probeGeneration.current += 1
        setState({ status: 'anonymous' })
        throw new DOMException('Password change finished after logout', 'AbortError')
      }
      acceptUser(user)
      return user
    } finally {
      // This promise never rejects, so barrier waiters cannot cause an
      // unhandled rejection while changePassword keeps its original outcome.
      release()
    }
  }, [acceptUser, revokeSession])

  const logout = useCallback(async () => {
    logoutGeneration.current += 1
    await revokeSession()
    probeGeneration.current += 1
    setState({ status: 'anonymous' })
  }, [revokeSession])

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
