import type { ParticipantAccount } from '../api/participants'

export const participantAccount = (over: Partial<ParticipantAccount> = {}): ParticipantAccount => ({
  id: 'user-1',
  email: 'person@example.com',
  active: true,
  must_change_password: false,
  created_at: '2026-12-03T10:00:00Z',
  ...over,
})
