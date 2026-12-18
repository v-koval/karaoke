import type { TrackChoice } from './playerPrefs'

/** Drift (s) below which the audio simply follows the video rate. */
export const SYNC_TOLERANCE_S = 0.04
/** Drift (s) above which the audio is re-seeked instead of nudged. */
export const SEEK_THRESHOLD_S = 0.15
const NUDGE = 0.03

/** One correction of the original-track audio against the video clock. */
export function driftStep(videoTime: number, audioTime: number, videoRate: number): { rate: number; seek?: number } {
  const drift = audioTime - videoTime
  if (Math.abs(drift) > SEEK_THRESHOLD_S) return { rate: videoRate, seek: videoTime }
  if (Math.abs(drift) > SYNC_TOLERANCE_S) return { rate: Math.round(videoRate * (drift > 0 ? 1 - NUDGE : 1 + NUDGE) * 100) / 100 }
  return { rate: videoRate }
}

/**
 * Which element is heard. Only `muted` is used (iOS ignores `volume`), so the
 * switch never interrupts playback. The original is heard only once it can play.
 */
export function applyTrack(video: HTMLMediaElement, audio: HTMLMediaElement, track: TrackChoice, audioReady: boolean): void {
  const original = track === 'original' && audioReady
  video.muted = original
  audio.muted = !original
}

/**
 * Keeps the original-track <audio> on the <video> clock. The video is the
 * master: this never plays, pauses or seeks it. Returns the detach function.
 */
export function attachTrackSync(video: HTMLMediaElement, audio: HTMLMediaElement): () => void {
  const follow = () => {
    audio.currentTime = video.currentTime
    audio.playbackRate = video.playbackRate
    if (!video.paused) void audio.play()?.catch(() => {})
  }
  const stop = () => {
    if (!audio.paused) audio.pause()
  }
  const seek = () => {
    audio.currentTime = video.currentTime
  }
  const correct = () => {
    if (video.paused) return
    const step = driftStep(video.currentTime, audio.currentTime, video.playbackRate)
    if (step.seek !== undefined) audio.currentTime = step.seek
    audio.playbackRate = step.rate
    if (audio.paused) void audio.play()?.catch(() => {})
  }
  const volume = () => {
    audio.volume = video.volume
  }
  const handlers: [string, () => void][] = [
    ['playing', follow],
    ['pause', stop],
    ['waiting', stop],
    ['ended', stop],
    ['seeking', seek],
    ['ratechange', correct],
    ['timeupdate', correct],
    ['volumechange', volume],
  ]
  for (const [type, fn] of handlers) video.addEventListener(type, fn)
  return () => {
    for (const [type, fn] of handlers) video.removeEventListener(type, fn)
    stop()
  }
}
