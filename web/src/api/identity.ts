import { apiFetch } from './client'

export type User = {
  id: string
  email: string
  role: 'admin' | 'editor' | 'participant'
  must_change_password: boolean
}

export type RegistrationChallenge = {
  challenge_id: string
  challenge: string
  difficulty: number
  expires_at: string
}

export type RegisterParticipantInput = {
  email: string
  password: string
  challenge_id: string
  challenge: string
  nonce: string
}

export const issueRegistrationChallenge = (signal?: AbortSignal) =>
  apiFetch<RegistrationChallenge>('/v1/auth/register/challenge', { method: 'POST', csrf: false, signal })

export const registerParticipant = (input: RegisterParticipantInput, signal?: AbortSignal) =>
  apiFetch<User>('/v1/auth/register', {
    method: 'POST',
    csrf: false,
    body: JSON.stringify({
      email: input.email,
      password: input.password,
      challenge_id: input.challenge_id,
      challenge: input.challenge,
      nonce: input.nonce,
    }),
    signal,
  })

export const changePassword = (current_password: string, new_password: string, signal?: AbortSignal) =>
  apiFetch<User>('/v1/auth/password/change', {
    method: 'POST',
    body: JSON.stringify({ current_password, new_password }),
    signal,
  })

/**
 * Whether participants may register themselves (REGISTRATION_ENABLED on the
 * server). Only an explicit `false` closes registration.
 */
export async function registrationEnabled(signal?: AbortSignal): Promise<boolean> {
  const res = await apiFetch<{ enabled?: unknown }>('/v1/auth/register/status', { signal })
  return res?.enabled !== false
}
