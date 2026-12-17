import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, Navigate } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { issueRegistrationChallenge, registrationEnabled } from '../api/identity'
import { useAuth } from './AuthProvider'
import { defaultRouteFor } from './LoginPage'
import { solveRegistrationChallengeInWorker, WorkerUnavailableError, type CancellablePromise } from './registrationPowClient'
import { ThemeSwitch } from '../theme'

type Phase = 'challenge' | 'solving' | 'registering' | null

function characterCount(value: string): number {
  return Array.from(value).length
}

export function RegisterPage() {
  const { state, register } = useAuth()
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [emailError, setEmailError] = useState<string | null>(null)
  const [passwordError, setPasswordError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [phase, setPhase] = useState<Phase>(null)
  const [attempted, setAttempted] = useState(false)
  const [complete, setComplete] = useState(false)
  const [rateLimited, setRateLimited] = useState(false)
  const [retryDeadline, setRetryDeadline] = useState<number | null>(null)
  const [cooldown, setCooldown] = useState<number | null>(null)
  // Self-registration can be turned off on the server; the form stays until it says so.
  const [closed, setClosed] = useState(false)
  const attemptRef = useRef(0)
  const workerRef = useRef<CancellablePromise<string> | null>(null)

  const submitting = phase !== null
  const waiting = cooldown !== null && cooldown > 0

  useEffect(() => {
    if (retryDeadline === null) {
      setCooldown(null)
      return
    }
    const update = () => {
      setCooldown(Math.max(0, Math.ceil((retryDeadline - Date.now()) / 1000)))
    }
    update()
    const timer = setInterval(update, 1000)
    document.addEventListener('visibilitychange', update)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', update)
    }
  }, [retryDeadline])

  useEffect(() => {
    const ctrl = new AbortController()
    registrationEnabled(ctrl.signal).then(
      (enabled) => setClosed(!enabled),
      () => {},
    )
    return () => ctrl.abort()
  }, [])

  useEffect(
    () => () => {
      attemptRef.current += 1
      workerRef.current?.cancel()
    },
    [],
  )

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (submitting || waiting) return
    setEmailError(null)
    setPasswordError(null)
    setError(null)
    setRateLimited(false)
    setRetryDeadline(null)
    setCooldown(null)

    const normalizedEmail = email.trim()
    if (!normalizedEmail || !normalizedEmail.includes('@')) {
      setEmailError('Введите корректный адрес электронной почты.')
      return
    }
    const passwordLength = characterCount(password)
    if (passwordLength < 12 || passwordLength > 128) {
      setPasswordError('Пароль должен содержать от 12 до 128 символов.')
      return
    }

    const attempt = ++attemptRef.current
    workerRef.current?.cancel()
    setAttempted(true)
    setPhase('challenge')
    try {
      // Every submit starts a new protocol attempt; no proof is ever reused.
      const proof = await issueRegistrationChallenge()
      if (attempt !== attemptRef.current) return

      setPhase('solving')
      const solving = solveRegistrationChallengeInWorker(proof.challenge, proof.difficulty)
      workerRef.current = solving
      const nonce = await solving
      if (attempt !== attemptRef.current) return
      workerRef.current = null

      setPhase('registering')
      await register({
        email: normalizedEmail,
        password,
        challenge_id: proof.challenge_id,
        challenge: proof.challenge,
        nonce,
      })
      if (attempt !== attemptRef.current) return
      setPassword('')
      setComplete(true)
    } catch (err) {
      if (attempt !== attemptRef.current || isAbort(err)) return
      setError(null)
      if (err instanceof ApiError && err.status === 403 && err.code === 'registration_disabled') {
        setPassword('')
        setClosed(true)
      } else if (err instanceof WorkerUnavailableError) {
        setError('Фоновые вычисления недоступны. Повторите попытку.')
      } else if (err instanceof ApiError && err.status === 429) {
        setRateLimited(true)
        setRetryDeadline(err.retryAfterSeconds === undefined ? null : Date.now() + err.retryAfterSeconds * 1000)
        setCooldown(err.retryAfterSeconds ?? null)
      } else if (err instanceof ApiError && err.status === 422 && err.code === 'invalid_email') {
        setEmailError('Введите корректный адрес электронной почты.')
      } else if (err instanceof ApiError && err.status === 422 && err.code === 'invalid_password') {
        setPasswordError('Пароль должен содержать от 12 до 128 символов.')
      } else if (err instanceof ApiError && err.status === 400 && err.code === 'invalid_challenge') {
        setError('Проверка устарела. Повторите попытку.')
      } else {
        // Duplicate and unavailable registration deliberately share one message.
        setError('Не удалось зарегистрироваться. Повторите попытку.')
      }
    } finally {
      if (attempt === attemptRef.current) {
        workerRef.current = null
        setPhase(null)
      }
    }
  }

  if (complete) return <Navigate to="/catalog" replace />
  // Like the login page, an already signed-in user never sees the registration form.
  if (state.status === 'authenticated' && !submitting) return <Navigate to={defaultRouteFor(state.user)} replace />

  if (closed && !submitting) {
    return (
      <main className="login-page">
        <section className="card login-card" aria-labelledby="register-title">
          <h1 id="register-title">Регистрация</h1>
          <p>Самостоятельная регистрация закрыта. Аккаунт участника создаёт администратор.</p>
          <p className="muted">
            Уже есть аккаунт? <Link to="/login">Войти</Link>
          </p>
        </section>
        <ThemeSwitch />
      </main>
    )
  }

  const progress =
    phase === 'challenge'
      ? 'Получение проверки…'
      : phase === 'solving'
        ? 'Вычисление подтверждения…'
        : phase === 'registering'
          ? 'Создание аккаунта…'
          : null
  const visibleError = rateLimited
    ? waiting
      ? `Слишком много попыток. Повторите через ${cooldown} с.`
      : 'Слишком много попыток. Повторите попытку.'
    : error
  const buttonText = submitting ? 'Регистрация…' : waiting ? 'Повторить позже' : attempted ? 'Повторить' : 'Зарегистрироваться'

  return (
    <main className="login-page">
      <form className="card login-card" onSubmit={submit} aria-labelledby="register-title" noValidate>
        <h1 id="register-title">Регистрация</h1>
        <label htmlFor="register-email">Электронная почта</label>
        <input
          id="register-email"
          type="email"
          autoComplete="email"
          required
          value={email}
          aria-invalid={emailError ? true : undefined}
          onChange={(event) => setEmail(event.target.value)}
        />
        {emailError && (
          <p role="alert" className="form-error">
            {emailError}
          </p>
        )}
        <label htmlFor="register-password">Пароль</label>
        <input
          id="register-password"
          type="password"
          autoComplete="new-password"
          required
          minLength={12}
          value={password}
          aria-invalid={passwordError ? true : undefined}
          onChange={(event) => setPassword(event.target.value)}
        />
        {passwordError && (
          <p role="alert" className="form-error">
            {passwordError}
          </p>
        )}
        {visibleError && (
          <p role="alert" className="form-error">
            {visibleError}
          </p>
        )}
        {progress && <p role="status">{progress}</p>}
        <button
          type="submit"
          className="primary"
          disabled={submitting || waiting || !email || !password}
        >
          {buttonText}
        </button>
      </form>
      <ThemeSwitch />
    </main>
  )
}
