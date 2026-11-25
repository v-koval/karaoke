import os
import shutil
import subprocess
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path

import pytest

from karaoke_worker.adapters import whisper
from karaoke_worker.adapters.base import StageError
from karaoke_worker.adapters.whisper import DEFAULT_MODEL, WhisperTranscriber, validate_model


@dataclass
class Info:
    language: str
    language_probability: float = 0.99
    duration: float = 1.0


@dataclass
class Seg:
    text: str
    start: float
    end: float
    words: list = field(default_factory=list)


class FakeModel:
    instances = []

    def __init__(self, name, **kwargs):
        self.name, self.kwargs, self.calls = name, kwargs, []
        FakeModel.instances.append(self)

    def transcribe(self, audio, **kwargs):
        self.calls.append((audio, kwargs))
        pulls = self.pulls = []

        def gen():
            for i in range(3):
                pulls.append(i)
                yield Seg(f"s{i}", i, i + 0.5)

        return gen(), Info("ru")


@pytest.fixture(autouse=True)
def reset():
    FakeModel.instances = []


def test_default_model_is_small():
    assert DEFAULT_MODEL == "small"


def test_model_loaded_on_cpu_int8_with_threads_and_transcribed_with_word_timing(tmp_path):
    vocals = tmp_path / "vocals.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=3, factory=FakeModel)
    assert FakeModel.instances == []  # lazy: no load at construction
    result = t.transcribe(vocals, model="tiny")
    (model,) = FakeModel.instances
    assert model.name == "tiny"
    assert model.kwargs == {"device": "cpu", "compute_type": "int8", "cpu_threads": 3}
    audio, kwargs = model.calls[0]
    assert audio == str(vocals)
    assert kwargs["word_timestamps"] is True and kwargs["vad_filter"] is True and kwargs["condition_on_previous_text"] is False
    assert [s.text for s in result.segments] == ["s0", "s1", "s2"]
    assert model.pulls == [0, 1, 2]
    assert (result.model, result.language) == ("tiny", "ru")
    assert result.info.language == "ru"


def test_auto_mode_omits_language(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=1, factory=FakeModel)
    t.transcribe(vocals, model="tiny")
    t.transcribe(vocals, model="tiny", language=None)
    assert all("language" not in kw for _, kw in FakeModel.instances[0].calls)


@pytest.mark.parametrize("language", ["ru", "en"])
def test_explicit_language_is_forwarded(tmp_path, language):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=1, factory=FakeModel)
    result = t.transcribe(vocals, model="tiny", language=language)
    assert FakeModel.instances[0].calls[0][1]["language"] == language
    assert result.language == language


@pytest.mark.parametrize("language,code", [("de", "unsupported_language"), ("uk", "unsupported_language"), ("RU", "invalid_parameter"),
                                           ("", "invalid_parameter"), ("../ru", "invalid_parameter"), (5, "invalid_parameter")])
def test_invalid_language_is_not_retryable_and_never_loads(tmp_path, language, code):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=1, factory=FakeModel)
    with pytest.raises(StageError) as info:
        t.transcribe(vocals, model="tiny", language=language)
    assert (info.value.code, info.value.retryable) == (code, False)
    assert FakeModel.instances == []


def test_validate_language():
    assert whisper.validate_language(None) is None
    assert whisper.validate_language("ru") == "ru" and whisper.validate_language("en") == "en"


def test_model_is_reused_per_configuration(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=1, factory=FakeModel)
    t.transcribe(vocals, model="tiny")
    t.transcribe(vocals, model="tiny")
    assert len(FakeModel.instances) == 1 and len(FakeModel.instances[0].calls) == 2
    t.transcribe(vocals, model="small")
    assert [m.name for m in FakeModel.instances] == ["tiny", "small"]


def test_concurrent_first_use_loads_once(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")

    class Slow(FakeModel):
        def __init__(self, name, **kw):
            time.sleep(0.05)
            super().__init__(name, **kw)

    t = WhisperTranscriber(cpu_threads=1, factory=Slow)
    threads = [threading.Thread(target=t.transcribe, args=(vocals,), kwargs={"model": "tiny"}) for _ in range(4)]
    for th in threads:
        th.start()
    for th in threads:
        th.join()
    assert len(FakeModel.instances) == 1


@pytest.mark.parametrize("threads", [0, -1, 1.5, True, "2"])
def test_cpu_threads_must_be_positive_int(threads):
    with pytest.raises(ValueError):
        WhisperTranscriber(cpu_threads=threads, factory=FakeModel)


@pytest.mark.parametrize("name", ["tiny", "small", "large-v3", "tiny.en", "distil-large-v3"])
def test_valid_model_names(name):
    assert validate_model(name) == name


@pytest.mark.parametrize("name", ["", "Tiny", "../tiny", "org/model", "C:\\models\\x", "a" * 80, None, 3, ".."])
def test_invalid_model_names_are_not_retryable(name):
    with pytest.raises(StageError) as info:
        validate_model(name)
    assert (info.value.code, info.value.retryable) == ("invalid_parameter", False)


def _raising(exc):
    def factory(name, **kw):
        raise exc
    return factory


class LocalEntryNotFoundError(Exception):
    """Same name as huggingface_hub's offline/download error."""


class RepositoryNotFoundError(Exception):
    """Same name as huggingface_hub's unknown-repository error."""


SECRET = "https://huggingface.co/x?token=hf_secret /home/user/.cache"


@pytest.mark.parametrize("exc,code,retryable", [
    (ValueError(f"Invalid model size 'nope' {SECRET}"), "invalid_parameter", False),
    (RepositoryNotFoundError(SECRET), "model_unavailable", False),
    (LocalEntryNotFoundError(SECRET), "model_download_failed", True),
    (ConnectionError(SECRET), "model_download_failed", True),
    (TimeoutError(SECRET), "model_download_failed", True),
    (RuntimeError(SECRET), "model_load_failed", False),
])
def test_model_load_errors_are_structured_and_sanitized(tmp_path, exc, code, retryable):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    t = WhisperTranscriber(cpu_threads=1, factory=_raising(exc))
    with pytest.raises(StageError) as info:
        t.transcribe(vocals, model="tiny")
    assert (info.value.code, info.value.retryable) == (code, retryable)
    assert "hf_secret" not in info.value.message and "huggingface" not in info.value.message and ".cache" not in info.value.message


def test_failed_load_is_not_cached(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    attempts = []

    def flaky(name, **kw):
        attempts.append(name)
        if len(attempts) == 1:
            raise ConnectionError("offline")
        return FakeModel(name, **kw)

    t = WhisperTranscriber(cpu_threads=1, factory=flaky)
    with pytest.raises(StageError):
        t.transcribe(vocals, model="tiny")
    t.transcribe(vocals, model="tiny")
    assert len(attempts) == 2


def test_transcription_error_is_sanitized(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")

    class Broken(FakeModel):
        def transcribe(self, audio, **kw):
            def gen():
                raise RuntimeError(f"decode failed {SECRET}")
                yield
            return gen(), Info("ru")

    t = WhisperTranscriber(cpu_threads=1, factory=Broken)
    with pytest.raises(StageError) as info:
        t.transcribe(vocals, model="tiny")
    assert (info.value.code, info.value.retryable) == ("transcription_failed", False)
    assert "hf_secret" not in info.value.message


def test_cancellation_between_segments(tmp_path):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    cancel = threading.Event()

    class Cancelling(FakeModel):
        def transcribe(self, audio, **kw):
            def gen():
                yield Seg("a", 0, 1)
                cancel.set()
                yield Seg("b", 1, 2)
                yield Seg("c", 2, 3)
            return gen(), Info("en")

    t = WhisperTranscriber(cpu_threads=1, factory=Cancelling)
    with pytest.raises(StageError) as info:
        t.transcribe(vocals, model="tiny", cancel_event=cancel)
    assert (info.value.code, info.value.retryable) == ("process_cancelled", True)


def test_timeout_between_segments(tmp_path, monkeypatch):
    vocals = tmp_path / "v.wav"
    vocals.write_bytes(b"RIFF")
    clock = iter([0.0, 0.0, 100.0, 200.0, 300.0])
    monkeypatch.setattr(whisper.time, "monotonic", lambda: next(clock))
    t = WhisperTranscriber(cpu_threads=1, factory=FakeModel)
    with pytest.raises(StageError) as info:
        t.transcribe(vocals, model="tiny", timeout=50)
    assert (info.value.code, info.value.retryable) == ("process_timeout", True)


# ---- real CPU model (slow) ----

ESPEAK_IMAGE = os.environ.get("KARAOKE_ESPEAK_IMAGE", "debian:bookworm-slim")
SAPI_CULTURES = {"ru": "ru-RU", "en": "en-US"}
_SAPI_SCRIPT = r"""
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Speech
$synth = New-Object System.Speech.Synthesis.SpeechSynthesizer
try {
  $voice = $synth.GetInstalledVoices() | Where-Object { $_.Enabled -and $_.VoiceInfo.Culture.Name -eq $env:SPEECH_CULTURE } | Select-Object -First 1
  if ($null -eq $voice) { exit 3 }
  $synth.SelectVoice($voice.VoiceInfo.Name)
  $synth.SetOutputToWaveFile($env:SPEECH_OUT)
  $synth.Speak([System.IO.File]::ReadAllText($env:SPEECH_TEXT_FILE, [System.Text.Encoding]::UTF8))
} finally { $synth.Dispose() }
"""


def _sapi(out_dir: Path, voice: str, text_file: Path) -> tuple[Path, str] | None:
    """An already-installed Windows SAPI voice of the language (e.g. Microsoft Irina, ru-RU)."""
    if os.name != "nt" or shutil.which("powershell") is None:
        return None
    raw = out_dir / "sapi.wav"
    env = {**os.environ, "SPEECH_CULTURE": SAPI_CULTURES[voice], "SPEECH_OUT": str(raw), "SPEECH_TEXT_FILE": str(text_file)}
    proc = subprocess.run(["powershell", "-NoProfile", "-NonInteractive", "-Command", _SAPI_SCRIPT], env=env, capture_output=True, timeout=120)
    return (raw, f"windows-sapi:{SAPI_CULTURES[voice]}") if proc.returncode == 0 and raw.is_file() and raw.stat().st_size > 1000 else None


def _espeak(out_dir: Path, voice: str) -> tuple[Path, str] | None:
    """espeak-ng in a throwaway container (nothing is installed on the host)."""
    if shutil.which("docker") is None:
        return None
    script = ("apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq espeak-ng >/dev/null "
              f"&& espeak-ng -v {voice} -s 120 -w /out/espeak.wav -f /out/text.txt")
    proc = subprocess.run(["docker", "run", "--rm", "-v", f"{out_dir.resolve()}:/out", ESPEAK_IMAGE, "sh", "-c", script],
                          capture_output=True, timeout=600)
    raw = out_dir / "espeak.wav"
    return (raw, f"espeak-ng:{voice}") if proc.returncode == 0 and raw.is_file() else None


def _speech(tmp_path: Path, voice: str, text: str, generator: str) -> tuple[Path, str]:
    """Generated speech as 44.1 kHz stereo WAV: ``generator`` is ``sapi`` or ``espeak``."""
    if shutil.which("ffmpeg") is None:
        pytest.skip("ffmpeg is required to convert the generated speech")
    out_dir = tmp_path / "speech"
    out_dir.mkdir()
    text_file = out_dir / "text.txt"
    text_file.write_bytes(text.encode("utf-8"))
    generated = _sapi(out_dir, voice, text_file) if generator == "sapi" else _espeak(out_dir, voice)
    if generated is None:
        what = "an installed Windows SAPI voice" if generator == "sapi" else "docker + espeak-ng"
        pytest.skip(f"{what} is required to generate {voice!r} speech")
    raw, name = generated
    wav = tmp_path / f"{voice}.wav"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-y", "-i", str(raw), "-ar", "44100", "-ac", "2", str(wav)], check=True, timeout=120)
    return wav, name


def _duration_ms(wav: Path) -> int:
    import wave
    with wave.open(str(wav)) as w:
        return (w.getnframes() * 1000 + w.getframerate() // 2) // w.getframerate()


SPEECH = {"ru": "Привет, это тестовая песня. Мы поём вместе.", "en": "Hello, this is a test song. We sing together."}


def _run_real(tmp_path, voice, generator, language):
    from karaoke_worker.domain import validate_lyrics
    from karaoke_worker.lyrics import SUPPORTED_LANGUAGES, transcription_to_lyrics

    wav, name = _speech(tmp_path, voice, SPEECH[voice], generator)
    t = WhisperTranscriber(cpu_threads=max(1, min(4, os.cpu_count() or 1)))
    load_started = time.monotonic()
    t.model("tiny")
    load_wall = time.monotonic() - load_started
    started = time.process_time(), time.monotonic()
    result = t.transcribe(wav, model="tiny", language=language, timeout=600)
    cpu, wall = time.process_time() - started[0], time.monotonic() - started[1]
    assert result.language in SUPPORTED_LANGUAGES
    doc, warnings = transcription_to_lyrics(result.info, result.segments, duration_ms=_duration_ms(wav), seed="ab" * 32,
                                            language=language)
    validate_lyrics(doc)
    print(f"\n[{voice}] generator={name} language_param={language} result={result.language} doc={doc['language']} "
          f"p={getattr(result.info, 'language_probability', None)} load={load_wall:.1f}s transcribe cpu={cpu:.1f}s "
          f"wall={wall:.1f}s audio={_duration_ms(wav)}ms warnings={[w['code'] for w in warnings]}")
    for line in doc["lines"]:
        print(f"  {line['start_ms']}-{line['end_ms']} conf={line['confidence']:.2f} {line['text']!r} words={len(line['words'])}")
    return result, doc


@pytest.mark.slow
@pytest.mark.parametrize("voice", ["ru", "en"])
def test_real_tiny_whisper_auto_detects_natural_voice(tmp_path, voice):
    """Auto-detection (no language parameter) on an installed natural SAPI voice."""
    result, doc = _run_real(tmp_path, voice, "sapi", None)
    assert doc["language"] == result.language


@pytest.mark.slow
@pytest.mark.parametrize("voice", ["ru", "en"])
def test_real_tiny_whisper_explicit_language_on_espeak(tmp_path, voice):
    """The production language bypasses detection, so robotic espeak-ng speech works anywhere Docker does."""
    result, doc = _run_real(tmp_path, voice, "espeak", voice)
    assert result.language == voice and doc["language"] == voice
