import { ApiError } from '../api/client'

/** Server bounds for a temporary password (internal/auth/password.go). */
export const MIN_PASSWORD = 12
export const MAX_PASSWORD = 128
export const PASSWORD_LENGTH_MESSAGE = `Пароль должен содержать от ${MIN_PASSWORD} до ${MAX_PASSWORD} символов.`

/** Counts Unicode code points, as the server's utf8.RuneCountInString does. */
export function passwordLength(value: string): number {
  return Array.from(value).length
}

/** A revoked or disabled session: the caller expires it instead of showing an error. */
export function isSessionGone(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
}

/** The participant was deleted or is no longer a participant. */
export function isGone(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404
}

/** Generic Russian messages; server problem text is never shown. */
export function adminErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) {
    if (err.status === 403) return 'Недостаточно прав.'
    if (err.status === 429) {
      return err.retryAfterSeconds === undefined
        ? 'Слишком много запросов. Повторите позже.'
        : `Слишком много запросов. Повторите через ${err.retryAfterSeconds} с.`
    }
  }
  return fallback
}
