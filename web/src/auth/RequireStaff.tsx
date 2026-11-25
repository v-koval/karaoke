import { useEffect, useRef, type ReactNode } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router-dom'
import { STAFF_ROLES, useAuth } from './AuthProvider'

/** Renders children only for admins and editors; anonymous users go to login. */
export function RequireStaff({ children }: { children: ReactNode }) {
  const { state, refresh } = useAuth()
  const location = useLocation()
  const wasAuthenticated = useRef(false)
  if (state.status === 'authenticated') wasAuthenticated.current = true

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
    // A session that expired while working keeps the page mounted and
    // navigates to login instead, so a page holding unsaved work (the editor)
    // can block that navigation and let the user keep or download it.
    if (wasAuthenticated.current) return staffPage(children, true)
    return <Navigate to="/login" replace state={{ from: location.pathname + location.search }} />
  }
  if (!STAFF_ROLES.includes(state.user.role)) {
    return (
      <p className="page" role="alert">
        Нет доступа: требуется роль администратора или редактора.
      </p>
    )
  }
  return staffPage(children, false)
}

// The same element structure with and without the expiry notice, so React
// keeps the page (and its unsaved state) mounted when the session expires.
function staffPage(children: ReactNode, expired: boolean) {
  return (
    <>
      {expired ? <ExpiredRedirect /> : null}
      {children}
    </>
  )
}

/** Requests the login page on every location while the session is gone. */
function ExpiredRedirect() {
  const navigate = useNavigate()
  const location = useLocation()
  const from = location.pathname + location.search
  useEffect(() => {
    void navigate('/login', { replace: true, state: { from } })
  }, [navigate, from])
  return (
    <p className="banner" role="alert">
      Сессия истекла. Войдите снова; несохранённые изменения редактора можно скачать перед выходом.
    </p>
  )
}
