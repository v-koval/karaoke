import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ACCOMPANIMENT_STORAGE_KEY,
  accompanimentLabels,
  readAccompanimentPreference,
  writeAccompanimentPreference,
} from './accompaniment'
import { requestPreview, type PreviewRequest } from './api/previews'
import { renderRevision, type Package, type RenderRequest } from './api/packages'
import { callsTo, stubFetch } from './test/fetchRoutes'

const REVISION = '0e1d2c3b-4a59-4687-9a8b-7c6d5e4f3a21'
const SOUNDFONT = '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d'

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('accompaniment preference', () => {
  it('defaults to synth when no preference is stored', () => {
    expect(readAccompanimentPreference()).toBe('synth')
  })

  it.each(['', 'original', 'original_with_vocals', 'DEMUCS_NO_VOCALS', 'null', '{}'])(
    'defaults to synth for corrupt or unrecognized value %j',
    (value) => {
      window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, value)
      expect(readAccompanimentPreference()).toBe('synth')
    },
  )

  it('round-trips both supported modes', () => {
    writeAccompanimentPreference('demucs_no_vocals')
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('demucs_no_vocals')
    expect(readAccompanimentPreference()).toBe('demucs_no_vocals')

    writeAccompanimentPreference('synth')
    expect(readAccompanimentPreference()).toBe('synth')
  })

  it('defaults to synth when browser storage access is denied', () => {
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError')
    })
    expect(readAccompanimentPreference()).toBe('synth')
    expect(() => writeAccompanimentPreference('demucs_no_vocals')).not.toThrow()
  })

  it('defaults to synth when getItem fails', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError')
    })
    expect(readAccompanimentPreference()).toBe('synth')
  })

  it('does not throw when setItem fails', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError')
    })
    expect(() => writeAccompanimentPreference('demucs_no_vocals')).not.toThrow()
  })

  it('labels exactly the two accompaniment modes', () => {
    expect(accompanimentLabels).toEqual({
      synth: 'Синтез',
      demucs_no_vocals: 'Оригинал без вокала',
    })
  })
})

describe('mode-aware API requests', () => {
  it('serializes a synth preview request unchanged', async () => {
    const fetchMock = stubFetch({
      [`POST /v1/revisions/${REVISION}/previews`]: {
        status: 201,
        body: { job: { id: 'job', status: 'queued' }, created: true },
      },
    })
    const request = {
      start_ms: 1000,
      end_ms: 2000,
      accompaniment_mode: 'synth',
      soundfont_id: SOUNDFONT,
    } satisfies PreviewRequest

    await requestPreview(REVISION, request)

    const [, init] = callsTo(fetchMock, 'POST', `/v1/revisions/${REVISION}/previews`)[0]
    expect(init?.body).toBe(JSON.stringify(request))
  })

  it('serializes a separated preview request without soundfont_id', async () => {
    const fetchMock = stubFetch({
      [`POST /v1/revisions/${REVISION}/previews`]: {
        status: 201,
        body: { job: { id: 'job', status: 'queued' }, created: true },
      },
    })
    const request = {
      start_ms: 1000,
      end_ms: 2000,
      accompaniment_mode: 'demucs_no_vocals',
    } satisfies PreviewRequest

    await requestPreview(REVISION, request)

    const [, init] = callsTo(fetchMock, 'POST', `/v1/revisions/${REVISION}/previews`)[0]
    expect(init?.body).toBe(JSON.stringify(request))
    expect(JSON.parse(String(init?.body))).not.toHaveProperty('soundfont_id')
  })

  it('serializes a synth render request unchanged', async () => {
    const fetchMock = stubFetch({
      [`POST /v1/revisions/${REVISION}/render`]: {
        status: 202,
        body: { job: null, package: null, created: true, render_config_hash: 'hash' },
      },
    })
    const request = {
      accompaniment_mode: 'synth',
      soundfont_id: SOUNDFONT,
      reviewed: true,
      allow_empty_score: true,
    } satisfies RenderRequest

    await renderRevision(REVISION, request)

    const [, init] = callsTo(fetchMock, 'POST', `/v1/revisions/${REVISION}/render`)[0]
    expect(init?.body).toBe(JSON.stringify(request))
  })

  it('serializes a separated render request without soundfont_id', async () => {
    const fetchMock = stubFetch({
      [`POST /v1/revisions/${REVISION}/render`]: {
        status: 202,
        body: { job: null, package: null, created: true, render_config_hash: 'hash' },
      },
    })
    const request = {
      accompaniment_mode: 'demucs_no_vocals',
      reviewed: true,
      allow_empty_score: false,
    } satisfies RenderRequest

    await renderRevision(REVISION, request)

    const [, init] = callsTo(fetchMock, 'POST', `/v1/revisions/${REVISION}/render`)[0]
    expect(init?.body).toBe(JSON.stringify(request))
    expect(JSON.parse(String(init?.body))).not.toHaveProperty('soundfont_id')
  })
})

describe('mode-aware package response', () => {
  const metadata = {
    id: '7c6b5a49-3827-4615-8a4b-3c2d1e0f9a8b',
    production_id: '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a',
    revision_id: REVISION,
    version: 1,
    render_config_hash: 'hash',
    duration_ms: 5000,
    created_by: 'user',
    created_at: '2026-11-26T10:00:00Z',
  }

  it('retains a required SoundFont for synth and permits its omission for separated audio', () => {
    const synth: Package = { ...metadata, accompaniment_mode: 'synth', soundfont_id: SOUNDFONT }
    const separated: Package = { ...metadata, accompaniment_mode: 'demucs_no_vocals' }

    expect(synth.soundfont_id).toBe(SOUNDFONT)
    expect(separated).not.toHaveProperty('soundfont_id')
  })
})

// These controls are typechecked by tsc but intentionally never executed.
// Predeclared variables prove the constraints cannot be bypassed structurally.
function compileTimePreviewRequestControls(): void {
  const validSeparated = {
    start_ms: 1000,
    end_ms: 2000,
    accompaniment_mode: 'demucs_no_vocals',
  } as const
  const validSeparatedUnion: PreviewRequest = validSeparated
  requestPreview(REVISION, validSeparatedUnion)

  const legacyWithoutMode = { start_ms: 1000, end_ms: 2000, soundfont_id: SOUNDFONT }
  // @ts-expect-error preview requests always require an explicit accompaniment mode
  requestPreview(REVISION, legacyWithoutMode)

  const separatedWithSoundfont = { ...validSeparated, soundfont_id: SOUNDFONT }
  // @ts-expect-error separated previews prohibit soundfont_id on predeclared variables
  const rejectedSeparated: PreviewRequest = separatedWithSoundfont
  // @ts-expect-error separated preview requests reject soundfont_id through structural typing
  requestPreview(REVISION, separatedWithSoundfont)
  void rejectedSeparated

  const legacyWithMode = { ...legacyWithoutMode, accompaniment_mode: 'original_with_vocals' } as const
  // @ts-expect-error an invalid accompaniment mode is not a PreviewRequest
  const rejectedLegacy: PreviewRequest = legacyWithMode
  // @ts-expect-error an original-with-vocals preview request is rejected
  requestPreview(REVISION, legacyWithMode)
  void rejectedLegacy
}

function compileTimeRenderRequestControls(): void {
  const validSeparated = {
    accompaniment_mode: 'demucs_no_vocals',
    reviewed: true,
    allow_empty_score: false,
  } as const
  const validSeparatedUnion: RenderRequest = validSeparated
  renderRevision(REVISION, validSeparatedUnion)

  const validSynth = {
    accompaniment_mode: 'synth',
    soundfont_id: SOUNDFONT,
    reviewed: true,
    allow_empty_score: false,
  } as const
  const validSynthUnion: RenderRequest = validSynth
  renderRevision(REVISION, validSynthUnion)

  const legacyWithoutMode = { soundfont_id: SOUNDFONT, reviewed: true, allow_empty_score: false }
  // @ts-expect-error render requests always require an explicit accompaniment mode
  renderRevision(REVISION, legacyWithoutMode)

  const separatedWithSoundfont = { ...validSeparated, soundfont_id: SOUNDFONT }
  // @ts-expect-error separated renders prohibit soundfont_id on predeclared variables
  const rejectedSeparated: RenderRequest = separatedWithSoundfont
  // @ts-expect-error separated render requests reject soundfont_id through structural typing
  renderRevision(REVISION, separatedWithSoundfont)
  void rejectedSeparated

  const legacyWithMode = { ...validSynth, accompaniment_mode: 'original_with_vocals' } as const
  // @ts-expect-error an invalid accompaniment mode is not a RenderRequest
  const rejectedLegacy: RenderRequest = legacyWithMode
  // @ts-expect-error an original-with-vocals render request is rejected
  renderRevision(REVISION, legacyWithMode)
  void rejectedLegacy
}
