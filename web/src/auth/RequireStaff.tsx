import type { ReactNode } from 'react'
import { Navigate, useLocation } from 'react-router-dom'
import { STAFF_ROLES, useAuth } from './AuthProvider'

/** Renders children only for admins and editors; anonymous users go to login. */
export function RequireStaff({ children }: { children: ReactNode }) {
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
  if (!STAFF_ROLES.includes(state.user.role)) {
    return (
      <p className="page" role="alert">
        Нет доступа: требуется роль администратора или редактора.
      </p>
    )
  }
  return <>{children}</>
}
