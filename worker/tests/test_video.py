import json
import shutil
import struct
import subprocess
from pathlib import Path

import pytest

from karaoke_worker.adapters import ffmpeg

from karaoke_worker.adapters import video
from karaoke_worker.adapters.base import StageError

VIS = {"schema_version": 1, "theme": "dark", "background": "#101828", "foreground": "#F4F4F5", "show_wave": True}


def vstream(**over):
    s = {"codec_type": "video", "codec_name": "h264", "pix_fmt": "yuv420p", "width": 1280, "height": 720,
         "avg_frame_rate": "30/1", "disposition": {"attached_pic": 0}}
    s.update(over)
    return s


def probe_body(*streams):
    return {"streams": list(streams), "format": {}}


@pytest.mark.parametrize("stream,copy", [
    (vstream(), True),
    (vstream(width=1920, height=1080), True),
    (vstream(codec_name="hevc"), False),
    (vstream(width=3840, height=2160), False),
    (vstream(pix_fmt="yuv422p"), False),
    (vstream(codec_name="vp9"), False),
])
def test_copy_only_compatible_h264(stream, copy):
    assert video.can_copy(stream) is copy


def test_video_stream_ignores_cover_art():
    cover = vstream(codec_name="mjpeg", disposition={"attached_pic": 1})
    assert video.video_stream(probe_body({"codec_type": "audio"}, cover)) is None
    assert video.video_stream(probe_body(cover, vstream()))["codec_name"] == "h264"


def test_remux_maps_only_original_video_and_new_audio():
    cmd = video.source_video_command(Path("src.mkv"), Path("acc.wav"), Path("out.mp4"), copy=True, duration_ms=5000, stream_index=0)
    joined = " ".join(cmd)
    assert cmd[0] == "ffmpeg" and "-nostdin" in cmd
    maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
    assert maps == ["0:0", "1:a:0"]
    assert "0:a" not in joined and "-an" not in cmd
    assert cmd[cmd.index("-c:v") + 1] == "copy"
    assert cmd[cmd.index("-c:a") + 1] == "aac" and cmd[cmd.index("-b:a") + 1] == "192k"
    assert "-shortest" in cmd and cmd[cmd.index("-movflags") + 1] == "+faststart"
    assert cmd[cmd.index("-t") + 1] == "5.000"


def test_transcode_scales_to_1080p_yuv420p_x264():
    cmd = video.source_video_command(Path("src.mkv"), Path("acc.wav"), Path("out.mp4"), copy=False, duration_ms=5000, stream_index=0)
    assert cmd[cmd.index("-c:v") + 1] == "libx264"
    vf = cmd[cmd.index("-vf") + 1]
    assert "min(1920,iw)" in vf and "min(1080,ih)" in vf and "format=yuv420p" in vf
    assert cmd[cmd.index("-pix_fmt") + 1] == "yuv420p"
    maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
    assert maps == ["0:0", "1:a:0"]


def test_source_command_maps_the_selected_absolute_stream_index():
    """Cover art first: the picture is the stream video_stream() chose, not ``0:v:0``."""
    body = probe_body(vstream(index=0, codec_name="mjpeg", disposition={"attached_pic": 1}),
                      {"index": 1, "codec_type": "audio"}, vstream(index=2))
    chosen = video.video_stream(body)
    for copy in (True, False):
        cmd = video.source_video_command(Path("s.mp4"), Path("a.wav"), Path("o.mp4"), copy=copy, duration_ms=1000,
                                         stream_index=video.stream_index(chosen))
        assert [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"] == ["0:2", "1:a:0"]


@pytest.mark.parametrize("bad", [None, -1, "2", 1.5, True])
def test_stream_index_must_be_a_probed_non_negative_integer(bad):
    with pytest.raises(StageError) as info:
        video.stream_index(vstream(index=bad))
    assert info.value.code == "invalid_probe"


def test_visualizer_command_uses_theme_wave_and_cover():
    cmd = video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), VIS, duration_ms=5000)
    joined = " ".join(cmd)
    assert "color=c=0x101828:s=1280x720:r=30" in joined
    graph = cmd[cmd.index("-filter_complex") + 1]
    assert "showwaves" in graph and "colors=0xF4F4F5" in graph and "rate=30" in graph and "overlay" in graph
    maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
    assert maps == ["[v]", "2:a:0"]
    assert cmd[cmd.index("-c:v") + 1] == "libx264" and cmd[cmd.index("-pix_fmt") + 1] == "yuv420p"
    assert cmd[cmd.index("-r") + 1] == "30" and cmd[cmd.index("-c:a") + 1] == "aac"


def test_visualizer_without_wave_has_no_showwaves():
    cmd = video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), dict(VIS, show_wave=False), duration_ms=5000)
    assert "showwaves" not in cmd[cmd.index("-filter_complex") + 1]


def test_visualizer_with_background_loops_the_frame_as_input_0():
    plain = video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), VIS, duration_ms=5000)
    cmd = video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), VIS, duration_ms=5000,
                                   background=Path("frame.png"))
    joined = " ".join(cmd)
    assert "color=c=" not in joined and "lavfi" not in cmd
    inputs = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-i"]
    assert inputs == ["frame.png", "cover.jpg", "acc.wav"]
    first = cmd.index("-i")
    assert cmd[first - 6:first] == ["-loop", "1", "-framerate", "30", "-t", "5.000"]
    graph = cmd[cmd.index("-filter_complex") + 1]
    assert graph == plain[plain.index("-filter_complex") + 1]
    assert video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), VIS, duration_ms=5000,
                                    background=None) == plain


def final_probe(video_ms=5000, audio_ms=5000, extra=()):
    return probe_body(dict(vstream(), duration=f"{video_ms / 1000:.6f}"),
                      {"codec_type": "audio", "codec_name": "aac", "duration": f"{audio_ms / 1000:.6f}"}, *extra)


def test_frame_tolerance():
    assert video.frame_ms(30) == 33 and video.frame_ms(25) == 40 and video.frame_ms(60) == 17


def test_final_video_within_one_frame_passes():
    video.check_final_video(final_probe(5033, 4967), 5000)


@pytest.mark.parametrize("v,a", [(5034, 5000), (5000, 4966), (4000, 4000)])
def test_final_video_drift_over_one_frame_fails(v, a):
    with pytest.raises(StageError) as err:
        video.check_final_video(final_probe(v, a), 5000)
    assert err.value.code == "duration_drift" and not err.value.retryable


def test_final_video_rejects_a_second_audio_stream():
    extra = ({"codec_type": "audio", "codec_name": "mp3", "duration": "5.0"},)
    with pytest.raises(StageError) as err:
        video.check_final_video(final_probe(extra=extra), 5000)
    assert err.value.code == "invalid_output"


@pytest.mark.parametrize("over", [{"codec_name": "hevc"}, {"pix_fmt": "yuv444p"}, {"width": 3840, "height": 2160}])
def test_final_video_must_be_compatible_h264(over):
    body = final_probe()
    body["streams"][0].update(over)
    with pytest.raises(StageError):
        video.check_final_video(body, 5000)


def test_audio_duration_check():
    body = probe_body({"codec_type": "audio", "codec_name": "flac", "duration": "5.020"})
    video.check_audio(body, 5000, "flac")
    with pytest.raises(StageError):
        video.check_audio(probe_body({"codec_type": "audio", "codec_name": "flac", "duration": "5.2"}), 5000, "flac")
    with pytest.raises(StageError):
        video.check_audio(body, 5000, "aac")
    with pytest.raises(StageError):
        video.check_audio(probe_body(vstream(), {"codec_type": "audio", "codec_name": "flac", "duration": "5"}), 5000, "flac")


# ---- real FFmpeg: a source whose first video stream is cover art ----

needs_ffmpeg = pytest.mark.skipif(shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None, reason="FFmpeg not installed")


def _run(*args):
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-y", *args], check=True, timeout=120)


def _pixel(path: Path) -> tuple[int, int, int]:
    """The centre pixel (RGB) of the first frame of the only video stream."""
    raw = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-i", str(path), "-map", "0:v:0", "-frames:v", "1",
                          "-vf", "crop=2:2,scale=1:1", "-f", "rawvideo", "-pix_fmt", "rgb24", "-"],
                         check=True, capture_output=True, timeout=60).stdout
    return raw[0], raw[1], raw[2]


def _boxes(buf: bytes, start: int, end: int):
    i = start
    while i < end:
        size, kind = struct.unpack(">I4s", buf[i:i + 8])
        assert size >= 8, "the fixture uses 32-bit box sizes"
        yield i, size, kind
        i += size


def _udta_first(buf: bytes) -> bytes:
    out = bytearray(buf)
    for off, size, kind in _boxes(buf, 0, len(buf)):
        if kind == b"moov":
            kids = list(_boxes(buf, off + 8, off + size))
            assert any(k == b"udta" for _, _, k in kids)
            ordered = sorted(kids, key=lambda k: k[2] != b"udta")  # same size: chunk offsets stay valid
            out[off + 8:off + size] = b"".join(buf[o:o + n] for o, n, _ in ordered)
    return bytes(out)


@pytest.fixture
def cover_first_source(tmp_path):
    cover = tmp_path / "cover.png"
    _run("-f", "lavfi", "-i", "color=c=0x0000FF:s=48x48:d=1", "-frames:v", "1", str(cover))
    picture = tmp_path / "picture.mp4"
    _run("-f", "lavfi", "-i", "color=c=0xFF0000:s=160x96:r=30:d=2", "-f", "lavfi", "-i", "sine=frequency=330:duration=2",
         "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", str(picture))
    tagged = tmp_path / "tagged.mp4"
    _run("-i", str(picture), "-i", str(cover), "-map", "0:v", "-map", "0:a", "-map", "1:v", "-c", "copy",
         "-disposition:v:1", "attached_pic", str(tagged))
    # FFmpeg writes the cover art (moov/udta/.../covr) after the tracks; the box
    # order inside moov is free, and FFmpeg's demuxer numbers streams in the
    # order it meets them, so moving udta first makes the cover stream 0.
    source = tmp_path / "source.mp4"
    source.write_bytes(_udta_first(tagged.read_bytes()))
    body = ffmpeg.probe(source, timeout=60, cancel_event=None)
    kinds = [(s["index"], s["codec_type"], bool(s.get("disposition", {}).get("attached_pic"))) for s in body["streams"]]
    assert kinds[0] == (0, "video", True), kinds  # the fixture really starts with cover art
    old_map = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-i", str(source), "-map", "0:v:0", "-frames:v", "1",
                              "-f", "rawvideo", "-pix_fmt", "rgb24", "-"], check=True, capture_output=True, timeout=60).stdout
    assert old_map[2] > 200 and old_map[0] < 60  # ``-map 0:v:0`` would pick the blue cover
    accompaniment = tmp_path / "acc.wav"
    _run("-f", "lavfi", "-i", "sine=frequency=550:duration=2:sample_rate=44100", "-ac", "2", str(accompaniment))
    return source, body, accompaniment


@needs_ffmpeg
@pytest.mark.parametrize("copy", [True, False])
def test_real_final_video_uses_the_real_stream_not_the_cover_art(tmp_path, cover_first_source, copy):
    source, body, accompaniment = cover_first_source
    chosen = video.video_stream(body)
    assert chosen is not None and chosen["codec_name"] == "h264"
    out = tmp_path / f"final-{copy}.mp4"
    cmd = video.source_video_command(source, accompaniment, out, copy=copy, duration_ms=2000,
                                     stream_index=video.stream_index(chosen))
    subprocess.run(cmd, check=True, capture_output=True, timeout=120)
    final = ffmpeg.probe(out, timeout=60, cancel_event=None)
    video.check_final_video(final, 2000)
    v = next(s for s in final["streams"] if s["codec_type"] == "video")
    assert (v["width"], v["height"]) == (160, 96)  # the real picture, not the 48x48 cover
    r, g, b = _pixel(out)
    assert r > 200 and g < 60 and b < 60, (r, g, b)  # red frames, not the blue cover
    probe = json.loads(subprocess.run(["ffprobe", "-v", "error", "-show_streams", "-of", "json", str(out)],
                                      check=True, capture_output=True, timeout=60).stdout)
    assert [s["codec_type"] for s in probe["streams"]] == ["video", "audio"]
