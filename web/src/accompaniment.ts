export type AccompanimentMode = 'synth' | 'demucs_no_vocals'

export const ACCOMPANIMENT_STORAGE_KEY = 'karaoke.accompaniment-mode'

export const accompanimentLabels: Record<AccompanimentMode, string> = {
  synth: 'Синтез',
  demucs_no_vocals: 'Оригинал без вокала',
}

export function readAccompanimentPreference(): AccompanimentMode {
  try {
    return window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY) === 'demucs_no_vocals'
      ? 'demucs_no_vocals'
      : 'synth'
  } catch {
    return 'synth'
  }
}

export function writeAccompanimentPreference(mode: AccompanimentMode): void {
  try {
    window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, mode)
  } catch {
    // In-memory selection remains usable when browser storage is unavailable.
  }
}
