import type { Lyrics, Score, Visualizer } from './types'

// Stable lowercase UUIDs used by editor tests.
export const PRODUCTION = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
export const REV1 = '0e1d2c3b-4a59-4687-9a8b-7c6d5e4f3a21'
export const REV2 = '1f2e3d4c-5b6a-4798-8b9c-8d7e6f5a4b32'
export const REV3 = '2a3b4c5d-6e7f-4809-9cad-9e8f7a6b5c43'
export const BASS = 'd0f43cf6-fb6c-4f17-b5fd-366084c2a502'
export const DRUMS = '3f1c2b9a-7e4d-4c1a-9b2e-5a6d7c8e9f01'
export const N1 = '8b2c7048-23ef-45aa-9767-efabf17fbf55'
export const N2 = '1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d'
export const D1 = '9c8b7a6d-5e4f-4321-8fed-cba987654321'
export const NEW1 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1'
export const NEW2 = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2'

export function makeScore(): Score {
  return {
    schema_version: 1,
    duration_ms: 4000,
    ppq: 480,
    tempos: [{ time_ms: 0, bpm: 120 }],
    tracks: [
      {
        id: BASS, name: 'Bass', kind: 'pitched', channel: 1, program: 33, volume: 100, pan: 64, muted: false,
        notes: [
          { id: N1, pitch: 48, start_ms: 0, duration_ms: 500, velocity: 90 },
          { id: N2, pitch: 50, start_ms: 1000, duration_ms: 250, velocity: 80 },
        ],
      },
      {
        id: DRUMS, name: 'Drums', kind: 'drums', channel: 9, program: 0, volume: 110, pan: 64, muted: false,
        notes: [{ id: D1, pitch: 36, start_ms: 0, duration_ms: 100, velocity: 100 }],
      },
    ],
  }
}

export function makeLyrics(): Lyrics {
  return {
    schema_version: 1,
    duration_ms: 4000,
    language: 'ru',
    lines: [{
      id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b', text: 'Привет', start_ms: 0, end_ms: 500, confidence: 0.9,
      words: [{ text: 'Привет', start_ms: 0, end_ms: 500, confidence: 0.9 }],
    }],
  }
}

export function makeVisualizer(): Visualizer {
  return { schema_version: 1, theme: 'dark', background: '#000000', foreground: '#FFFFFF', show_wave: true }
}

export interface RevisionFixture {
  id: string
  production_id: string
  number: number
  version: number
  parent_id: string | null
  base_version: number | null
  change_summary: string
  created_by: string
  created_at: string
  current: boolean
  published: boolean
  score?: Score
  lyrics?: Lyrics
  visualizer?: Visualizer
}

export function makeRevision(over: Partial<RevisionFixture> = {}, withDocs = true): RevisionFixture {
  const base: RevisionFixture = {
    id: REV1, production_id: PRODUCTION, number: 1, version: 1, parent_id: null, base_version: null,
    change_summary: '', created_by: 'u1', created_at: '2026-11-25T10:00:00Z', current: true, published: false,
  }
  const docs = withDocs ? { score: makeScore(), lyrics: makeLyrics(), visualizer: makeVisualizer() } : {}
  return { ...base, ...docs, ...over }
}
