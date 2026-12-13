import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { useAuth } from './AuthProvider'
import { ThemeSwitch } from '../theme'

function characterCount(value: string): number {
  return Array.from(value).length
}

function safeReturnPath(value: unknown, fallback: string): string {
  return typeof value === 'string' && value.startsWith('/') && !value.startsWith('//') && value !== '/account/password'
    ? value
    : fallback
}

export function PasswordChangePage() {
  const { state, changePassword, logout, expire } = useAuth()
  const location = useLocation()
  const navigate = useNavigate()
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const [logoutError, setLogoutError] = useState(false)
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const participant = state.status === 'authenticated' && state.user.role === 'participant'
  const fallback = participant ? '/catalog' : '/productions'
  const returnPath = safeReturnPath((location.state as { from?: unknown } | null)?.from, fallback)
  const participantPath = returnPath === '/catalog' || returnPath.startsWith('/catalog/') || returnPath.startsWith('/catalog?')
  const target = participant && !participantPath ? fallback : returnPath

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (submitting) return
    setError(null)
    if (!currentPassword) {
      setError('Введите текущий пароль.')
      return
    }
    const length = characterCount(newPassword)
    if (length < 12 || length > 128) {
      setError('Новый пароль должен содержать от 12 до 128 символов.')
      return
    }

    setSubmitting(true)
    try {
      await changePassword(currentPassword, newPassword)
      if (!mounted.current) return
      setCurrentPassword('')
      setNewPassword('')
      navigate(target, { replace: true })
    } catch (err) {
      if (!mounted.current || isAbort(err)) return
      setCurrentPassword('')
      if (err instanceof ApiError && err.status === 401 && err.code === 'unauthenticated') {
        expire()
      } else if (err instanceof ApiError && err.status === 401) {
        setError('Текущий пароль неверен. Повторите попытку.')
      } else if (err instanceof ApiError && err.status === 429) {
        setError('Слишком много попыток. Повторите позже.')
      } else {
        setError('Не удалось сменить пароль. Повторите попытку.')
      }
    } finally {
      if (mounted.current) setSubmitting(false)
    }
  }

  const onLogout = async () => {
    setLogoutError(false)
    try {
      await logout()
    } catch {
      setLogoutError(true)
    }
  }

  return (
    <main className="login-page">
      <form className="card login-card" onSubmit={submit} aria-labelledby="password-change-title" noValidate>
        <h1 id="password-change-title">Смена пароля</h1>
        <p>Замените временный пароль перед продолжением работы.</p>
        <label htmlFor="current-password">Текущий пароль</label>
        <input
          id="current-password"
          type="password"
          autoComplete="current-password"
          required
          value={currentPassword}
          onChange={(event) => setCurrentPassword(event.target.value)}
        />
        <label htmlFor="new-password">Новый пароль</label>
        <input
          id="new-password"
          type="password"
          autoComplete="new-password"
          required
          minLength={12}
          value={newPassword}
          onChange={(event) => setNewPassword(event.target.value)}
        />
        {error && (
          <p role="alert" className="form-error">
            {error}
          </p>
        )}
        {logoutError && (
          <p role="alert" className="form-error">
            Не удалось выйти. Повторите попытку.
          </p>
        )}
        <button type="submit" className="primary" disabled={submitting || !currentPassword || !newPassword}>
          {submitting ? 'Смена пароля…' : 'Сменить пароль'}
        </button>
        <button type="button" onClick={() => void onLogout()} disabled={submitting}>
          Выйти
        </button>
      </form>
      <ThemeSwitch />
    </main>
  )
}
