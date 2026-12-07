import { render } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { vi } from 'vitest'
import type { CatalogItem, PlayerDescriptor } from '../api/catalog'
import { AuthContext, type AuthContextValue, type User } from '../auth/AuthProvider'
import type { Lyrics } from '../editor/types'

export const participantUser = (): User => ({
  id: 'participant-1',
  email: 'person@example.com',
  role: 'participant',
  must_change_password: false,
})

export const adminUser = (): User => ({
  id: 'admin-1',
  email: 'admin@example.com',
  role: 'admin',
  must_change_password: false,
})

export function renderWithAuth(ui: ReactNode, user: User, path = '/') {
  const value: AuthContextValue = {
    state: { status: 'authenticated', user },
    login: vi.fn(async () => user),
    logout: vi.fn(async () => {}),
    expire: vi.fn(),
    refresh: vi.fn(),
    register: vi.fn(async () => user),
    changePassword: vi.fn(async () => user),
  }
  const view = render(
    <AuthContext.Provider value={value}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/catalog/:productionId" element={ui} />
          <Route path="*" element={ui} />
        </Routes>
      </MemoryRouter>
    </AuthContext.Provider>,
  )
  return { ...view, auth: value }
}

export const catalogItem = (id: string, over: Partial<CatalogItem> = {}): CatalogItem => ({
  production_id: id,
  title: id === 'p1' ? 'Song One' : 'Song Two',
  artist: 'Artist',
  language: 'ru',
  duration_ms: 5000,
  accompaniment_mode: 'synth',
  published_at: '2026-12-03T10:00:00Z',
  is_favorite: false,
  ...over,
})

export const playerDescriptor = (over: Partial<PlayerDescriptor> = {}): PlayerDescriptor => ({
  production_id: 'production-1',
  package_id: 'package-v1',
  title: 'Song One',
  artist: 'Artist',
  language: 'ru',
  duration_ms: 5000,
  accompaniment_mode: 'synth',
  video: {
    url: 'https://storage.example/package-v1/final.mp4?signature=test',
    expires_at: '2026-12-03T10:25:00Z',
  },
  words: {
    url: 'https://storage.example/package-v1/words.json?signature=test',
    expires_at: '2026-12-03T10:25:00Z',
  },
  ...over,
})

export const wordsFixture = (): Lyrics => ({
  schema_version: 1,
  duration_ms: 5000,
  language: 'ru',
  lines: [
    {
      id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b',
      text: 'Раз',
      start_ms: 0,
      end_ms: 1000,
      confidence: 1,
      words: [{ text: 'Раз', start_ms: 0, end_ms: 1000, confidence: 1 }],
    },
  ],
})

export const videoElement = () => document.querySelector('video') as HTMLVideoElement
