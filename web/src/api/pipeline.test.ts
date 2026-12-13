import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { getPipelineOptions, getRecognizedLyrics, reprocessProduction } from './pipeline'

const P = '11111111-1111-4111-8111-111111111111'

afterEach(() => vi.unstubAllGlobals())

describe('pipeline api', () => {
  it('reads options and posts a reprocess', async () => {
    const opts = { whisper_model: { default: 'medium', allowed: ['medium'] }, demucs_model: { default: 'htdemucs', allowed: ['htdemucs', 'htdemucs_6s'] },
      score_transcriber: { default: 'basic_pitch', allowed: ['basic_pitch', 'stem_ensemble'] } }
    const mock = stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: opts },
      [`POST /v1/productions/${P}/reprocess`]: { status: 202, body: { id: 'j1', kind: 'ingest', status: 'queued' } } })
    expect(await getPipelineOptions()).toEqual(opts)
    await reprocessProduction(P, { whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
    const [, init] = callsTo(mock, 'POST', `/v1/productions/${P}/reprocess`)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
  })

  it('rejects malformed options', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: { whisper_model: { default: 'm' } } } })
    await expect(getPipelineOptions()).rejects.toThrow()
  })

  it('treats a missing recognized text as null', async () => {
    stubFetch({ [`GET /v1/productions/${P}/recognized-lyrics`]: { status: 404, body: { code: 'recognized_lyrics_not_found', message: 'x' } } })
    expect(await getRecognizedLyrics(P)).toBeNull()
  })

  it('treats an empty recognized text as null and returns real text', async () => {
    stubFetch({ [`GET /v1/productions/${P}/recognized-lyrics`]: [{ status: 200, body: { text: '' } }, { status: 200, body: { text: 'Раз' } }] })
    expect(await getRecognizedLyrics(P)).toBeNull()
    expect(await getRecognizedLyrics(P)).toBe('Раз')
  })
})
