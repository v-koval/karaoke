import { useEffect, useRef, useState, type RefObject } from 'react'
import { ApiError, isAbort } from '../api/client'
import type { SignedUrl } from '../api/productions'
import { refreshDelay } from '../api/signedUrl'
import type { TrackChoice } from './playerPrefs'
import { applyTrack, attachTrackSync } from './trackSync'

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
 */
export function useOriginalTrack({ sourceId, resolveOriginal, videoRef, track, onUnauthorized }: OriginalTrackOptions): OriginalTrack {
  const onUnauthorizedRef = useRef(onUnauthorized)
  onUnauthorizedRef.current = onUnauthorized
  const audioRef = useRef<HTMLAudioElement>(null)
  const [originalUrl, setOriginalUrl] = useState<string | null>(null)
  const [originalLoad, setOriginalLoad] = useState(0)
  const [originalFailed, setOriginalFailed] = useState(false)
  const [audioReady, setAudioReady] = useState(false)
  // A media error re-resolves the original once; a second error before it
  // could play again gives it up. A successful load re-arms the retry.
  const originalRetriedRef = useRef(false)
  // A URL refreshed while the original plays; swapped in once both are paused.
  const pendingOriginalRef = useRef<string | null>(null)
  // Set by the scheduled refresh: its failure keeps the current, still-valid URL.
  const originalProactiveRef = useRef(false)

  useEffect(() => {
    originalRetriedRef.current = false
    pendingOriginalRef.current = null
    originalProactiveRef.current = false
    setOriginalFailed(false)
    setOriginalUrl(null)
    setAudioReady(false)
  }, [sourceId])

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
        // keeps the current original; a later media error retries it.
        if (proactive) return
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
      setAudioReady(true)
    }
    const notReady = () => setAudioReady(false)
    const onError = () => {
      setAudioReady(false)
      pendingOriginalRef.current = null
      if (!originalRetriedRef.current) {
        originalRetriedRef.current = true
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
      [audio, 'loadstart', notReady],
      [audio, 'emptied', notReady],
      [audio, 'error', onError],
      [audio, 'pause', swapPending],
    ]
    if (video) handlers.push([video, 'pause', swapPending])
    for (const [target, type, fn] of handlers) target.addEventListener(type, fn)
    return () => {
      for (const [target, type, fn] of handlers) target.removeEventListener(type, fn)
    }
  }, [videoRef, originalUrl, originalFailed])

  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video) return
    if (!audio) {
      // No original (yet, or any more): the video's own backing track is heard.
      video.muted = false
      return
    }
    applyTrack(video, audio, track, audioReady)
  }, [videoRef, track, audioReady, originalUrl, originalFailed])

  // While the original exists it follows the video; detaching (also on
  // unmount) pauses it.
  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video || !audio) return
    return attachTrackSync(video, audio)
  }, [videoRef, originalUrl, originalFailed])

  return { audioRef, originalUrl, originalFailed, audioReady }
}
