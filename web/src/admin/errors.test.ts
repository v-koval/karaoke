import { describe, expect, it } from 'vitest'
import { ApiError } from '../api/client'
import { adminErrorMessage, isSessionGone, MAX_PASSWORD, MIN_PASSWORD, passwordLength } from './errors'

describe('admin error helpers', () => {
  it('matches the server password bounds in Unicode code points', () => {
    expect([MIN_PASSWORD, MAX_PASSWORD]).toEqual([12, 128])
    expect(passwordLength('🔐'.repeat(128))).toBe(128)
  })

  it('treats only 401 and 403 account_disabled as a lost session', () => {
    expect(isSessionGone(new ApiError(401, 'unauthenticated', 'x'))).toBe(true)
    expect(isSessionGone(new ApiError(403, 'account_disabled', 'x'))).toBe(true)
    expect(isSessionGone(new ApiError(403, 'forbidden', 'x'))).toBe(false)
    expect(isSessionGone(new Error('x'))).toBe(false)
  })

  it('maps errors to generic messages and uses Retry-After when present', () => {
    expect(adminErrorMessage(new ApiError(403, 'forbidden', 'private'), 'fallback')).toBe('Недостаточно прав.')
    expect(adminErrorMessage(new ApiError(429, 'rate_limited', 'private'), 'fallback')).toBe(
      'Слишком много запросов. Повторите позже.',
    )
    expect(adminErrorMessage(new ApiError(429, 'rate_limited', 'private', undefined, {}, 7), 'fallback')).toBe(
      'Слишком много запросов. Повторите через 7 с.',
    )
    expect(adminErrorMessage(new ApiError(500, 'internal_error', 'private'), 'fallback')).toBe('fallback')
  })
})
