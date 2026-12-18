import { Fragment, useCallback, useEffect, useId, useRef, useState, type CSSProperties, type ReactElement } from 'react'
import { ApiError, isAbort } from '../api/client'
import type { SignedUrl } from '../api/productions'
import { refreshDelay } from '../api/signedUrl'
import { useOptionalAuth } from '../auth/AuthProvider'
import type { Line, Lyrics } from '../editor/types'
import {
  readCaptionSizePreference,
  readContrastPreference,
  readTrackPreference,
  readWavePreference,
  WAVE_MODES,
  writeCaptionSizePreference,
  writeContrastPreference,
  writeTrackPreference,
  writeWavePreference,
  type CaptionSize,
  type TrackChoice,
  type WaveMode,
} from './playerPrefs'
import { applyTrack, attachTrackSync } from './trackSync'
import { parseWaves, type Waves } from './waves'
import { WaveCanvas } from './WaveCanvas'
import './player.css'

// ---- timing ----

interface Timed {
  start_ms: number
  end_ms: number
}

/** Index of the line whose [start_ms, end_ms) contains ms, by binary search over the ordered, non-overlapping lines; -1 if none. */
export function findActiveLine(lines: readonly Timed[], ms: number): number {
  let lo = 0
  let hi = lines.length - 1
  let found = -1
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    if (lines[mid].start_ms <= ms) {
      found = mid
      lo = mid + 1
    } else hi = mid - 1
  }
  return found >= 0 && ms < lines[found].end_ms ? found : -1
}

/** Index of the line's word sung at ms (its timings lie inside the line); -1 between words. */
export function findActiveWord(line: Line, ms: number): number {
  return findActiveLine(line.words, ms)
}

/** Index of the first line starting after ms; -1 if none. */
function nextLineAfter(lines: readonly Line[], ms: number): number {
  let lo = 0
  let hi = lines.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (lines[mid].start_ms <= ms) lo = mid + 1
    else hi = mid
  }
  return lo < lines.length ? lo : -1
}

/** Pauses at least this long (ms) before a line get a countdown bar. */
export const COUNTDOWN_MIN_GAP_MS = 5000

/** When singing of the line starts: its first word, or the line itself when it has none. */
const singStart = (line: Line) => (line.words.length > 0 ? line.words[0].start_ms : line.start_ms)

/**
 * The countdown before a line that follows a long pause: the line index and how much of the
 * pause (from the previous line's end, or the song start) has passed, 0..1; null otherwise.
 * Derived from ms alone, so seeks and pauses need no state.
 */
export function countdownFor(lines: readonly Line[], ms: number): { line: number; progress: number } | null {
  const active = findActiveLine(lines, ms)
  const i = active >= 0 && ms < singStart(lines[active]) ? active : nextLineAfter(lines, ms)
  if (i < 0) return null
  const from = i > 0 ? lines[i - 1].end_ms : 0
  const to = singStart(lines[i])
  if (ms < from || ms >= to || to - from < COUNTDOWN_MIN_GAP_MS) return null
  return { line: i, progress: (ms - from) / (to - from) }
}

/** How much of the word has been sung at ms, 0..1 (1 for a zero-length word). */
export function wordProgress(word: Timed, ms: number): number {
  const length = word.end_ms - word.start_ms
  if (length <= 0) return ms >= word.start_ms ? 1 : 0
  return Math.min(1, Math.max(0, (ms - word.start_ms) / length))
}

const percent = (fraction: number) => `${Math.round(fraction * 10000) / 100}%`

const isNum = (v: unknown) => typeof v === 'number' && Number.isFinite(v)
const isTimed = (v: unknown): v is { text: string; start_ms: number; end_ms: number } => {
  if (!v || typeof v !== 'object') return false
  const o = v as Record<string, unknown>
  return typeof o.text === 'string' && isNum(o.start_ms) && isNum(o.end_ms) && (o.start_ms as number) < (o.end_ms as number)
}

/** Validates a words.json document (structure and ordering the player relies on); null if unusable. */
export function parseWords(data: unknown): Lyrics | null {
  if (!data || typeof data !== 'object') return null
  const doc = data as Record<string, unknown>
  if (!Array.isArray(doc.lines)) return null
  let previousEnd = -Infinity
  for (const line of doc.lines as unknown[]) {
    if (!isTimed(line) || line.start_ms < previousEnd) return null
    previousEnd = line.end_ms
    const words = (line as unknown as Record<string, unknown>).words
    if (!Array.isArray(words)) return null
    let wordEnd = line.start_ms
    for (const w of words as unknown[]) {
      if (!isTimed(w) || w.start_ms < wordEnd || w.end_ms > line.end_ms) return null
      wordEnd = w.end_ms
    }
  }
  return data as Lyrics
}

// ---- player ----

/**
 * Rejection a resolveVideo or loadWords may use when the current source can no
 * longer be refreshed because it was superseded (e.g. a newer package was
 * published). A scheduled refresh that ends this way keeps the current source
 * playing silently. Any other load that ends this way is not shown as a
 * generic (retryable, but hopeless) error: the core reports it through
 * onSuperseded and the owner offers switching to the new source.
 */
export class SourceSupersededError extends Error {
  constructor(message = 'source_superseded') {
    super(message)
    this.name = 'SourceSupersededError'
  }
}

export type KaraokePlayerCoreProps = {
  /** Identity of the media pair; a change starts from a clean slate (position zero, paused). */
  sourceId: string
  /** Resolves a short-lived signed URL of the video; must be memoized per sourceId. */
  resolveVideo: (signal?: AbortSignal) => Promise<SignedUrl>
  /** Loads the (unvalidated) words.json document; must be memoized per sourceId. */
  loadWords: (signal?: AbortSignal) => Promise<unknown>
  /** Called when the current source can no longer be loaded (SourceSupersededError). */
  onSuperseded?: () => void
  /** Resolves a short-lived signed URL of the original track; absent: no track switch. Memoized per sourceId. */
  resolveOriginal?: (signal?: AbortSignal) => Promise<SignedUrl>
  /** Loads the (unvalidated) waves.json document; absent: no wave control. Memoized per sourceId. */
  loadWaves?: (signal?: AbortSignal) => Promise<unknown>
}

const SIZES: readonly (readonly [CaptionSize, string])[] = [
  ['small', 'Мелкий'],
  ['medium', 'Средний'],
  ['large', 'Крупный'],
  ['xlarge', 'Очень крупный'],
]

type LyricsState =
  | { status: 'loading' }
  | { status: 'error' }
  | { status: 'invalid' }
  | { status: 'superseded' }
  | { status: 'ready'; lyrics: Lyrics }

function fullscreenSupported(): boolean {
  return typeof document !== 'undefined' && document.fullscreenEnabled === true && typeof HTMLElement.prototype.requestFullscreen === 'function'
}

/** A media error this close to (or after) the URL expiry triggers one automatic re-resolve. */
const EXPIRY_MARGIN_MS = 5_000

/**
 * Karaoke playback of one video/words pair: one inline <video> plays the
 * video and HTML captions from words.json are overlaid on it.
 * video.currentTime is the only clock: it is read on animation frames while
 * playing and on seek/time/pause events, never advanced by a timer.
 */
export function KaraokePlayerCore({
  sourceId,
  resolveVideo,
  loadWords,
  onSuperseded,
  resolveOriginal,
  loadWaves,
}: KaraokePlayerCoreProps): ReactElement {
  const ids = useId()
  const onSupersededRef = useRef(onSuperseded)
  onSupersededRef.current = onSuperseded
  const auth = useOptionalAuth()
  const expireRef = useRef(auth?.expire)
  expireRef.current = auth?.expire

  const videoRef = useRef<HTMLVideoElement>(null)
  const playerRef = useRef<HTMLDivElement>(null)
  const rafRef = useRef<number | null>(null)
  const resumeRef = useRef<number | null>(null)
  const [lyrics, setLyrics] = useState<LyricsState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [ms, setMs] = useState(0)
  const [size, setSize] = useState<CaptionSize>(readCaptionSizePreference)
  const [contrast, setContrast] = useState(readContrastPreference)
  const [fullscreen, setFullscreen] = useState(false)
  const [fsError, setFsError] = useState(false)
  const [mediaError, setMediaError] = useState(false)
  // What the viewer wants (play or pause), kept apart from the element's
  // paused flag, which is unreliable while a source is swapped or after a
  // fatal error. Drives the play button, automatic resumes and recovery.
  const [playing, setPlaying] = useState(false)
  const wantPlayRef = useRef(false)
  const setWantPlay = useCallback((want: boolean) => {
    wantPlayRef.current = want
    setPlaying(want)
  }, [])
  // True from a source change until the new load starts ('loadstart'): pause
  // events in that window come from the load algorithm, not from the viewer.
  const swappingRef = useRef(false)
  // The current source has loaded metadata (it worked); a fatal error on it
  // is re-resolved once automatically.
  const loadedRef = useRef(false)
  // Set when sourceId changes: the element's (still rendered) src belongs to
  // the previous source and must not be treated as a swap of the same media.
  const freshRef = useRef(true)
  const [canFullscreen] = useState(fullscreenSupported)

  // The video element only ever gets a short-lived signed storage URL. It is
  // re-resolved before it expires (refreshDelay), once after a media error
  // past its expiry, and on "Перезагрузить видео"; position and play/pause
  // state survive the swap.
  const [videoUrl, setVideoUrl] = useState<string | null>(null)
  const [videoLoad, setVideoLoad] = useState(0)
  const expiresRef = useRef<number | null>(null)
  const restoreRef = useRef<number | null>(null)
  const autoRetriedRef = useRef(false)
  // A proactive refresh of a paused video only stores the new URL; it is
  // swapped in when playback resumes (no reload or seek while paused).
  const pendingUrlRef = useRef<string | null>(null)
  const proactiveRef = useRef(false)
  const reloadRef = useRef<(proactive: boolean) => void>(() => {})
  reloadRef.current = (proactive: boolean) => {
    proactiveRef.current = proactive
    setVideoLoad((n) => n + 1)
  }

  // A different source starts from a clean slate: no carried-over position or
  // play intent.
  useEffect(() => {
    resumeRef.current = null
    restoreRef.current = null
    swappingRef.current = false
    loadedRef.current = false
    pendingUrlRef.current = null
    autoRetriedRef.current = false
    expiresRef.current = null
    freshRef.current = true
    setVideoUrl(null)
    setMediaError(false)
    const el = videoRef.current
    if (el) {
      if (!el.paused) el.pause()
      // Unload the previous media so it cannot play (from zero) before the
      // new source's URL arrives.
      if (el.getAttribute('src')) {
        el.removeAttribute('src')
        el.load()
      }
      if (el.currentTime !== 0) el.currentTime = 0
    }
    // After the element calls: their events (pause) sample the old position.
    setWantPlay(false)
    setMs(0)
  }, [sourceId, setWantPlay])

  useEffect(() => {
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    // Whether this load is the scheduled refresh (vs. first load, retry or reload).
    const proactive = proactiveRef.current
    proactiveRef.current = false
    resolveVideo(ctrl.signal).then(
      (signed) => {
        if (ctrl.signal.aborted) return
        setMediaError(false)
        const el = videoRef.current
        const expires = Date.parse(signed.expires_at)
        expiresRef.current = Number.isFinite(expires) ? expires : null
        const hasSource = !freshRef.current && !!el?.getAttribute('src')
        freshRef.current = false
        if (el && hasSource && proactive && el.paused) {
          pendingUrlRef.current = signed.url
        } else {
          pendingUrlRef.current = null
          if (el && hasSource) {
            // Swapping the source of a loaded video: resume where it was
            // (playback resumes only if the viewer still wants it).
            if (resumeRef.current === null) resumeRef.current = el.currentTime
            swappingRef.current = true
            loadedRef.current = false
          }
          // An identical URL (same signing second) would not reload by itself.
          if (el && el.getAttribute('src') === signed.url) el.load()
          else setVideoUrl(signed.url)
        }
        if (expiresRef.current !== null) timer = setTimeout(() => reloadRef.current(true), refreshDelay(expiresRef.current - Date.now()))
      },
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expireRef.current?.()
        if (err instanceof SourceSupersededError) {
          // A scheduled refresh keeps the superseded source playing on its
          // still-valid URL. A failed recovery (retry, reload, error past
          // expiry) cannot succeed: the owner offers the new source instead.
          if (proactive) return
          setWantPlay(false)
          onSupersededRef.current?.()
          return
        }
        setMediaError(true)
      },
    )
    return () => {
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [sourceId, resolveVideo, videoLoad, setWantPlay])

  useEffect(() => {
    const ctrl = new AbortController()
    setLyrics({ status: 'loading' })
    loadWords(ctrl.signal).then(
      (data) => {
        if (ctrl.signal.aborted) return
        const parsed = parseWords(data)
        setLyrics(parsed ? { status: 'ready', lyrics: parsed } : { status: 'invalid' })
      },
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expireRef.current?.()
        if (err instanceof SourceSupersededError) {
          setLyrics({ status: 'superseded' })
          onSupersededRef.current?.()
          return
        }
        setLyrics({ status: 'error' })
      },
    )
    return () => ctrl.abort()
  }, [sourceId, loadWords, attempt])

  // ---- original track and wave (both optional: older packages have neither) ----

  // A hidden <audio> plays the original on the video's clock. Both elements
  // always play; switching only flips `muted`, so it never pauses or seeks
  // the video. The original is heard only once it can play.
  const audioRef = useRef<HTMLAudioElement>(null)
  const [waveMode, setWaveMode] = useState<WaveMode>(readWavePreference)
  const [track, setTrack] = useState<TrackChoice>(readTrackPreference)
  const [waves, setWaves] = useState<Waves | null>(null)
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

  // Preferences are written only on the viewer's change, never on read.
  const changeSize = (next: CaptionSize) => {
    setSize(next)
    writeCaptionSizePreference(next)
  }
  const changeContrast = (high: boolean) => {
    setContrast(high)
    writeContrastPreference(high)
  }
  const changeWave = (mode: WaveMode) => {
    setWaveMode(mode)
    writeWavePreference(mode)
  }
  const changeTrack = (next: TrackChoice) => {
    setTrack(next)
    writeTrackPreference(next)
  }

  useEffect(() => {
    setWaves(null)
    if (!loadWaves) return
    const ctrl = new AbortController()
    loadWaves(ctrl.signal).then(
      (data) => {
        if (!ctrl.signal.aborted) setWaves(parseWaves(data))
      },
      // An unavailable or invalid wave just leaves it out (no control, no error).
      () => {},
    )
    return () => ctrl.abort()
  }, [sourceId, loadWaves])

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
        if (err instanceof ApiError && err.status === 401) expireRef.current?.()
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
  }, [originalUrl, originalFailed])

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
  }, [track, audioReady, originalUrl, originalFailed])

  // While the original exists it follows the video; detaching (also on
  // unmount) pauses it.
  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video || !audio) return
    return attachTrackSync(video, audio)
  }, [originalUrl, originalFailed])

  const sample = useCallback(() => {
    const el = videoRef.current
    if (el) setMs(el.currentTime * 1000)
  }, [])

  // Media events and the animation-frame loop (only while playing).
  useEffect(() => {
    const el = videoRef.current
    if (!el) return
    const stopLoop = () => {
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
      rafRef.current = null
    }
    const tick = () => {
      rafRef.current = null
      if (el.paused) return
      sample()
      rafRef.current = requestAnimationFrame(tick)
    }
    const onPlay = () => {
      setWantPlay(true)
      const pending = pendingUrlRef.current
      if (pending !== null) {
        // Resume on the URL refreshed while paused, at the same position.
        pendingUrlRef.current = null
        resumeRef.current = el.currentTime
        swappingRef.current = true
        loadedRef.current = false
        setVideoUrl(pending)
        return
      }
      if (rafRef.current === null) rafRef.current = requestAnimationFrame(tick)
    }
    const onPause = () => {
      stopLoop()
      sample()
      // Pauses caused by a source swap (before 'loadstart') or by a fatal
      // error are not the viewer's choice and keep the intent.
      if (swappingRef.current || el.error) return
      setWantPlay(false)
    }
    const onEnded = () => {
      stopLoop()
      sample()
      setWantPlay(false)
    }
    const onLoadStart = () => {
      swappingRef.current = false
    }
    const onLoaded = () => {
      const resume = resumeRef.current
      resumeRef.current = null
      swappingRef.current = false
      loadedRef.current = true
      autoRetriedRef.current = false
      if (resume !== null) {
        restoreAttempts = 0
        el.currentTime = resume
        // Some engines (WebKit) drop a seek made this early; it is applied
        // again once the new source can play.
        restoreRef.current = resume
      }
      setMediaError(false)
      sample()
      // Re-check intent and visibility now: a pause or a hidden tab while the
      // new source was loading wins over the earlier automatic resume.
      // (A Play pressed before the first source needs nothing here: per the
      // HTML spec play() on an element without a source leaves it unpaused
      // and the source starts playing once set; e2e "Play pressed before the
      // signed video URL arrives" proves it in Chromium, Firefox and WebKit.)
      if (resume !== null && wantPlayRef.current && !document.hidden) void el.play()?.catch(() => {})
    }
    // Right after a source swap some engines (WebKit) report the restored
    // position and then land the seek elsewhere; re-apply it (at most three
    // times) until a settled event confirms it.
    let restoreAttempts = 0
    const onSettled = (e: Event) => {
      const restore = restoreRef.current
      if (restore === null) return
      if (Math.abs(el.currentTime - restore) <= 0.25) {
        if (e.type === 'seeked' || e.type === 'playing') restoreRef.current = null
        return
      }
      if (++restoreAttempts > 3) {
        restoreRef.current = null
        return
      }
      el.currentTime = restore
      sample()
    }
    const onError = () => {
      if (!el.getAttribute('src')) return
      const expires = expiresRef.current
      stopLoop()
      const expired = expires !== null && Date.now() >= expires - EXPIRY_MARGIN_MS
      if ((expired || loadedRef.current) && !autoRetriedRef.current) {
        // The signed URL expired, was refused (403) or the connection broke on
        // a source that worked: re-resolve it once, keeping the position. The
        // viewer's intent (not the error-paused element) decides resuming.
        autoRetriedRef.current = true
        resumeRef.current = el.currentTime
        pendingUrlRef.current = null
        reloadRef.current(false)
        return
      }
      setWantPlay(false)
      setMediaError(true)
    }
    el.addEventListener('play', onPlay)
    el.addEventListener('pause', onPause)
    el.addEventListener('ended', onEnded)
    el.addEventListener('loadstart', onLoadStart)
    el.addEventListener('seeked', sample)
    el.addEventListener('seeking', sample)
    el.addEventListener('timeupdate', sample)
    el.addEventListener('loadedmetadata', onLoaded)
    for (const type of ['canplay', 'seeked', 'playing']) el.addEventListener(type, onSettled)
    el.addEventListener('error', onError)
    return () => {
      stopLoop()
      el.removeEventListener('play', onPlay)
      el.removeEventListener('pause', onPause)
      el.removeEventListener('ended', onEnded)
      el.removeEventListener('loadstart', onLoadStart)
      el.removeEventListener('seeked', sample)
      el.removeEventListener('seeking', sample)
      el.removeEventListener('timeupdate', sample)
      el.removeEventListener('loadedmetadata', onLoaded)
      for (const type of ['canplay', 'seeked', 'playing']) el.removeEventListener(type, onSettled)
      el.removeEventListener('error', onError)
    }
  }, [sample, setWantPlay])

  // Never keep playing in a background tab (that also cancels a pending
  // automatic resume); pause on unmount.
  useEffect(() => {
    const el = videoRef.current
    const onVisibility = () => {
      if (!document.hidden) return
      setWantPlay(false)
      if (el && !el.paused) el.pause()
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      if (el && !el.paused) el.pause()
    }
  }, [setWantPlay])

  useEffect(() => {
    const onChange = () => setFullscreen(document.fullscreenElement === playerRef.current && playerRef.current !== null)
    document.addEventListener('fullscreenchange', onChange)
    return () => document.removeEventListener('fullscreenchange', onChange)
  }, [])

  const toggleFullscreen = async () => {
    setFsError(false)
    try {
      if (document.fullscreenElement) await document.exitFullscreen()
      else await playerRef.current?.requestFullscreen()
    } catch {
      setFsError(true)
    }
  }

  // Acts on intent: during a swap the element may be paused although the
  // viewer is still "playing", and the button then pauses.
  const togglePlay = () => {
    const el = videoRef.current
    if (!el) return
    if (wantPlayRef.current) {
      setWantPlay(false)
      if (!el.paused) el.pause()
    } else {
      setWantPlay(true)
      void el.play()?.catch(() => {})
    }
  }

  const reloadVideo = () => {
    const el = videoRef.current
    if (el && el.getAttribute('src') && resumeRef.current === null) resumeRef.current = el.currentTime
    setMediaError(false)
    setVideoLoad((n) => n + 1)
  }

  return (
    <div className="karaoke">
      <div
        ref={playerRef}
        className="karaoke-player"
        data-testid="karaoke-player"
        data-contrast={contrast ? 'high' : undefined}
      >
        <div className="karaoke-stage">
          <video ref={videoRef} className="karaoke-video" src={videoUrl ?? undefined} controls playsInline preload="metadata" controlsList="nofullscreen" disablePictureInPicture />
          {originalUrl && !originalFailed && <audio ref={audioRef} src={originalUrl} preload="auto" muted data-testid="karaoke-original" />}
          {waves && <WaveCanvas waves={waves} track={track} ms={ms} mode={waveMode} video={videoRef.current} />}
          {lyrics.status === 'ready' && <Captions lyrics={lyrics.lyrics} ms={ms} size={size} />}
        </div>
      </div>

      <div className="karaoke-controls" role="group" aria-label="Управление плеером">
        <button type="button" onClick={togglePlay}>
          {playing ? 'Пауза' : 'Воспроизвести'}
        </button>
        <div className="field">
          <label htmlFor={`${ids}-size`}>Размер субтитров</label>
          <select id={`${ids}-size`} value={size} onChange={(e) => changeSize(e.target.value as CaptionSize)}>
            {SIZES.map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </div>
        <label className="karaoke-check">
          <input type="checkbox" checked={contrast} onChange={(e) => changeContrast(e.target.checked)} />
          Высокий контраст
        </label>
        {waves && (
          <div className="field">
            <label htmlFor={`${ids}-wave`}>Волна</label>
            <select id={`${ids}-wave`} value={waveMode} onChange={(e) => changeWave(e.target.value as WaveMode)}>
              {WAVE_MODES.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
          </div>
        )}
        {resolveOriginal && !originalFailed && (
          <div className="karaoke-track" role="radiogroup" aria-label="Звук">
            {(['accompaniment', 'original'] as const).map((value) => (
              <label key={value} className="karaoke-check">
                <input type="radio" name={`${ids}-track`} value={value} checked={track === value} onChange={() => changeTrack(value)} />
                {value === 'accompaniment' ? 'Минусовка' : 'Оригинал'}
              </label>
            ))}
            {track === 'original' && !audioReady && (
              <span className="muted" role="status">
                Загрузка оригинала…
              </span>
            )}
          </div>
        )}
        <button type="button" onClick={() => void toggleFullscreen()} disabled={!canFullscreen} aria-pressed={fullscreen}>
          {fullscreen ? 'Выйти из полноэкранного режима' : 'Во весь экран'}
        </button>
      </div>
      {!canFullscreen && (
        <p className="muted">
          Полноэкранный режим недоступен в этом браузере. Поверните устройство горизонтально — плеер займёт всю ширину экрана.
        </p>
      )}
      {fsError && <p className="field-error">Не удалось включить полноэкранный режим.</p>}
      {resolveOriginal && originalFailed && (
        <p className="muted" role="status">
          Оригинальный трек недоступен — играет минусовка.
        </p>
      )}

      {lyrics.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка субтитров…
        </p>
      )}
      {lyrics.status === 'invalid' && (
        <p className="field-error" role="alert">
          Файл субтитров повреждён — видео можно смотреть без подсветки текста.
        </p>
      )}
      {lyrics.status === 'superseded' && <p className="muted">Субтитры этой версии больше недоступны.</p>}
      {lyrics.status === 'error' && (
        <div className="field-error" role="alert">
          Не удалось загрузить субтитры.{' '}
          <button type="button" onClick={() => setAttempt((n) => n + 1)}>
            Загрузить субтитры снова
          </button>
        </div>
      )}
      {mediaError && (
        <div className="field-error" role="alert">
          Не удалось загрузить видео — ссылка могла истечь.{' '}
          <button type="button" onClick={reloadVideo}>
            Перезагрузить видео
          </button>
        </div>
      )}
    </div>
  )
}

function Captions({ lyrics, ms, size }: { lyrics: Lyrics; ms: number; size: CaptionSize }) {
  const lines = lyrics.lines
  const active = findActiveLine(lines, ms)
  const current = active >= 0 ? active : nextLineAfter(lines, ms)
  const shown = current >= 0 ? [current, current + 1].filter((i) => i < lines.length) : []
  const countdown = countdownFor(lines, ms)
  return (
    <div className="karaoke-captions" role="region" aria-label="Субтитры" data-size={size}>
      {shown.map((i) => {
        const line = lines[i]
        const isActive = i === active
        const word = isActive ? findActiveWord(line, ms) : -1
        return (
          <Fragment key={line.id}>
            {countdown?.line === i && (
              <div
                className="karaoke-countdown"
                data-countdown=""
                aria-hidden="true"
                style={{ '--countdown-progress': percent(countdown.progress) } as CSSProperties}
              >
                <span className="karaoke-countdown-fill" />
              </div>
            )}
            <p className="karaoke-line" data-line="" data-state={isActive ? 'active' : i === current ? 'next' : 'upcoming'}>
              {line.words.length === 0
                ? line.text
                : line.words.map((w, j) => {
                    const state = !isActive ? 'upcoming' : j === word ? 'active' : w.end_ms <= ms ? 'sung' : 'upcoming'
                    return (
                      <Fragment key={j}>
                        {j > 0 && ' '}
                        <span
                          className="karaoke-word"
                          data-word=""
                          data-state={state}
                          style={state === 'active' ? ({ '--word-progress': percent(wordProgress(w, ms)) } as CSSProperties) : undefined}
                        >
                          {w.text}
                        </span>
                      </Fragment>
                    )
                  })}
            </p>
          </Fragment>
        )
      })}
    </div>
  )
}
