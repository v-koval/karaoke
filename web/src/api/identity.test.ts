import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  changePassword,
  issueRegistrationChallenge,
  registerParticipant,
  type RegisterParticipantInput,
  type RegistrationChallenge,
  type User,
} from './identity'

const challenge: RegistrationChallenge = {
  challenge_id: 'challenge-1',
  challenge: '00'.repeat(16),
  difficulty: 18,
  expires_at: '2026-12-07T12:00:00Z',
}

const participant: User = {
  id: 'user-1',
  email: 'person@example.com',
  role: 'participant',
  must_change_password: false,
}

function response(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

function lastInit(fetchMock: ReturnType<typeof vi.fn>): RequestInit {
  return fetchMock.mock.calls.at(-1)![1] as RequestInit
}

describe('identity API', () => {
  let storageWrite: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    localStorage.clear()
    sessionStorage.clear()
    storageWrite = vi.spyOn(Storage.prototype, 'setItem')
    document.cookie = 'karaoke_csrf=csrf-123; path=/'
  })

  afterEach(() => {
    expect(storageWrite).not.toHaveBeenCalled()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('issues a challenge without CSRF or a request body and forwards cancellation', async () => {
    const fetchMock = vi.fn().mockResolvedValue(response(200, challenge))
    vi.stubGlobal('fetch', fetchMock)
    const ctrl = new AbortController()

    await expect(issueRegistrationChallenge(ctrl.signal)).resolves.toEqual(challenge)

    expect(fetchMock).toHaveBeenCalledWith('/v1/auth/register/challenge', expect.anything())
    const init = lastInit(fetchMock)
    expect(init.method).toBe('POST')
    expect(init.body).toBeUndefined()
    expect(init.signal).toBe(ctrl.signal)
    expect(init.credentials).toBe('same-origin')
    expect(new Headers(init.headers).has('X-CSRF-Token')).toBe(false)
  })

  it('registers with exactly the protocol fields and no CSRF header', async () => {
    const fetchMock = vi.fn().mockResolvedValue(response(200, participant))
    vi.stubGlobal('fetch', fetchMock)
    const input: RegisterParticipantInput = {
      email: 'person@example.com',
      password: 'a-long-password',
      challenge_id: challenge.challenge_id,
      challenge: challenge.challenge,
      nonce: '12345',
    }

    await expect(registerParticipant(input)).resolves.toEqual(participant)

    expect(fetchMock).toHaveBeenCalledWith('/v1/auth/register', expect.anything())
    const init = lastInit(fetchMock)
    expect(init.method).toBe('POST')
    expect(JSON.parse(String(init.body))).toEqual({
      email: 'person@example.com',
      password: 'a-long-password',
      challenge_id: 'challenge-1',
      challenge: '00'.repeat(16),
      nonce: '12345',
    })
    expect(Object.keys(JSON.parse(String(init.body))).sort()).toEqual(
      ['challenge', 'challenge_id', 'email', 'nonce', 'password'].sort(),
    )
    expect(new Headers(init.headers).has('X-CSRF-Token')).toBe(false)
  })

  it('changes a password with the exact body and normal CSRF protection', async () => {
    const fetchMock = vi.fn().mockResolvedValue(response(200, participant))
    vi.stubGlobal('fetch', fetchMock)
    const ctrl = new AbortController()

    await expect(changePassword('temporary-password', 'new-password-12', ctrl.signal)).resolves.toEqual(participant)

    expect(fetchMock).toHaveBeenCalledWith('/v1/auth/password/change', expect.anything())
    const init = lastInit(fetchMock)
    expect(init.method).toBe('POST')
    expect(init.signal).toBe(ctrl.signal)
    expect(JSON.parse(String(init.body))).toEqual({
      current_password: 'temporary-password',
      new_password: 'new-password-12',
    })
    expect(new Headers(init.headers).get('X-CSRF-Token')).toBe('csrf-123')
  })

  it('preserves rate-limit retry metadata through registration', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        response(429, { code: 'rate_limited', message: 'server detail' }, { 'Retry-After': '30' }),
      ),
    )

    await expect(
      registerParticipant({
        email: participant.email,
        password: 'a-long-password',
        challenge_id: challenge.challenge_id,
        challenge: challenge.challenge,
        nonce: '1',
      }),
    ).rejects.toMatchObject({ status: 429, code: 'rate_limited', retryAfterSeconds: 30 })
  })
})
