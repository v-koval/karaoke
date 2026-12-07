import type { ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router-dom'
import { useAuth } from './AuthProvider'

/** Renders children for every authenticated role. */
export function RequireUser({ children }: { children: ReactNode }) {
  const { state, refresh } = useAuth()
  const location = useLocation()

  if (state.status === 'loading') {
    return (
      <p className="page muted" role="status">
        Проверка входа…
      </p>
    )
  }
  if (state.status === 'error') {
    return (
      <div className="page" role="alert">
        <p>Не удалось проверить вход. Сервер недоступен.</p>
        <button type="button" onClick={refresh}>
          Повторить
        </button>
      </div>
    )
  }
  if (state.status === 'anonymous') {
    return <Navigate to="/login" replace state={{ from: location.pathname + location.search }} />
  }
  return children
}

/** Permits only administrators; loading and session handling match RequireUser. */
export function RequireAdmin({ children }: { children: ReactNode }) {
  const { state } = useAuth()
  if (state.status !== 'authenticated') return <RequireUser>{null}</RequireUser>
  if (state.user.role !== 'admin') {
    return (
      <p className="page" role="alert">
        Нет доступа: требуется роль администратора.
      </p>
    )
  }
  return children
}
