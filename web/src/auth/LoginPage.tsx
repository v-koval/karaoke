import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, Navigate, useLocation, useNavigate } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { registrationEnabled, type User } from '../api/identity'
import { useAuth } from './AuthProvider'
import { ThemeSwitch } from '../theme'

// Never echo server messages: they may carry internal details.
function loginErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 401) return 'Неверный адрес электронной почты или пароль.'
    if (err.status === 429) return 'Слишком много попыток входа. Повторите позже.'
    if (err.status === 0) return 'Нет связи с сервером.'
  }
  return 'Не удалось войти. Повторите попытку позже.'
}

export function defaultRouteFor(user: Pick<User, 'role'>): string {
  return user.role === 'participant' ? '/catalog' : '/productions'
}

function safeRedirect(from: unknown, user: User): string {
  const fallback = defaultRouteFor(user)
  if (
    typeof from !== 'string' ||
    !from.startsWith('/') ||
    from.startsWith('//') ||
    from.includes('\\')
  ) {
    return fallback
  }
  const pathname = from.split(/[?#]/, 1)[0]
  if (pathname === '/login' || pathname === '/register') return fallback
  if (user.role === 'participant') {
    return pathname === '/catalog' || pathname.startsWith('/catalog/') || pathname === '/account/password'
      ? from
      : fallback
  }
  if (user.role === 'editor' && (pathname === '/admin' || pathname.startsWith('/admin/'))) return fallback
  return from
}

export function LoginPage() {
  const { state, login } = useAuth()
  const navigate = useNavigate()
  const location = useLocation()
  const from = (location.state as { from?: unknown } | null)?.from

  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const emailRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)

  // null until the server answers; an error keeps the link, as before the setting existed.
  const [canRegister, setCanRegister] = useState<boolean | null>(null)

  useEffect(() => emailRef.current?.focus(), [])

  useEffect(() => {
    const ctrl = new AbortController()
    registrationEnabled(ctrl.signal).then(setCanRegister, (err) => {
      if (!isAbort(err) && !ctrl.signal.aborted) setCanRegister(true)
    })
    return () => ctrl.abort()
  }, [])

  if (state.status === 'authenticated' && !submitting) return <Navigate to={safeRedirect(from, state.user)} replace />

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (submitting) return
    setSubmitting(true)
    setError(null)
    try {
      const user = await login(email.trim(), password)
      setPassword('')
      navigate(safeRedirect(from, user), { replace: true })
    } catch (err) {
      setPassword('')
      setError(loginErrorText(err))
      passwordRef.current?.focus()
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <main className="login-page">
      <form className="card login-card" onSubmit={submit} aria-labelledby="login-title" noValidate>
        <h1 id="login-title">Вход для персонала</h1>
        <label htmlFor="login-email">Электронная почта</label>
        <input
          id="login-email"
          ref={emailRef}
          type="email"
          autoComplete="username"
          required
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />
        <label htmlFor="login-password">Пароль</label>
        <input
          id="login-password"
          ref={passwordRef}
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
        {error && (
          <p role="alert" className="form-error">
            {error}
          </p>
        )}
        <button type="submit" className="primary" disabled={submitting || !email || !password}>
          {submitting ? 'Вход…' : 'Войти'}
        </button>
        {canRegister && (
          <p className="muted">
            Нет аккаунта? <Link to="/register">Регистрация</Link>
          </p>
        )}
        {canRegister === false && <p className="muted">Нет аккаунта? Обратитесь к администратору.</p>}
      </form>
      <ThemeSwitch />
    </main>
  )
}
