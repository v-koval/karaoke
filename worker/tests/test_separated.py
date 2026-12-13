import copy
import hashlib
import shutil
import subprocess
import threading
import wave
from pathlib import Path
from types import SimpleNamespace

import numpy as np
import pytest

from karaoke_worker import separated
from karaoke_worker.adapters import ffmpeg
from karaoke_worker.adapters.base import StageError
from karaoke_worker.api_client import Job
from karaoke_worker.main import JobContext
from karaoke_worker.package import frames_for
from karaoke_worker.render import _Render
from karaoke_worker.separated import (
    LIMITER_CEILING,
    MIX_VERSION,
    STEM_NAMES,
    SeparatedSpec,
    StemDescriptor,
    accompaniment_mode,
    mix_no_vocals,
    parse_separated_input,
)

PRODUCTION_ID = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
INPUT_HASH = "12" * 32
SOURCE_SHA256 = "ab" * 32


def valid_separated_input():
    stems = {}
    for i, name in enumerate(("other", "drums", "bass")):
        stems[name] = {
            "kind": f"stem_{name}",
            "storage_key": f"productions/{PRODUCTION_ID}/working/separate/{INPUT_HASH}/{name}.wav",
            "mime": "audio/wav",
            "size_bytes": 100 + i,
            "sha256": hashlib.sha256(name.encode()).hexdigest(),
        }
    return {
        "revision_id": "8b2c7048-23ef-45aa-9767-efabf17fbf55",
        "accompaniment_mode": "demucs_no_vocals",
        "source_sha256": SOURCE_SHA256,
        "demucs_model": "htdemucs",
        "mix_version": MIX_VERSION,
        "stems": stems,
    }


def assert_invalid_input(job_input):
    with pytest.raises(StageError) as error:
        parse_separated_input(job_input, production_id=PRODUCTION_ID)
    assert (error.value.code, error.value.retryable) == ("invalid_input", False)


def test_accompaniment_mode_defaults_to_synth_and_rejects_unknown_values():
    assert accompaniment_mode({}) == "synth"
    assert accompaniment_mode({"accompaniment_mode": "synth"}) == "synth"
    assert accompaniment_mode({"accompaniment_mode": "demucs_no_vocals"}) == "demucs_no_vocals"
    for mode in (None, "", "DEMUCS_NO_VOCALS", "other", 1, False):
        with pytest.raises(StageError) as error:
            accompaniment_mode({"accompaniment_mode": mode})
        assert (error.value.code, error.value.retryable) == ("invalid_input", False)


def test_parser_returns_canonical_stem_order_and_immutable_descriptors():
    job_input = valid_separated_input()
    spec = parse_separated_input(job_input, production_id=PRODUCTION_ID)
    assert isinstance(spec, SeparatedSpec)
    assert spec.source_sha256 == SOURCE_SHA256
    assert spec.demucs_model == "htdemucs"
    assert spec.mix_version == MIX_VERSION
    assert tuple(stem.name for stem in spec.stems) == STEM_NAMES
    for stem in spec.stems:
        assert isinstance(stem, StemDescriptor)
        assert stem.storage_key == f"productions/{PRODUCTION_ID}/working/separate/{INPUT_HASH}/{stem.name}.wav"
        assert stem.sha256 == hashlib.sha256(stem.name.encode()).hexdigest()
        assert stem.size_bytes > 0


@pytest.mark.parametrize("mode", [None, "synth", "other"])
def test_parser_requires_separated_mode(mode):
    job_input = valid_separated_input()
    if mode is None:
        job_input.pop("accompaniment_mode")
    else:
        job_input["accompaniment_mode"] = mode
    assert_invalid_input(job_input)


@pytest.mark.parametrize("soundfont", [None, {}, {"storage_key": "soundfonts/arbitrary"}])
def test_parser_rejects_any_soundfont_snapshot(soundfont):
    job_input = valid_separated_input()
    job_input["soundfont"] = soundfont
    assert_invalid_input(job_input)


@pytest.mark.parametrize("field", ["vocals", "Vocals", "VOCALS"])
def test_parser_rejects_top_level_vocals_descriptors(field):
    job_input = valid_separated_input()
    job_input[field] = copy.deepcopy(job_input["stems"]["drums"])
    assert_invalid_input(job_input)


@pytest.mark.parametrize("value", [None, "", "A" * 64, "a" * 63, "g" * 64, 1, True])
def test_parser_rejects_invalid_source_sha256(value):
    job_input = valid_separated_input()
    job_input["source_sha256"] = value
    assert_invalid_input(job_input)


def test_parser_binds_a_present_package_source_and_allows_preview_without_one():
    package_input = valid_separated_input()
    package_input["source"] = {"sha256": SOURCE_SHA256, "key": "sources/arbitrary"}
    assert parse_separated_input(package_input, production_id=PRODUCTION_ID).source_sha256 == SOURCE_SHA256

    preview_input = valid_separated_input()
    assert "source" not in preview_input
    assert parse_separated_input(preview_input, production_id=PRODUCTION_ID).source_sha256 == SOURCE_SHA256


def test_parser_rejects_a_mismatched_package_source_identity():
    job_input = valid_separated_input()
    job_input["source"] = {"sha256": "cd" * 32}
    assert_invalid_input(job_input)


@pytest.mark.parametrize(
    "source",
    [
        None,
        [],
        "source",
        {},
        {"sha256": None},
        {"sha256": SOURCE_SHA256.upper()},
        {"sha256": "a" * 63},
    ],
)
def test_parser_rejects_malformed_package_source_identity(source):
    job_input = valid_separated_input()
    job_input["source"] = source
    assert_invalid_input(job_input)


@pytest.mark.parametrize("value", [None, "", 1, False, ["htdemucs"]])
def test_parser_rejects_empty_or_nontext_demucs_model(value):
    job_input = valid_separated_input()
    job_input["demucs_model"] = value
    assert_invalid_input(job_input)


@pytest.mark.parametrize("value", [None, "", "other-mix", MIX_VERSION.upper(), 1])
def test_parser_requires_exact_mix_version(value):
    job_input = valid_separated_input()
    job_input["mix_version"] = value
    assert_invalid_input(job_input)


@pytest.mark.parametrize("value", [None, [], ["drums", "drums", "bass", "other"], {}, {"drums": {}}])
def test_parser_rejects_nonmapping_missing_or_duplicate_stem_collections(value):
    job_input = valid_separated_input()
    job_input["stems"] = value
    assert_invalid_input(job_input)


@pytest.mark.parametrize("name", ["vocals", "melody", "source", "Drums"])
def test_parser_rejects_vocals_and_extra_stems(name):
    job_input = valid_separated_input()
    job_input["stems"][name] = copy.deepcopy(job_input["stems"]["drums"])
    assert_invalid_input(job_input)


@pytest.mark.parametrize("name", STEM_NAMES)
def test_parser_rejects_missing_stems(name):
    job_input = valid_separated_input()
    job_input["stems"].pop(name)
    assert_invalid_input(job_input)


@pytest.mark.parametrize("value", [None, [], "descriptor", 1])
def test_parser_rejects_nonmapping_descriptors(value):
    job_input = valid_separated_input()
    job_input["stems"]["drums"] = value
    assert_invalid_input(job_input)


@pytest.mark.parametrize("field", ["kind", "storage_key", "mime", "size_bytes", "sha256", "extra"])
def test_parser_requires_exact_descriptor_fields(field):
    job_input = valid_separated_input()
    descriptor = job_input["stems"]["drums"]
    if field == "extra":
        descriptor["browser_storage_key"] = "arbitrary"
    else:
        descriptor.pop(field)
    assert_invalid_input(job_input)


@pytest.mark.parametrize(
    "field,value",
    [
        ("kind", "stem_vocals"),
        ("kind", "stem_bass"),
        ("mime", "audio/mpeg"),
        ("mime", "audio/wav "),
        ("sha256", "A" * 64),
        ("sha256", "a" * 63),
        ("sha256", None),
        ("size_bytes", 0),
        ("size_bytes", -1),
        ("size_bytes", True),
        ("size_bytes", False),
        ("size_bytes", 1.0),
        ("size_bytes", float("nan")),
        ("size_bytes", float("inf")),
        ("size_bytes", "1"),
        ("size_bytes", None),
        ("storage_key", "productions/other/working/separate/" + INPUT_HASH + "/drums.wav"),
        ("storage_key", f"productions/{PRODUCTION_ID}/working/separate/{'A' * 64}/drums.wav"),
        ("storage_key", f"productions/{PRODUCTION_ID}/working/separate/{INPUT_HASH}/vocals.wav"),
        ("storage_key", "browser-selected/drums.wav"),
        ("storage_key", "https://example.invalid/drums.wav"),
    ],
)
def test_parser_rejects_invalid_descriptor_values(field, value):
    job_input = valid_separated_input()
    job_input["stems"]["drums"][field] = value
    assert_invalid_input(job_input)


def test_parser_rejects_a_descriptor_reused_for_another_stem():
    job_input = valid_separated_input()
    job_input["stems"]["bass"] = copy.deepcopy(job_input["stems"]["drums"])
    assert_invalid_input(job_input)


@pytest.mark.parametrize("name", ["bass", "other"])
def test_parser_requires_all_stems_from_the_same_separation_input(name):
    job_input = valid_separated_input()
    job_input["stems"][name]["storage_key"] = (
        f"productions/{PRODUCTION_ID}/working/separate/{'34' * 32}/{name}.wav"
    )
    assert_invalid_input(job_input)


def pcm_probe(frames=44100):
    return {
        "streams": [{
            "codec_type": "audio",
            "codec_name": "pcm_s16le",
            "sample_rate": "44100",
            "channels": 2,
            "time_base": "1/44100",
            "duration_ts": frames,
        }],
        "format": {},
    }


def test_decoded_pcm_frames_returns_exact_sample_count_and_preserves_duration_rounding():
    assert ffmpeg.decoded_pcm_frames(pcm_probe(44123)) == 44123
    assert ffmpeg.decoded_pcm_frames(pcm_probe(0)) == 0
    assert ffmpeg.decoded_duration_ms(pcm_probe(44122)) == 1000
    assert ffmpeg.decoded_duration_ms(pcm_probe(44123)) == 1001
    for frames in (0, 1, 22):
        with pytest.raises(StageError) as error:
            ffmpeg.decoded_duration_ms(pcm_probe(frames))
        assert error.value.code == "invalid_duration"


@pytest.mark.parametrize(
    "update",
    [
        {"codec_name": "pcm_f32le"},
        {"sample_rate": "48000"},
        {"channels": 1},
        {"time_base": "1/48000"},
        {"duration_ts": None},
        {"duration_ts": "44100"},
        {"duration_ts": 44100.0},
        {"duration_ts": True},
        {"duration_ts": -1},
    ],
)
def test_decoded_pcm_frames_rejects_inexact_or_wrong_streams(update):
    body = pcm_probe()
    body["streams"][0].update(update)
    with pytest.raises(StageError) as error:
        ffmpeg.decoded_pcm_frames(body)
    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


def test_decoded_pcm_frames_rejects_multiple_audio_streams():
    body = pcm_probe()
    body["streams"].append(copy.deepcopy(body["streams"][0]))
    with pytest.raises(StageError) as error:
        ffmpeg.decoded_pcm_frames(body)
    assert error.value.code == "invalid_output"


def test_mix_command_has_canonical_inputs_fixed_sum_limiter_and_exact_output(tmp_path, monkeypatch):
    paths = {name: tmp_path / f"{name}.wav" for name in (*STEM_NAMES, "vocals", "source")}
    for path in paths.values():
        path.write_bytes(b"fixture")
    calls = []
    cancel = threading.Event()

    def fake_run(command, timeout, cancel_event, **kwargs):
        calls.append((command, timeout, cancel_event, kwargs))
        Path(command[-1]).write_bytes(b"RIFF")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr(separated, "run_bounded", fake_run)
    monkeypatch.setattr(separated.ffmpeg, "probe", lambda *args, **kwargs: pcm_probe(frames_for(2000)))
    out = mix_no_vocals(paths, tmp_path / "mix", start_ms=1000, duration_ms=2000, timeout=12.5, cancel_event=cancel)

    command, timeout, got_cancel, kwargs = calls[0]
    assert out == tmp_path / "mix" / "accompaniment.wav"
    assert (timeout, got_cancel) == (12.5, cancel)
    inputs = [command[i + 1] for i, arg in enumerate(command) if arg == "-i"]
    assert inputs == [str(paths[name]) for name in STEM_NAMES]
    assert str(paths["vocals"]) not in command and str(paths["source"]) not in command
    start_frames = frames_for(1000)
    frames = frames_for(2000)
    chains = [
        f"[{i}:a]aresample=44100,aformat=sample_fmts=flt:channel_layouts=stereo,"
        f"atrim=start_sample={start_frames},asetpts=PTS-STARTPTS[{name}]"
        for i, name in enumerate(STEM_NAMES)
    ]
    chains.append(
        "[drums][bass][other]amix=inputs=3:duration=longest:dropout_transition=0:normalize=0:weights=1 1 1,"
        f"alimiter=limit={LIMITER_CEILING}:level=false:attack=5:release=50:latency=true,"
        f"aresample=44100,aformat=sample_fmts=s16:channel_layouts=stereo,apad=whole_len={frames},"
        f"atrim=end_sample={frames}[accompaniment]"
    )
    assert command[command.index("-filter_complex") + 1] == ";".join(chains)
    assert command[command.index("-map") + 1] == "[accompaniment]"
    assert command[command.index("-c:a") + 1] == "pcm_s16le"
    assert command[-1] == str(out)


def test_mix_rejects_a_different_decoded_frame_count(tmp_path, monkeypatch):
    paths = {name: tmp_path / f"{name}.wav" for name in STEM_NAMES}
    monkeypatch.setattr(
        separated,
        "run_bounded",
        lambda command, *args, **kwargs: Path(command[-1]).write_bytes(b"RIFF"),
    )
    monkeypatch.setattr(separated.ffmpeg, "probe", lambda *args, **kwargs: pcm_probe(10))
    with pytest.raises(StageError) as error:
        mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)
    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


def test_mix_converts_injected_probe_failure_to_invalid_output(tmp_path, monkeypatch):
    paths = {name: tmp_path / f"{name}.wav" for name in STEM_NAMES}
    monkeypatch.setattr(
        separated,
        "run_bounded",
        lambda command, *args, **kwargs: Path(command[-1]).write_bytes(b"RIFF"),
    )

    def invalid_probe(*args, **kwargs):
        raise StageError("invalid_probe", "FFprobe did not return valid JSON", False)

    monkeypatch.setattr(separated.ffmpeg, "probe", invalid_probe)
    with pytest.raises(StageError) as error:
        mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)
    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


@pytest.mark.parametrize("code,retryable", [("process_cancelled", True), ("process_timeout", True), ("tool_unavailable", False)])
def test_mix_preserves_bounded_process_cancellation_timeout_and_tool_errors(tmp_path, monkeypatch, code, retryable):
    paths = {name: tmp_path / f"{name}.wav" for name in STEM_NAMES}
    failure = StageError(code, "bounded process failure", retryable)

    def fail(command, *args, **kwargs):
        raise failure

    monkeypatch.setattr(separated, "run_bounded", fail)
    with pytest.raises(StageError) as error:
        mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)
    assert error.value is failure


def test_mix_does_not_hide_programming_errors(tmp_path, monkeypatch):
    paths = {name: tmp_path / f"{name}.wav" for name in STEM_NAMES}
    monkeypatch.setattr(
        separated,
        "run_bounded",
        lambda command, *args, **kwargs: Path(command[-1]).write_bytes(b"RIFF"),
    )
    def broken_probe(*args, **kwargs):
        raise RuntimeError("programming error")

    monkeypatch.setattr(separated.ffmpeg, "probe", broken_probe)
    with pytest.raises(RuntimeError, match="programming error"):
        mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)


class DownloadClient:
    def __init__(self, content):
        self.content = content

    def download(self, job, key, dest):
        Path(dest).write_bytes(self.content)


def render_for_download(tmp_path, content):
    job = Job(
        id="7d8fd0e4-86ca-46c2-92db-1a3708b1e99d",
        kind="render_preview",
        production_id=PRODUCTION_ID,
        revision_id="8b2c7048-23ef-45aa-9767-efabf17fbf55",
        input_hash="d1" * 32,
        input={},
        parameters={},
        attempt=1,
        lease_token="lease",
    )
    return _Render(JobContext(job=job, client=DownloadClient(content)), SimpleNamespace(), tmp_path)


def test_download_verified_checks_size_before_sha(tmp_path, monkeypatch):
    renderer = render_for_download(tmp_path, b"actual")
    monkeypatch.setattr("karaoke_worker.render._digest", lambda path: pytest.fail("SHA must not be read after a size mismatch"))
    with pytest.raises(StageError) as error:
        renderer.download_verified("key", "0" * 64, tmp_path / "stem.wav", "stem", expected_size=7)
    assert (error.value.code, error.value.retryable) == ("input_integrity", False)
    assert "size" in error.value.message.lower()


def test_download_verified_still_checks_sha_after_matching_size(tmp_path):
    renderer = render_for_download(tmp_path, b"actual")
    with pytest.raises(StageError) as error:
        renderer.download_verified("key", "0" * 64, tmp_path / "stem.wav", "stem", expected_size=6)
    assert (error.value.code, error.value.retryable) == ("input_integrity", False)
    assert "SHA-256" in error.value.message


def test_download_verified_accepts_matching_size_and_sha_and_legacy_sha_only_calls(tmp_path):
    content = b"actual"
    sha256 = hashlib.sha256(content).hexdigest()
    renderer = render_for_download(tmp_path, content)
    assert renderer.download_verified("key", sha256, tmp_path / "one", "stem", expected_size=6).read_bytes() == content
    assert renderer.download_verified("key", sha256, tmp_path / "two", "stem").read_bytes() == content


# Real local FFmpeg integration; these are fast media tests, not model tests.
needs_ffmpeg = pytest.mark.skipif(
    shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None,
    reason="FFmpeg not installed",
)


def write_pcm16(path, samples):
    values = np.asarray(samples)
    if values.ndim == 1:
        values = np.repeat(values[:, None], 2, axis=1)
    if values.dtype != np.int16:
        values = np.rint(np.clip(values, -1.0, 1.0) * 32767).astype("<i2")
    else:
        values = values.astype("<i2", copy=False)
    path.parent.mkdir(parents=True, exist_ok=True)
    with wave.open(str(path), "wb") as out:
        out.setnchannels(2)
        out.setsampwidth(2)
        out.setframerate(44100)
        out.writeframes(values.tobytes())
    return path


def read_pcm16(path):
    with wave.open(str(path), "rb") as source:
        assert (source.getnchannels(), source.getsampwidth(), source.getframerate()) == (2, 2, 44100)
        data = source.readframes(source.getnframes())
    return np.frombuffer(data, dtype="<i2").reshape(-1, 2).copy()


def local_stems(tmp_path, values):
    return {name: write_pcm16(tmp_path / f"{name}.wav", value) for name, value in values.items()}


def mix(stems, workdir, *, start_ms=0, duration_ms=1000):
    return mix_no_vocals(stems, workdir, start_ms=start_ms, duration_ms=duration_ms, timeout=60, cancel_event=None)


@needs_ffmpeg
def test_real_ffmpeg_rejects_a_malformed_local_stem_as_invalid_output(tmp_path):
    stems = local_stems(tmp_path, {name: np.zeros(441, dtype=np.int16) for name in STEM_NAMES})
    stems["drums"].write_bytes(b"not a WAV stem")
    with pytest.raises(StageError) as error:
        mix(stems, tmp_path / "mix", duration_ms=10)
    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


@needs_ffmpeg
def test_real_ffprobe_rejects_malformed_output_after_a_successful_command(tmp_path, monkeypatch):
    stems = local_stems(tmp_path, {name: np.zeros(441, dtype=np.int16) for name in STEM_NAMES})

    def malformed_output(command, *args, **kwargs):
        Path(command[-1]).write_bytes(b"not a PCM WAV")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr(separated, "run_bounded", malformed_output)
    with pytest.raises(StageError) as error:
        mix(stems, tmp_path / "mix", duration_ms=10)
    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


@needs_ffmpeg
def test_real_ffmpeg_mixes_three_independent_stems_at_equal_weight(tmp_path):
    frames = 4410
    drums = np.full(frames, 1000, dtype=np.int16)
    bass = np.full(frames, 2000, dtype=np.int16)
    other = np.full(frames, -500, dtype=np.int16)
    stems = local_stems(tmp_path, {"drums": drums, "bass": bass, "other": other})
    got = read_pcm16(mix(stems, tmp_path / "mix", duration_ms=100))
    expected = drums.astype(np.int32) + bass.astype(np.int32) + other.astype(np.int32)
    assert got.shape == (frames_for(100), 2)
    np.testing.assert_array_equal(got[:, 0], expected)
    np.testing.assert_array_equal(got[:, 0], got[:, 1])


@needs_ffmpeg
def test_real_ffmpeg_limits_over_ceiling_without_makeup_gain(tmp_path):
    time = np.arange(44100) / 44100
    signal = np.rint(0.4 * np.sin(2 * np.pi * 440 * time) * 32767).astype(np.int16)
    stems = local_stems(tmp_path, {name: signal for name in STEM_NAMES})
    got = read_pcm16(mix(stems, tmp_path / "mix", duration_ms=1000))[:, 0]
    sustained = got[4410:]
    ceiling_sample = int(LIMITER_CEILING * 32768)
    assert np.max(np.abs(sustained.astype(np.int32))) <= ceiling_sample + 2
    assert np.max(np.abs(sustained.astype(np.int32))) > int(0.75 * 32768)


@needs_ffmpeg
def test_real_ffmpeg_never_reads_or_mixes_vocals_or_full_source(tmp_path):
    silence = np.zeros(4410, dtype=np.int16)
    stems = local_stems(
        tmp_path,
        {
            "drums": silence,
            "bass": silence,
            "other": silence,
            "vocals": np.full(4410, 20000, dtype=np.int16),
            "source": np.full(4410, 24000, dtype=np.int16),
        },
    )
    got = read_pcm16(mix(stems, tmp_path / "mix", duration_ms=100))
    assert np.count_nonzero(got) == 0


@needs_ffmpeg
def test_real_ffmpeg_pads_short_and_empty_stems_to_exact_duration(tmp_path):
    stems = local_stems(
        tmp_path,
        {
            "drums": np.zeros(0, dtype=np.int16),
            "bass": np.full(10, 1000, dtype=np.int16),
            "other": np.full(20, 2000, dtype=np.int16),
        },
    )
    out = mix(stems, tmp_path / "mix", duration_ms=10)
    got = read_pcm16(out)
    assert got.shape == (frames_for(10), 2)
    assert ffmpeg.decoded_pcm_frames(ffmpeg.probe(out, timeout=60, cancel_event=None)) == frames_for(10)
    np.testing.assert_array_equal(got[40:], np.zeros((frames_for(10) - 40, 2), dtype=np.int16))


@needs_ffmpeg
@pytest.mark.parametrize("start_ms", [0, 1, 999, 1000])
def test_real_ffmpeg_supports_exact_one_millisecond_ranges(tmp_path, start_ms):
    stems = local_stems(tmp_path, {name: np.zeros(44100, dtype=np.int16) for name in STEM_NAMES})
    out = mix(stems, tmp_path / f"mix-{start_ms}", start_ms=start_ms, duration_ms=1)
    assert read_pcm16(out).shape == (frames_for(1), 2)


@needs_ffmpeg
def test_real_ffmpeg_uses_absolute_offsets_and_touching_preview_boundaries(tmp_path):
    rate = 44100
    drums = np.concatenate([
        np.full(rate, 100, dtype=np.int16),
        np.full(rate, 200, dtype=np.int16),
        np.full(rate, 300, dtype=np.int16),
    ])
    stems = local_stems(
        tmp_path,
        {
            "drums": drums,
            "bass": np.full(3 * rate, 1000, dtype=np.int16),
            "other": np.full(3 * rate, -100, dtype=np.int16),
        },
    )
    offset = read_pcm16(mix(stems, tmp_path / "offset", start_ms=1500, duration_ms=500))
    np.testing.assert_array_equal(offset, np.full((frames_for(500), 2), 1100, dtype=np.int16))

    first = read_pcm16(mix(stems, tmp_path / "first", start_ms=0, duration_ms=1000))
    second = read_pcm16(mix(stems, tmp_path / "second", start_ms=1000, duration_ms=1000))
    whole = read_pcm16(mix(stems, tmp_path / "whole", start_ms=0, duration_ms=2000))
    np.testing.assert_array_equal(np.concatenate((first, second)), whole)


@needs_ffmpeg
def test_real_ffmpeg_repeat_mix_is_deterministic_pcm_with_fixed_local_tools(tmp_path):
    provenance = subprocess.run(["ffmpeg", "-version"], check=True, capture_output=True, timeout=30).stdout.splitlines()[0]
    assert provenance
    time = np.arange(4410) / 44100
    stems = local_stems(
        tmp_path,
        {
            "drums": 0.1 * np.sin(2 * np.pi * 220 * time),
            "bass": 0.08 * np.sin(2 * np.pi * 330 * time),
            "other": 0.06 * np.sin(2 * np.pi * 440 * time),
        },
    )
    first = read_pcm16(mix(stems, tmp_path / "first", duration_ms=100))
    second = read_pcm16(mix(stems, tmp_path / "second", duration_ms=100))
    np.testing.assert_array_equal(first, second)
    assert hashlib.sha256(first.tobytes()).hexdigest() == hashlib.sha256(second.tobytes()).hexdigest()


def five_stem_input():
    job_input = valid_separated_input()
    job_input["demucs_model"] = "htdemucs_6s"
    for i, name in enumerate(("piano", "guitar")):
        job_input["stems"][name] = {
            "kind": f"stem_{name}",
            "storage_key": f"productions/{PRODUCTION_ID}/working/separate/{INPUT_HASH}/{name}.wav",
            "mime": "audio/wav",
            "size_bytes": 200 + i,
            "sha256": hashlib.sha256(name.encode()).hexdigest(),
        }
    return job_input


def test_parser_accepts_five_stems_in_canonical_order():
    spec = parse_separated_input(five_stem_input(), production_id=PRODUCTION_ID)
    assert [s.name for s in spec.stems] == ["drums", "bass", "other", "piano", "guitar"]


@pytest.mark.parametrize("name", ["piano", "guitar"])
def test_parser_rejects_only_one_extra_stem(name):
    job_input = five_stem_input()
    del job_input["stems"][name]
    assert_invalid_input(job_input)


def test_mix_command_sums_five_stems(tmp_path, monkeypatch):
    names = ("drums", "bass", "other", "piano", "guitar")
    paths = {name: tmp_path / f"{name}.wav" for name in names}
    for path in paths.values():
        path.write_bytes(b"fixture")
    calls = []

    def fake_run(command, timeout, cancel_event, **kwargs):
        calls.append(command)
        Path(command[-1]).write_bytes(b"RIFF")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr(separated, "run_bounded", fake_run)
    monkeypatch.setattr(separated.ffmpeg, "probe", lambda *args, **kwargs: pcm_probe(frames_for(1000)))
    mix_no_vocals(paths, tmp_path / "mix", start_ms=0, duration_ms=1000, timeout=1, cancel_event=None)
    command = calls[0]
    inputs = [command[i + 1] for i, arg in enumerate(command) if arg == "-i"]
    assert inputs == [str(paths[name]) for name in names]
    graph = command[command.index("-filter_complex") + 1]
    assert "[drums][bass][other][piano][guitar]amix=inputs=5:" in graph
    assert "weights=1 1 1 1 1," in graph


def test_parser_rejects_stem_count_that_does_not_match_the_model():
    six_with_three = valid_separated_input()
    six_with_three["demucs_model"] = "htdemucs_6s"
    assert_invalid_input(six_with_three)
    four_with_five = five_stem_input()
    four_with_five["demucs_model"] = "htdemucs"
    assert_invalid_input(four_with_five)
