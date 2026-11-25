from pathlib import Path

import pytest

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
    cmd = video.source_video_command(Path("src.mkv"), Path("acc.wav"), Path("out.mp4"), copy=True, duration_ms=5000)
    joined = " ".join(cmd)
    assert cmd[0] == "ffmpeg" and "-nostdin" in cmd
    maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
    assert maps == ["0:v:0", "1:a:0"]
    assert "0:a" not in joined and "-an" not in cmd
    assert cmd[cmd.index("-c:v") + 1] == "copy"
    assert cmd[cmd.index("-c:a") + 1] == "aac" and cmd[cmd.index("-b:a") + 1] == "192k"
    assert "-shortest" in cmd and cmd[cmd.index("-movflags") + 1] == "+faststart"
    assert cmd[cmd.index("-t") + 1] == "5.000"


def test_transcode_scales_to_1080p_yuv420p_x264():
    cmd = video.source_video_command(Path("src.mkv"), Path("acc.wav"), Path("out.mp4"), copy=False, duration_ms=5000)
    assert cmd[cmd.index("-c:v") + 1] == "libx264"
    vf = cmd[cmd.index("-vf") + 1]
    assert "min(1920,iw)" in vf and "min(1080,ih)" in vf and "format=yuv420p" in vf
    assert cmd[cmd.index("-pix_fmt") + 1] == "yuv420p"
    maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
    assert maps == ["0:v:0", "1:a:0"]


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


def test_cover_generated_from_theme():
    cmd = video.cover_command(Path("cover.jpg"), dict(VIS, background="#000000", foreground="#ff0000"))
    joined = " ".join(cmd)
    assert "color=c=0x000000" in joined and "0xff0000" in joined
    assert cmd[-1] == "cover.jpg" and "-frames:v" in cmd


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
