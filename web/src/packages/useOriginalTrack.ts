import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { ApiError, isAbort } from '../api/client'
import type { SignedUrl } from '../api/productions'
import { refreshDelay } from '../api/signedUrl'
import type { TrackChoice } from './playerPrefs'
import { attachTrackSync, isInterrupted, SEEK_THRESHOLD_S, trackMutes } from './trackSync'

/** HTMLMediaElement.HAVE_FUTURE_DATA. */
const HAVE_FUTURE_DATA = 3
/** MediaError.MEDIA_ERR_DECODE: the file (or the audio output) is unusable; a new URL cannot help. */
const MEDIA_ERR_DECODE = 3
/** Automatic re-resolves of the original per source, even when each one loaded before failing again. */
const MAX_ORIGINAL_RETRIES = 3

export type OriginalTrackOptions = {
  sourceId: string
  /** Resolves a short-lived signed URL of the original; absent: no original. Memoized per sourceId. */
  resolveOriginal?: (signal?: AbortSignal) => Promise<SignedUrl>
  /** The master <video>. */
  videoRef: RefObject<HTMLVideoElement | null>
  /** The viewer's track choice. */
  track: TrackChoice
  /** Called when a resolve answers 401. */
  onUnauthorized?: () => void
}

export type OriginalTrack = {
  /** Attach to the hidden <audio> rendered while originalUrl is set and the original has not failed. */
  audioRef: RefObject<HTMLAudioElement | null>
  originalUrl: string | null
  /** The original was given up (resolve failed or repeated media errors): the backing track plays. */
  originalFailed: boolean
  /** The <audio> can play; until then the backing track is heard. */
  audioReady: boolean
  /** The browser refused to play the original outside a user gesture; the backing track is heard until the next gesture. */
  blocked: boolean
  /** The original is what the viewer hears (selected, ready, not refused, not failed). */
  heard: boolean
  /**
   * To be called synchronously inside a user gesture (click) that selects a
   * track or starts playback: applies the choice at once and starts the
   * original within the gesture (Safari/iOS allow audible play() only there).
   */
  gesture: (track: TrackChoice, videoPlaying: boolean) => void
}

/**
 * Lifecycle of the optional original track: a hidden <audio> plays the
 * original on the video's clock. Both elements always play; switching only
 * flips `muted`, so it never pauses or seeks the video. The original is heard
 * only once it can play.
 *
 * Its short-lived signed URL is resolved, refreshed before expiry (swapped in
 * only while both elements are paused), re-resolved once after a media error
 * and given up after a second error before it could play again.
 *
 * The viewer's own mute (the video's native control) is kept apart from the
 * track switch: while the original is heard the video is muted by the player,
 * and pressing the native mute button toggles the original instead.
 */
export function useOriginalTrack({ sourceId, resolveOriginal, videoRef, track, onUnauthorized }: OriginalTrackOptions): OriginalTrack {
  const onUnauthorizedRef = useRef(onUnauthorized)
  onUnauthorizedRef.current = onUnauthorized
  const audioRef = useRef<HTMLAudioElement>(null)
  const [originalUrl, setOriginalUrl] = useState<string | null>(null)
  const originalUrlRef = useRef(originalUrl)
  originalUrlRef.current = originalUrl
  const [originalLoad, setOriginalLoad] = useState(0)
  const [originalFailed, setOriginalFailed] = useState(false)
  const [audioReady, setAudioReadyState] = useState(false)
  const audioReadyRef = useRef(false)
  const setAudioReady = useCallback((ready: boolean) => {
    audioReadyRef.current = ready
    setAudioReadyState(ready)
  }, [])
  const [blocked, setBlockedState] = useState(false)
  const blockedRef = useRef(false)
  const setBlocked = useCallback((value: boolean) => {
    blockedRef.current = value
    setBlockedState(value)
  }, [])
  // The latest choice; a gesture updates it before the re-render.
  const trackRef = useRef(track)
  trackRef.current = track
  // The viewer's own mute, and the muted value the player last wrote to the
  // video (a volumechange that disagrees with it is the viewer's).
  const viewerMutedRef = useRef(false)
  const writtenVideoMutedRef = useRef<boolean | null>(null)
  // A media error re-resolves the original once; a second error before it
  // could play again gives it up. A successful load re-arms the retry, at
  // most MAX_ORIGINAL_RETRIES times per source (no endless error/reload
  // cycle); a decode error gives it up at once.
  const originalRetriedRef = useRef(false)
  const originalRetriesRef = useRef(0)
  // A URL refreshed while the original plays; swapped in once both are paused.
  const pendingOriginalRef = useRef<string | null>(null)
  // Set by the scheduled refresh: its failure keeps the current, still-valid URL.
  const originalProactiveRef = useRef(false)
  // Set when the original stalls: once it can play again it is resynced once.
  const resyncRef = useRef(false)

  const heardNow = () => !!audioRef.current && trackRef.current === 'original' && audioReadyRef.current && !blockedRef.current

  const applyRef = useRef<() => void>(() => {})
  const playAudioRef = useRef<(audio: HTMLMediaElement) => void>(() => {})
  const onPlayRejected = (err: unknown) => {
    // A refusal (autoplay policy) while the original should be heard: the
    // backing track stays audible and the next gesture tries again. With the
    // backing track selected a refused (muted) play changes nothing audible;
    // the next Play or switch gesture starts the original anyway.
    if (isInterrupted(err) || (err as { name?: unknown } | null)?.name !== 'NotAllowedError') return
    if (trackRef.current !== 'original' || blockedRef.current) return
    setBlocked(true)
    applyRef.current()
  }
  const onPlayRejectedRef = useRef(onPlayRejected)
  onPlayRejectedRef.current = onPlayRejected
  playAudioRef.current = (audio) => {
    void audio.play()?.catch(onPlayRejected)
  }
  applyRef.current = () => {
    const video = videoRef.current
    if (!video) return
    const audio = audioRef.current
    const heard = heardNow()
    const mutes = trackMutes(heard, viewerMutedRef.current)
    writtenVideoMutedRef.current = mutes.video
    video.muted = mutes.video
    if (!audio) return
    audio.muted = mutes.audio
    // WebKit may pause a muted-started audio when it is unmuted by script.
    if (heard && !mutes.audio && audio.paused && !video.paused) playAudioRef.current(audio)
  }

  useEffect(() => {
    originalRetriedRef.current = false
    originalRetriesRef.current = 0
    pendingOriginalRef.current = null
    originalProactiveRef.current = false
    resyncRef.current = false
    setOriginalFailed(false)
    setOriginalUrl(null)
    setAudioReady(false)
    setBlocked(false)
  }, [sourceId, setAudioReady, setBlocked])

  useEffect(() => {
    if (!resolveOriginal || originalFailed) return
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    const proactive = originalProactiveRef.current
    originalProactiveRef.current = false
    const scheduleRefresh = (expires: number) => {
      timer = setTimeout(() => {
        originalProactiveRef.current = true
        setOriginalLoad((n) => n + 1)
      }, refreshDelay(expires - Date.now()))
    }
    resolveOriginal(ctrl.signal).then(
      (signed) => {
        if (ctrl.signal.aborted) return
        const audio = audioRef.current
        // A refresh while the original plays keeps the current URL (valid
        // for the request in flight); the new one is set on the next pause.
        if (audio && !audio.paused) pendingOriginalRef.current = signed.url
        else {
          pendingOriginalRef.current = null
          setOriginalUrl(signed.url)
        }
        const expires = Date.parse(signed.expires_at)
        if (Number.isFinite(expires)) scheduleRefresh(expires)
      },
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) onUnauthorizedRef.current?.()
        // A failed scheduled refresh (e.g. a newer version was published)
        // keeps the current original; a later media error retries it. With
        // no current URL (a media error dropped it) there is nothing to keep.
        if (proactive && originalUrlRef.current !== null) return
        setOriginalFailed(true)
      },
    )
    return () => {
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [sourceId, resolveOriginal, originalLoad, originalFailed])

  useEffect(() => {
    const audio = audioRef.current
    const video = videoRef.current
    if (!audio) return
    const ready = () => {
      originalRetriedRef.current = false
      if (resyncRef.current) {
        resyncRef.current = false
        if (video && Math.abs(audio.currentTime - video.currentTime) > SEEK_THRESHOLD_S) audio.currentTime = video.currentTime
      }
      setAudioReady(true)
    }
    const notReady = () => setAudioReady(false)
    let stalledAt = 0
    const stalled = () => {
      resyncRef.current = true
      stalledAt = audio.currentTime
      setAudioReady(false)
    }
    // Some engines (WebKit/GStreamer) resume a stalled audio without a new
    // canplay and keep reporting HAVE_CURRENT_DATA: advancing time proves it plays.
    const onTimeUpdate = () => {
      if (resyncRef.current && !audio.paused && audio.currentTime > stalledAt + 0.1) ready()
    }
    // Waiting caused by a resync seek of its own is short; it stays heard.
    const onWaiting = () => {
      if (!audio.seeking) stalled()
    }
    const onStalled = () => {
      if (audio.readyState < HAVE_FUTURE_DATA) stalled()
    }
    const onError = () => {
      setAudioReady(false)
      pendingOriginalRef.current = null
      // An error-driven retry is never a scheduled refresh (whose failure is ignored).
      originalProactiveRef.current = false
      const retryable = audio.error?.code !== MEDIA_ERR_DECODE && originalRetriesRef.current < MAX_ORIGINAL_RETRIES
      if (retryable && !originalRetriedRef.current) {
        originalRetriedRef.current = true
        originalRetriesRef.current += 1
        setOriginalUrl(null)
        setOriginalLoad((n) => n + 1)
        return
      }
      setOriginalFailed(true)
    }
    const swapPending = () => {
      const pending = pendingOriginalRef.current
      if (pending === null || !audio.paused || (video && !video.paused)) return
      pendingOriginalRef.current = null
      setOriginalUrl(pending)
    }
    const handlers: [EventTarget, string, () => void][] = [
      [audio, 'canplay', ready],
      [audio, 'canplaythrough', ready],
      [audio, 'playing', ready],
      [audio, 'loadstart', notReady],
      [audio, 'emptied', notReady],
      [audio, 'waiting', onWaiting],
      [audio, 'stalled', onStalled],
      [audio, 'timeupdate', onTimeUpdate],
      [audio, 'error', onError],
      [audio, 'pause', swapPending],
    ]
    if (video) handlers.push([video, 'pause', swapPending])
    for (const [target, type, fn] of handlers) target.addEventListener(type, fn)
    return () => {
      for (const [target, type, fn] of handlers) target.removeEventListener(type, fn)
    }
  }, [videoRef, originalUrl, originalFailed, setAudioReady])

  // The viewer's native mute: a volumechange whose muted value differs from
  // the player's last write. While the original is heard the video shows as
  // muted, so pressing its mute button toggles the original instead (raising
  // the volume from muted unmutes it).
  useEffect(() => {
    const video = videoRef.current
    if (!video) return
    let lastVolume = video.volume
    const onVolume = () => {
      const volumeChanged = video.volume !== lastVolume
      lastVolume = video.volume
      if (writtenVideoMutedRef.current === null || video.muted === writtenVideoMutedRef.current) return
      if (heardNow()) viewerMutedRef.current = volumeChanged && !video.muted ? false : !viewerMutedRef.current
      else viewerMutedRef.current = video.muted
      applyRef.current()
    }
    video.addEventListener('volumechange', onVolume)
    return () => video.removeEventListener('volumechange', onVolume)
  }, [videoRef])

  useEffect(() => {
    applyRef.current()
  }, [track, audioReady, blocked, originalUrl, originalFailed])

  // While the original exists it follows the video; detaching (also on
  // unmount) pauses it.
  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video || !audio) return
    return attachTrackSync(video, audio, { onPlayRejected: (err) => onPlayRejectedRef.current(err) })
  }, [videoRef, originalUrl, originalFailed])

  const gesture = (next: TrackChoice, videoPlaying: boolean) => {
    trackRef.current = next
    if (blockedRef.current) setBlocked(false)
    applyRef.current()
    const video = videoRef.current
    const audio = audioRef.current
    if (!video || !audio || !videoPlaying) return
    if (audio.paused) {
      if (Math.abs(audio.currentTime - video.currentTime) > SEEK_THRESHOLD_S) audio.currentTime = video.currentTime
      audio.playbackRate = video.playbackRate
    }
    // Also when it already plays (muted): a play() inside the gesture lets
    // WebKit keep it playing once it is unmuted.
    playAudioRef.current(audio)
  }

  const heard = !!originalUrl && !originalFailed && track === 'original' && audioReady && !blocked
  return { audioRef, originalUrl, originalFailed, audioReady, blocked, heard, gesture }
}
