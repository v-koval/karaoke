import { apiFetch } from './client'

// Admin-only technical participant accounts (internal/identity/handler.go).
// The list carries no favorites, history or credentials; responses are
// projected onto these fields so nothing else ever reaches the UI.

export type ParticipantAccount = {
  id: string
  email: string
  active: boolean
  must_change_password: boolean
  created_at: string
}

/** GET /v1/admin/participants returns every participant, newest first, without a cursor. */
export type ParticipantList = { items: ParticipantAccount[] }

export type PasswordReset = { temporary_password: string }

function account(raw: ParticipantAccount): ParticipantAccount {
  return {
    id: raw.id,
    email: raw.email,
    active: raw.active,
    must_change_password: raw.must_change_password,
    created_at: raw.created_at,
  }
}

export async function listParticipants(signal?: AbortSignal): Promise<ParticipantList> {
  const list = await apiFetch<ParticipantList>('/v1/admin/participants', { signal })
  return { items: (list?.items ?? []).map(account) }
}

/** Changes only the active flag; the server answers 204. */
export async function setParticipantActive(id: string, active: boolean): Promise<void> {
  await apiFetch<void>(`/v1/admin/participants/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify({ active }),
  })
}

/** Sets an admin-chosen temporary password (12–128 characters); the server echoes it once. */
export async function resetParticipantPassword(
  id: string,
  newTemporaryPassword: string,
  signal?: AbortSignal,
): Promise<PasswordReset> {
  const result = await apiFetch<PasswordReset>(`/v1/admin/participants/${encodeURIComponent(id)}/password-reset`, {
    method: 'POST',
    signal,
    body: JSON.stringify({ new_temporary_password: newTemporaryPassword }),
  })
  return { temporary_password: result.temporary_password }
}

/** POST /v1/admin/participants answers the new participant and its one-time temporary password. */
export type CreatedParticipant = { participant: ParticipantAccount; temporary_password: string }

/**
 * Creates an active participant who must change the server-generated
 * temporary password at first login. 409 account_exists when the email is taken.
 */
export async function createParticipant(email: string, signal?: AbortSignal): Promise<CreatedParticipant> {
  const result = await apiFetch<CreatedParticipant>('/v1/admin/participants', {
    method: 'POST',
    signal,
    body: JSON.stringify({ email }),
  })
  return { participant: account(result.participant), temporary_password: result.temporary_password }
}
