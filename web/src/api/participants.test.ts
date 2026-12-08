import { beforeEach, describe, expect, expectTypeOf, it } from 'vitest'
import { participantAccount } from '../test/adminFixtures'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import {
  listParticipants,
  resetParticipantPassword,
  setParticipantActive,
  type ParticipantAccount,
  type ParticipantList,
} from './participants'

beforeEach(() => {
  document.cookie = 'karaoke_csrf=csrf-admin; path=/'
})

describe('participant administration API', () => {
  it('lists technical participant accounts with a GET and no body', async () => {
    const body: ParticipantList = { items: [participantAccount()] }
    const fetchMock = stubFetch({ 'GET /v1/admin/participants': { status: 200, body } })

    await expect(listParticipants()).resolves.toEqual(body)

    const [, init] = callsTo(fetchMock, 'GET', '/v1/admin/participants')[0]
    expect(init?.body).toBeUndefined()
    expect(new Headers(init?.headers).has('X-CSRF-Token')).toBe(false)
  })

  it('keeps only technical account fields, never favorites, history or secrets', async () => {
    stubFetch({
      'GET /v1/admin/participants': {
        status: 200,
        body: {
          items: [
            {
              ...participantAccount(),
              favorites: [{ production_id: 'private-favorite' }],
              history: [{ production_id: 'private-history' }],
              password_hash: '$argon2id$private',
              role: 'participant',
            },
          ],
          favorites: [],
          history: [],
        },
      },
    })

    const result = await listParticipants()

    expect(result).toEqual({ items: [participantAccount()] })
    expect(JSON.stringify(result)).not.toMatch(/favorite|history|argon2id|password_hash/)
    expectTypeOf<keyof ParticipantAccount>().toEqualTypeOf<
      'id' | 'email' | 'active' | 'must_change_password' | 'created_at'
    >()
    expectTypeOf<keyof ParticipantList>().toEqualTypeOf<'items'>()
  })

  it('changes only the active flag with an encoded ID and CSRF', async () => {
    const fetchMock = stubFetch({ 'PATCH /v1/admin/participants/user%20%2F%3F': { status: 204 } })

    await expect(setParticipantActive('user /?', false)).resolves.toBeUndefined()

    const [, init] = callsTo(fetchMock, 'PATCH', '/v1/admin/participants/user%20%2F%3F')[0]
    expect(JSON.parse(String(init?.body))).toEqual({ active: false })
    expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-admin')
  })

  it('resets a password with the admin-chosen temporary password and returns it once', async () => {
    const fetchMock = stubFetch({
      'POST /v1/admin/participants/user%20%2F%3F/password-reset': {
        status: 200,
        body: { temporary_password: 'temporary-pass-12' },
      },
    })

    await expect(resetParticipantPassword('user /?', 'temporary-pass-12')).resolves.toEqual({
      temporary_password: 'temporary-pass-12',
    })

    const [, init] = callsTo(fetchMock, 'POST', '/v1/admin/participants/user%20%2F%3F/password-reset')[0]
    expect(JSON.parse(String(init?.body))).toEqual({ new_temporary_password: 'temporary-pass-12' })
    expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-admin')
  })

  it('passes an abort signal to the password reset request', async () => {
    const fetchMock = stubFetch({
      'POST /v1/admin/participants/user-1/password-reset': { status: 200, body: { temporary_password: 'temporary-pass-12' } },
    })
    const ctrl = new AbortController()
    await resetParticipantPassword('user-1', 'temporary-pass-12', ctrl.signal)
    const [, init] = callsTo(fetchMock, 'POST', '/v1/admin/participants/user-1/password-reset')[0]
    expect(init?.signal).toBe(ctrl.signal)
  })
})
