/**
 * Player choices remembered by this browser only (never in user settings on
 * the server). Storage may be unavailable; the in-memory choice still works.
 */
export type WaveMode = 'normal' | 'pale' | 'off'
export type TrackChoice = 'accompaniment' | 'original'

export const WAVE_STORAGE_KEY = 'karaoke.player.wave'
export const TRACK_STORAGE_KEY = 'karaoke.player.track'

export const WAVE_MODES: readonly (readonly [WaveMode, string])[] = [
  ['normal', 'Обычная'],
  ['pale', 'Бледная'],
  ['off', 'Выкл'],
]

function read<T extends string>(key: string, allowed: readonly T[], fallback: T): T {
  try {
    const value = window.localStorage.getItem(key)
    return allowed.includes(value as T) ? (value as T) : fallback
  } catch {
    return fallback
  }
}

function write(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // The in-memory choice remains usable when browser storage is unavailable.
  }
}

export const readWavePreference = (): WaveMode => read(WAVE_STORAGE_KEY, ['normal', 'pale', 'off'], 'normal')
export const writeWavePreference = (mode: WaveMode): void => write(WAVE_STORAGE_KEY, mode)
export const readTrackPreference = (): TrackChoice => read(TRACK_STORAGE_KEY, ['accompaniment', 'original'], 'accompaniment')
export const writeTrackPreference = (track: TrackChoice): void => write(TRACK_STORAGE_KEY, track)

export type CaptionSize = 'small' | 'medium' | 'large' | 'xlarge'
export const CAPTION_SIZE_STORAGE_KEY = 'karaoke.player.caption-size'
export const CONTRAST_STORAGE_KEY = 'karaoke.player.contrast'

export const readCaptionSizePreference = (): CaptionSize =>
  read(CAPTION_SIZE_STORAGE_KEY, ['small', 'medium', 'large', 'xlarge'], 'medium')
export const writeCaptionSizePreference = (size: CaptionSize): void => write(CAPTION_SIZE_STORAGE_KEY, size)
export const readContrastPreference = (): boolean => read(CONTRAST_STORAGE_KEY, ['high', 'normal'], 'normal') === 'high'
export const writeContrastPreference = (high: boolean): void => write(CONTRAST_STORAGE_KEY, high ? 'high' : 'normal')
