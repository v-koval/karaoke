"""FFmpeg video composition for karaoke packages.

Every command maps exactly two streams: the picture and the newly synthesized
accompaniment (``1:a:0`` / ``2:a:0``). The source's own audio is never mapped,
so no published medium can contain it. A source picture is mapped by the
absolute FFprobe index of the stream :func:`video_stream` selected (``0:N``),
never by ``0:v:0``, which would be cover art when that comes first.

* Video sources: a compatible H.264 stream (``yuv420p``, at most 1920x1080) is
  copied; anything else is re-encoded with libx264 (scaled down to fit
  1920x1080, even dimensions, ``yuv420p``).
* Audio sources: a 1280x720, 30 fps visualizer: the theme background colour,
  the cover centred near the top and, when ``show_wave`` is set, an FFmpeg
  ``showwaves`` line in the theme foreground colour.

All outputs use AAC 192 kbit/s, ``-shortest``, an explicit ``-t`` of the
production duration and ``+faststart``. :func:`check_final_video` then
requires exactly one H.264 video and one AAC audio stream whose durations
differ from the production duration by at most one video frame
(``round(1000 / fps)`` ms).
"""

from __future__ import annotations

import math
import re
from pathlib import Path
from typing import Any, Mapping

from .base import StageError, run_bounded

FPS = 30
WIDTH, HEIGHT = 1280, 720
MAX_WIDTH, MAX_HEIGHT = 1920, 1080
COVER_SIZE = 720
AUDIO_ARGS = ["-c:a", "aac", "-b:a", "192k", "-ar", "44100", "-ac", "2"]
_COLOR = re.compile(r"^#[0-9A-Fa-f]{6}$")


_FFMPEG_VERSION = re.compile(rb"ffmpeg version (\S+)")


def ffmpeg_version(timeout: float = 30.0) -> str | None:
    """The installed FFmpeg version string, or None when it cannot be run."""
    try:
        done = run_bounded(["ffmpeg", "-version"], timeout, None)
    except StageError:
        return None
    match = _FFMPEG_VERSION.search(done.stdout)
    return match.group(1).decode("ascii", "replace") if match else None


def frame_ms(fps: float) -> int:
    return int(math.floor(1000 / fps + 0.5))


def _hex(color: str) -> str:
    if not isinstance(color, str) or not _COLOR.match(color):
        raise StageError("invalid_input", "visualizer colours must be #RRGGBB", False)
    return "0x" + color[1:]


def _seconds(ms: int) -> str:
    return f"{ms / 1000:.3f}"


def video_stream(body: Mapping[str, Any]) -> dict | None:
    """The first real video stream (cover art / attached pictures excluded)."""
    for s in body.get("streams", []):
        disposition = s.get("disposition") if isinstance(s.get("disposition"), dict) else {}
        if s.get("codec_type") == "video" and not disposition.get("attached_pic"):
            return s
    return None


def stream_index(stream: Mapping[str, Any]) -> int:
    """The absolute FFprobe ``index`` of a probed stream."""
    index = stream.get("index")
    if isinstance(index, bool) or not isinstance(index, int) or index < 0:
        raise StageError("invalid_probe", "FFprobe did not report the video stream index", False)
    return index


def _int(v: Any) -> int:
    try:
        return int(v)
    except (TypeError, ValueError):
        return 0


def can_copy(stream: Mapping[str, Any]) -> bool:
    return (stream.get("codec_name") == "h264" and stream.get("pix_fmt") == "yuv420p"
            and 0 < _int(stream.get("width")) <= MAX_WIDTH and 0 < _int(stream.get("height")) <= MAX_HEIGHT)


def _output_args(out: Path, duration_ms: int) -> list[str]:
    return [*AUDIO_ARGS, "-shortest", "-t", _seconds(duration_ms), "-movflags", "+faststart",
            "-map_metadata", "-1", "-map_chapters", "-1", "-dn", "-sn", str(out)]


def source_video_command(source: Path, audio: Path, out: Path, *, copy: bool, duration_ms: int,
                         stream_index: int) -> list[str]:
    """The selected source picture (absolute stream ``stream_index``) plus the
    synthesized accompaniment; the source audio is never mapped."""
    cmd = ["ffmpeg", "-nostdin", "-y", "-i", str(source), "-i", str(audio), "-map", f"0:{int(stream_index)}", "-map", "1:a:0"]
    if copy:
        cmd += ["-c:v", "copy"]
    else:
        cmd += ["-vf", f"scale=w='min({MAX_WIDTH},iw)':h='min({MAX_HEIGHT},ih)':force_original_aspect_ratio=decrease,"
                       "scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p",
                "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p"]
    return cmd + _output_args(out, duration_ms)


def visualizer_command(audio: Path, cover: Path, out: Path, visualizer: Mapping[str, Any], *, duration_ms: int) -> list[str]:
    background, foreground = _hex(visualizer["background"]), _hex(visualizer["foreground"])
    seconds = _seconds(duration_ms)
    graph = f"[1:v]scale={COVER_SIZE // 2}:{COVER_SIZE // 2}:force_original_aspect_ratio=decrease[c];[0:v][c]overlay=(W-w)/2:60[bg]"
    if visualizer.get("show_wave"):
        graph += (f";[2:a]showwaves=s={WIDTH}x200:mode=cline:rate={FPS}:colors={foreground}[w]"
                  ";[bg][w]overlay=0:H-h-60:format=auto,format=yuv420p[v]")
    else:
        graph += ";[bg]format=yuv420p[v]"
    return ["ffmpeg", "-nostdin", "-y",
            "-f", "lavfi", "-i", f"color=c={background}:s={WIDTH}x{HEIGHT}:r={FPS}:d={seconds}",
            "-loop", "1", "-framerate", str(FPS), "-t", seconds, "-i", str(cover),
            "-i", str(audio),
            "-filter_complex", graph, "-map", "[v]", "-map", "2:a:0",
            "-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-r", str(FPS),
            *_output_args(out, duration_ms)]


def cover_command(out: Path, visualizer: Mapping[str, Any]) -> list[str]:
    """A plain theme cover: background colour with a foreground frame and centre block."""
    background, foreground = _hex(visualizer["background"]), _hex(visualizer["foreground"])
    s = COVER_SIZE
    vf = (f"drawbox=x={s // 6}:y={s // 6}:w={s * 2 // 3}:h={s * 2 // 3}:color={foreground}:t=24,"
          f"drawbox=x={s * 3 // 8}:y={s * 3 // 8}:w={s // 4}:h={s // 4}:color={foreground}:t=fill,format=yuvj420p")
    return ["ffmpeg", "-nostdin", "-y", "-f", "lavfi", "-i", f"color=c={background}:s={s}x{s}:d=1", "-vf", vf,
            "-frames:v", "1", "-q:v", "2", str(out)]


def cover_from_image_command(image: Path, out: Path, visualizer: Mapping[str, Any]) -> list[str]:
    """An authorized cover image letterboxed into a square JPEG on the theme background."""
    s = COVER_SIZE
    vf = (f"scale={s}:{s}:force_original_aspect_ratio=decrease,pad={s}:{s}:(ow-iw)/2:(oh-ih)/2:color="
          f"{_hex(visualizer['background'])},format=yuvj420p")
    return ["ffmpeg", "-nostdin", "-y", "-i", str(image), "-vf", vf, "-frames:v", "1", "-q:v", "2", str(out)]


def _fps(stream: Mapping[str, Any]) -> float:
    for field in ("avg_frame_rate", "r_frame_rate"):
        raw = stream.get(field)
        if isinstance(raw, str) and "/" in raw:
            num, _, den = raw.partition("/")
            try:
                value = float(num) / float(den)
            except (ValueError, ZeroDivisionError):
                continue
            if value > 0 and math.isfinite(value):
                return value
    return float(FPS)


def _duration_ms(stream: Mapping[str, Any], what: str) -> int:
    try:
        seconds = float(stream.get("duration"))
    except (TypeError, ValueError):
        raise StageError("invalid_output", f"The {what} stream has no duration", False) from None
    if not math.isfinite(seconds):
        raise StageError("invalid_output", f"The {what} stream has no duration", False)
    return int(round(seconds * 1000))


def _drift(actual: int, expected: int, tolerance: int, what: str) -> None:
    if abs(actual - expected) > tolerance:
        raise StageError("duration_drift", f"The {what} lasts {actual} ms; expected {expected} ms within {tolerance} ms", False)


def check_final_video(body: Mapping[str, Any], duration_ms: int) -> None:
    streams = body.get("streams", [])
    videos = [s for s in streams if s.get("codec_type") == "video"]
    audios = [s for s in streams if s.get("codec_type") == "audio"]
    if len(videos) != 1 or len(audios) != 1 or len(streams) != 2:
        raise StageError("invalid_output", "final.mp4 must hold exactly one video and one audio stream", False)
    v, a = videos[0], audios[0]
    if not can_copy(v):
        raise StageError("invalid_output", "final.mp4 video must be H.264 yuv420p within 1920x1080", False)
    if a.get("codec_name") != "aac":
        raise StageError("invalid_output", "final.mp4 audio must be AAC", False)
    tolerance = frame_ms(_fps(v))
    _drift(_duration_ms(v, "video"), duration_ms, tolerance, "video stream")
    _drift(_duration_ms(a, "audio"), duration_ms, tolerance, "video's audio stream")


def check_audio(body: Mapping[str, Any], duration_ms: int, codec: str) -> None:
    streams = body.get("streams", [])
    if len(streams) != 1 or streams[0].get("codec_type") != "audio" or streams[0].get("codec_name") != codec:
        raise StageError("invalid_output", f"The accompaniment must be a single {codec} audio stream", False)
    _drift(_duration_ms(streams[0], "audio"), duration_ms, frame_ms(FPS), f"{codec} accompaniment")
