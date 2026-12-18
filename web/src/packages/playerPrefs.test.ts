import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  CAPTION_SIZE_STORAGE_KEY,
  CONTRAST_STORAGE_KEY,
  readCaptionSizePreference,
  readContrastPreference,
  readTrackPreference,
  readWavePreference,
  TRACK_STORAGE_KEY,
  WAVE_STORAGE_KEY,
  writeCaptionSizePreference,
  writeContrastPreference,
  writeTrackPreference,
  writeWavePreference,
} from './playerPrefs'

afterEach(() => {
  vi.restoreAllMocks()
  window.localStorage.clear()
})

describe('player preferences', () => {
  it('defaults to a normal wave and the backing track', () => {
    expect(readWavePreference()).toBe('normal')
    expect(readTrackPreference()).toBe('accompaniment')
  })

  it('round-trips valid values in localStorage', () => {
    writeWavePreference('pale')
    writeTrackPreference('original')
    expect(window.localStorage.getItem(WAVE_STORAGE_KEY)).toBe('pale')
    expect(window.localStorage.getItem(TRACK_STORAGE_KEY)).toBe('original')
    expect(readWavePreference()).toBe('pale')
    expect(readTrackPreference()).toBe('original')
  })

  it('ignores unknown stored values', () => {
    window.localStorage.setItem(WAVE_STORAGE_KEY, 'loud')
    window.localStorage.setItem(TRACK_STORAGE_KEY, 'vocals')
    expect(readWavePreference()).toBe('normal')
    expect(readTrackPreference()).toBe('accompaniment')
  })

  it('remembers the caption size and high contrast', () => {
    expect(readCaptionSizePreference()).toBe('medium')
    expect(readContrastPreference()).toBe(false)
    writeCaptionSizePreference('xlarge')
    writeContrastPreference(true)
    expect(window.localStorage.getItem(CAPTION_SIZE_STORAGE_KEY)).toBe('xlarge')
    expect(window.localStorage.getItem(CONTRAST_STORAGE_KEY)).toBe('high')
    expect(readCaptionSizePreference()).toBe('xlarge')
    expect(readContrastPreference()).toBe(true)
    writeContrastPreference(false)
    expect(readContrastPreference()).toBe(false)
    window.localStorage.setItem(CAPTION_SIZE_STORAGE_KEY, 'huge')
    expect(readCaptionSizePreference()).toBe('medium')
  })

  it('survives unavailable storage', () => {
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(readWavePreference()).toBe('normal')
    expect(() => writeWavePreference('off')).not.toThrow()
    expect(() => writeTrackPreference('original')).not.toThrow()
  })
})
