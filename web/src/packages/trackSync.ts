/** Drift (s) below which the audio simply follows the video rate. */
export const SYNC_TOLERANCE_S = 0.04
/** Drift (s) above which the audio is re-seeked instead of nudged. */
export const SEEK_THRESHOLD_S = 0.15
const NUDGE = 0.03
/** HTMLMediaElement.HAVE_FUTURE_DATA (not defined on every test double). */
const HAVE_FUTURE_DATA = 3

/** One correction of the original-track audio against the video clock. */
export function driftStep(videoTime: number, audioTime: number, videoRate: number): { rate: number; seek?: number } {
  const drift = audioTime - videoTime
  if (Math.abs(drift) > SEEK_THRESHOLD_S) return { rate: videoRate, seek: videoTime }
  if (Math.abs(drift) > SYNC_TOLERANCE_S) return { rate: Math.round(videoRate * (drift > 0 ? 1 - NUDGE : 1 + NUDGE) * 100) / 100 }
  return { rate: videoRate }
}

/**
 * Which element is muted. Only `muted` is used (iOS ignores `volume`), so the
 * switch never interrupts playback. `heard`: the original is selected and
 * can play; `viewerMuted`: the viewer muted the player (native control).
 */
export function trackMutes(heard: boolean, viewerMuted: boolean): { video: boolean; audio: boolean } {
  return { video: viewerMuted || heard, audio: viewerMuted || !heard }
}

/** True for a play() rejection caused by a later pause or load (not a refusal). */
export const isInterrupted = (err: unknown) => (err as { name?: unknown } | null)?.name === 'AbortError'

export type TrackSyncOptions = {
  /** A play() of the audio was rejected for another reason than an interruption (e.g. NotAllowedError). */
  onPlayRejected?: (err: unknown) => void
}

/**
 * Keeps the original-track <audio> on the <video> clock. The video is the
 * master: this never plays, pauses or seeks it. Returns the detach function.
 */
export function attachTrackSync(video: HTMLMediaElement, audio: HTMLMediaElement, opts: TrackSyncOptions = {}): () => void {
  const play = () => {
    void audio.play()?.catch((err: unknown) => {
      if (!isInterrupted(err)) opts.onPlayRejected?.(err)
    })
  }
  const follow = () => {
    audio.currentTime = video.currentTime
    audio.playbackRate = video.playbackRate
    if (!video.paused) play()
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
    // An audio still seeking or waiting for data is not seeked again on every
    // timeupdate (that would restart its loading forever); it is resynced
    // once it can play.
    if (step.seek !== undefined && !audio.seeking && audio.readyState >= HAVE_FUTURE_DATA) audio.currentTime = step.seek
    audio.playbackRate = step.rate
    if (audio.paused) play()
  }
  const volume = () => {
    audio.volume = video.volume
  }
  volume()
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
