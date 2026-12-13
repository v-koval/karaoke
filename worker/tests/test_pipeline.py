import hashlib
import json
from pathlib import Path
from types import SimpleNamespace

import httpx
import pytest

from karaoke_worker import pipeline
from karaoke_worker.adapters import basic_pitch, beat_this, demucs, drum_bands, mr_mt3
from karaoke_worker.adapters.base import StageError
from karaoke_worker.adapters.ffmpeg import IngestResult
from karaoke_worker.api_client import ApiClient, ClientConfig, Job, LeaseLost
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker.main import Dispatcher, HandlerResult, JobContext, default_handlers
from karaoke_worker.pipeline import Settings, artifact_key
from karaoke_worker.score import beatgrid, stem_presets
from karaoke_worker.score.model_midi import note_sequence_to_midi_bytes

PROD = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
JOB_ID = "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d"
SOURCE_BYTES = b"ID3 fake source bytes"
SOURCE_SHA = hashlib.sha256(SOURCE_BYTES).hexdigest()
SOURCE_KEY = f"sources/{PROD}/{SOURCE_SHA}"
SEP_HASH = "cd" * 32


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Storage:
    """In-memory API + object storage behind httpx.MockTransport."""

    def __init__(self):
        self.objects = {}
        self.puts = []
        self.gets = []
        self.checkpoints = []

    def __call__(self, request):
        if request.url.host == "api.test":
            body = json.loads(request.content)
            if request.url.path == "/internal/v1/assets/sign":
                return httpx.Response(200, json={"method": body["operation"], "url": "http://minio.test/" + body["key"], "headers": {}, "expires_at": "x"})
            if request.url.path.endswith("/checkpoint"):
                self.checkpoints.append(body)
                return httpx.Response(200, json={})
            return httpx.Response(404)
        key = request.url.path.lstrip("/")
        if request.method == "PUT":
            self.puts.append(key)
            self.objects[key] = request.read()
            return httpx.Response(200)
        self.gets.append(key)
        if key not in self.objects:
            return httpx.Response(404)
        return httpx.Response(200, content=self.objects[key])


def make_job(kind="ingest", input_hash=SOURCE_SHA, input=None, parameters=None):
    return Job(id=JOB_ID, kind=kind, production_id=PROD, revision_id=None, input_hash=input_hash,
               input=input if input is not None else {"source_key": SOURCE_KEY},
               parameters=parameters if parameters is not None else {"demucs_model": "htdemucs"}, attempt=1, lease_token="lease")


@pytest.fixture
def storage():
    s = Storage()
    s.objects[SOURCE_KEY] = SOURCE_BYTES
    return s


@pytest.fixture
def client(storage):
    c = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                  transport=httpx.MockTransport(storage), sleep=lambda s: None)
    yield c
    c.close()


@pytest.fixture
def settings(tmp_path):
    root = tmp_path / "workspaces"
    root.mkdir()
    return Settings(workspace_root=root)


class FakeIngest:
    def __init__(self):
        self.calls = []

    def __call__(self, source, workdir, *, max_duration_ms, max_source_bytes, timeout, cancel_event):
        self.calls.append(dict(source=Path(source), workdir=Path(workdir), max_duration_ms=max_duration_ms,
                               max_source_bytes=max_source_bytes, timeout=timeout, cancel_event=cancel_event))
        assert Path(source).read_bytes() == SOURCE_BYTES
        Path(workdir).mkdir(parents=True, exist_ok=True)
        out = Path(workdir) / "working.wav"
        out.write_bytes(b"RIFF normalized")
        return IngestResult(path=out, duration_ms=2000, media_kind="audio", technical={"format_name": "mp3"})


class FakeSeparate:
    def __init__(self):
        self.calls = []

    def __call__(self, source, out_dir, *, model, timeout, cancel_event):
        self.calls.append(dict(source=Path(source), model=model, timeout=timeout, cancel_event=cancel_event))
        assert Path(source).read_bytes() == b"RIFF normalized"
        stem_dir = Path(out_dir) / model / "working"
        stem_dir.mkdir(parents=True, exist_ok=True)
        stems = {}
        for name in demucs.stems_for(model):
            stems[name] = stem_dir / f"{name}.wav"
            stems[name].write_bytes(b"RIFF " + name.encode())
        return stems


@pytest.fixture
def fake_ingest(monkeypatch):
    f = FakeIngest()
    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.ingest", f)
    return f


@pytest.fixture
def fake_separate(monkeypatch):
    f = FakeSeparate()
    monkeypatch.setattr("karaoke_worker.adapters.demucs.separate", f)
    return f


def run(kind, client, settings, job=None, transcriber=None):
    handler = pipeline.make_handlers(settings, transcriber=transcriber)[kind]
    ctx = JobContext(job=job or make_job(kind), client=client)
    return ctx, handler(ctx)


# ---- deterministic keys ----


def test_artifact_key_is_deterministic():
    assert artifact_key(PROD, "ingest", SOURCE_SHA, "working.wav") == f"productions/{PROD}/working/ingest/{SOURCE_SHA}/working.wav"


@pytest.mark.parametrize("args", [
    (PROD, "ingest", SOURCE_SHA, "../working.wav"),
    (PROD, "ingest", SOURCE_SHA, "a/b.wav"),
    (PROD, "ingest", SOURCE_SHA, ".."),
    (PROD, "ingest", SOURCE_SHA, ""),
    (PROD, "ingest", "../" + SOURCE_SHA, "x.wav"),
    (PROD, "ingest", "AB" * 32, "x.wav"),
    ("../" + PROD, "ingest", SOURCE_SHA, "x.wav"),
    (PROD, "In/gest", SOURCE_SHA, "x.wav"),
])
def test_artifact_key_rejects_traversal(args):
    with pytest.raises(StageError) as info:
        artifact_key(*args)
    assert info.value.retryable is False


# ---- ingest ----


def test_ingest_uploads_checkpoints_and_returns_output(client, storage, settings, fake_ingest):
    ctx, result = run("ingest", client, settings)
    assert isinstance(result, HandlerResult)
    key = f"productions/{PROD}/working/ingest/{SOURCE_SHA}/working.wav"
    wav = {"kind": "normalized_audio", "storage_key": key, "mime": "audio/wav", "size_bytes": len(b"RIFF normalized"), "sha256": sha(b"RIFF normalized")}
    assert result.output == {"working_wav": wav, "duration_ms": 2000, "media_kind": "audio", "technical": {"format_name": "mp3"}}
    assert storage.objects[key] == b"RIFF normalized"
    assert wav in result.assets
    assert any(wav in cp["assets"] for cp in storage.checkpoints)
    assert all(0 <= cp["progress"] <= 100 for cp in storage.checkpoints)
    contract_json_dumps(result.output)
    call = fake_ingest.calls[0]
    assert call["cancel_event"] is ctx.lease_lost
    assert call["max_duration_ms"] == settings.max_duration_ms and call["timeout"] == settings.ffmpeg_timeout
    assert list(settings.workspace_root.iterdir()) == []


def test_ingest_job_parameters_can_tighten_limits(client, settings, fake_ingest):
    run("ingest", client, settings, make_job(parameters={"max_duration_ms": 5000, "max_source_bytes": 4096}))
    assert (fake_ingest.calls[0]["max_duration_ms"], fake_ingest.calls[0]["max_source_bytes"]) == (5000, 4096)


def test_ingest_job_parameters_cannot_loosen_limits(client, settings, fake_ingest):
    run("ingest", client, settings, make_job(parameters={"max_duration_ms": 10 ** 12, "max_source_bytes": 10 ** 15}))
    assert (fake_ingest.calls[0]["max_duration_ms"], fake_ingest.calls[0]["max_source_bytes"]) == (settings.max_duration_ms, settings.max_source_bytes)


def test_ingest_rejects_source_that_does_not_match_its_hash(client, storage, settings, fake_ingest):
    storage.objects[SOURCE_KEY] = b"tampered"
    with pytest.raises(StageError) as info:
        run("ingest", client, settings)
    assert (info.value.code, info.value.retryable) == ("source_integrity", False)
    assert fake_ingest.calls == []
    assert list(settings.workspace_root.iterdir()) == []


@pytest.mark.parametrize("source_key", [None, "sources/other/" + "ab" * 32, f"sources/{PROD}/uploads/x", f"sources/{PROD}/../x"])
def test_ingest_rejects_invalid_source_key(client, settings, fake_ingest, source_key):
    with pytest.raises(StageError) as info:
        run("ingest", client, settings, make_job(input={"source_key": source_key}))
    assert (info.value.code, info.value.retryable) == ("invalid_input", False)


def test_ingest_failure_cleans_workspace(client, settings, monkeypatch):
    def boom(source, workdir, **kw):
        Path(workdir).mkdir(parents=True, exist_ok=True)
        (Path(workdir) / "partial.wav").write_bytes(b"x")
        raise StageError("missing_audio", "no audio", False)

    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.ingest", boom)
    with pytest.raises(StageError):
        run("ingest", client, settings)
    assert list(settings.workspace_root.iterdir()) == []


def test_ingest_rerun_reuses_verified_output_without_duplicates(client, storage, settings, fake_ingest):
    _, first = run("ingest", client, settings)
    puts = len(storage.puts)
    _, second = run("ingest", client, settings)
    assert len(fake_ingest.calls) == 1
    assert second.output == first.output
    assert sorted(a["storage_key"] for a in second.assets) == sorted(a["storage_key"] for a in first.assets)
    assert len(storage.puts) == puts


def test_ingest_rerun_never_reuses_mismatched_bytes(client, storage, settings, fake_ingest):
    _, first = run("ingest", client, settings)
    key = first.output["working_wav"]["storage_key"]
    storage.objects[key] = b"corrupted"
    _, second = run("ingest", client, settings)
    assert len(fake_ingest.calls) == 2
    assert storage.objects[key] == b"RIFF normalized"
    assert second.output == first.output


def test_cancelled_subprocess_after_lost_lease_raises_lease_lost(client, settings, monkeypatch):
    def cancelled(source, workdir, *, cancel_event, **kw):
        cancel_event.set()
        raise StageError("process_cancelled", "ffmpeg was cancelled", True)

    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.ingest", cancelled)
    with pytest.raises(LeaseLost):
        run("ingest", client, settings)
    assert list(settings.workspace_root.iterdir()) == []


def test_lost_lease_stops_before_upload(client, storage, settings, monkeypatch):
    def ingest_then_lose(source, workdir, *, cancel_event, **kw):
        result = FakeIngest()(source, workdir, cancel_event=cancel_event, **kw)
        cancel_event.set()
        return result

    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.ingest", ingest_then_lose)
    with pytest.raises(LeaseLost):
        run("ingest", client, settings)
    assert storage.puts == []


# ---- separate ----


def separate_job(working_wav):
    return make_job("separate", input_hash=SEP_HASH, input={"source_key": SOURCE_KEY, "ingest": {"working_wav": working_wav, "duration_ms": 2000}},
                    parameters={"demucs_model": "htdemucs"})


@pytest.fixture
def ingested(client, settings, fake_ingest):
    _, result = run("ingest", client, settings)
    return result.output["working_wav"]


def test_separate_uploads_four_stems(client, storage, settings, ingested, fake_separate):
    ctx, result = run("separate", client, settings, separate_job(ingested))
    assert set(result.output) == {"vocals", "drums", "bass", "other", "model"}
    assert result.output["model"] == "htdemucs"
    for name in ("vocals", "drums", "bass", "other"):
        asset = result.output[name]
        body = b"RIFF " + name.encode()
        assert asset == {"kind": f"stem_{name}", "storage_key": f"productions/{PROD}/working/separate/{SEP_HASH}/{name}.wav",
                         "mime": "audio/wav", "size_bytes": len(body), "sha256": sha(body)}
        assert storage.objects[asset["storage_key"]] == body
        assert asset in result.assets
    call = fake_separate.calls[0]
    assert call["model"] == "htdemucs" and call["cancel_event"] is ctx.lease_lost and call["timeout"] == settings.demucs_timeout
    assert list(settings.workspace_root.iterdir()) == []
    contract_json_dumps(result.output)


def test_separate_rerun_skips_demucs(client, storage, settings, ingested, fake_separate):
    _, first = run("separate", client, settings, separate_job(ingested))
    _, second = run("separate", client, settings, separate_job(ingested))
    assert len(fake_separate.calls) == 1
    assert second.output == first.output


def test_separate_rejects_working_wav_with_wrong_hash(client, storage, settings, ingested, fake_separate):
    storage.objects[ingested["storage_key"]] = b"other bytes"
    with pytest.raises(StageError) as info:
        run("separate", client, settings, separate_job(ingested))
    assert (info.value.code, info.value.retryable) == ("input_integrity", False)
    assert fake_separate.calls == []


@pytest.mark.parametrize("mutate", [
    lambda w: None,
    lambda w: {**w, "storage_key": "productions/" + "0" * 8 + "-0000-0000-0000-000000000000/working/ingest/x/working.wav"},
    lambda w: {**w, "storage_key": f"productions/{PROD}/working/../../sources/x"},
    lambda w: {**w, "sha256": "zz"},
])
def test_separate_rejects_invalid_input(client, settings, ingested, fake_separate, mutate):
    with pytest.raises(StageError) as info:
        run("separate", client, settings, separate_job(mutate(ingested)))
    assert (info.value.code, info.value.retryable) == ("invalid_input", False)


def test_separate_model_parameter_is_used(client, settings, ingested, fake_separate):
    job = separate_job(ingested)
    job = make_job("separate", input_hash=SEP_HASH, input=job.input, parameters={"demucs_model": "htdemucs_ft"})
    run("separate", client, settings, job)
    assert fake_separate.calls[0]["model"] == "htdemucs_ft"


# ---- registration ----


def test_default_handlers_register_pipeline_and_render_stages():
    kinds = ["ingest", "render_package", "render_preview", "separate", "transcribe_lyrics", "transcribe_score"]
    assert sorted(default_handlers()) == kinds
    assert Dispatcher(None, default_handlers()).supported_kinds == kinds


def test_settings_from_env():
    s = Settings.from_env({"MAX_DURATION_MS": "60000", "MAX_SOURCE_BYTES": "1000", "DEMUCS_MODEL": "htdemucs_ft",
                           "KARAOKE_FFMPEG_TIMEOUT_S": "30", "KARAOKE_DEMUCS_TIMEOUT_S": "90"})
    assert (s.max_duration_ms, s.max_source_bytes, s.demucs_model, s.ffmpeg_timeout, s.demucs_timeout) == (60000, 1000, "htdemucs_ft", 30.0, 90.0)
    with pytest.raises(SystemExit):
        Settings.from_env({"MAX_DURATION_MS": "-1"})


def test_settings_whisper_from_env():
    s = Settings.from_env({"WHISPER_MODEL": "tiny", "KARAOKE_WHISPER_CPU_THREADS": "3", "KARAOKE_WHISPER_TIMEOUT_S": "120"})
    assert (s.whisper_model, s.whisper_cpu_threads, s.whisper_timeout) == ("tiny", 3, 120.0)
    assert Settings().whisper_model == "small" and Settings().whisper_cpu_threads >= 1
    for env in ({"KARAOKE_WHISPER_CPU_THREADS": "0"}, {"KARAOKE_WHISPER_CPU_THREADS": "1.5"}, {"WHISPER_MODEL": "../x"},
                {"KARAOKE_WHISPER_TIMEOUT_S": "-5"}):
        with pytest.raises(SystemExit):
            Settings.from_env(env)


# ---- transcribe_lyrics ----

LYR_HASH = "ef" * 32


class FakeWord:
    def __init__(self, word, start, end, probability):
        self.word, self.start, self.end, self.probability = word, start, end, probability


class FakeSegment:
    def __init__(self, text, start, end, words):
        self.text, self.start, self.end, self.words = text, start, end, words


class FakeInfo:
    def __init__(self, language):
        self.language = language


class FakeTranscriber:
    def __init__(self, language="ru", segments=None):
        self.language = language
        self.segments = segments if segments is not None else [
            FakeSegment(" Привет мир", 0.1, 0.9, [FakeWord(" Привет", 0.1, 0.5, 0.9), FakeWord(" мир", 0.5, 0.9, 0.05)])]
        self.calls = []

    def transcribe(self, audio, *, model, language=None, cancel_event=None, timeout=3600.0):
        from karaoke_worker.adapters.whisper import Transcription
        self.calls.append(dict(bytes=Path(audio).read_bytes(), model=model, language=language, cancel_event=cancel_event, timeout=timeout))
        detected = language or self.language
        return Transcription(info=FakeInfo(detected), segments=list(self.segments), model=model, language=detected)


@pytest.fixture
def separated(client, settings, ingested, fake_separate):
    _, result = run("separate", client, settings, separate_job(ingested))
    return ingested, result.output


def lyrics_job(separated, parameters=None, duration_ms=2000):
    wav, sep = separated
    return make_job("transcribe_lyrics", input_hash=LYR_HASH,
                    input={"source_key": SOURCE_KEY, "ingest": {"working_wav": wav, "duration_ms": duration_ms}, "separate": sep},
                    parameters=parameters if parameters is not None else {"demucs_model": "htdemucs", "whisper_model": "small"})


def test_transcribe_lyrics_uses_vocals_and_uploads_utf8_lyrics(client, storage, settings, separated):
    from karaoke_worker.domain import validate_lyrics
    fake = FakeTranscriber()
    ctx, result = run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=fake)
    call = fake.calls[0]
    assert call["bytes"] == b"RIFF vocals"
    assert call["model"] == "small" and call["cancel_event"] is ctx.lease_lost and call["timeout"] == settings.whisper_timeout

    key = f"productions/{PROD}/working/transcribe_lyrics/{LYR_HASH}/lyrics.json"
    body = storage.objects[key]
    doc = json.loads(body.decode("utf-8"))
    validate_lyrics(doc)
    assert "Привет мир".encode("utf-8") in body
    assert doc["language"] == "ru" and doc["duration_ms"] == 2000 and doc["lines"][0]["text"] == "Привет мир"
    asset = {"kind": "lyrics", "storage_key": key, "mime": "application/json", "size_bytes": len(body), "sha256": sha(body)}
    assert result.output["lyrics"] == asset and asset in result.assets
    assert result.output["language"] == "ru" and result.output["line_count"] == 1 and result.output["model"] == "small"
    assert [w["code"] for w in result.output["warnings"]] == ["low_confidence"]
    assert result.warnings == result.output["warnings"]
    assert any(asset in cp["assets"] for cp in storage.checkpoints)
    assert list(settings.workspace_root.iterdir()) == []
    contract_json_dumps(result.output)


def test_transcribe_lyrics_line_ids_derive_from_input_hash(client, storage, settings, separated):
    from karaoke_worker.lyrics import line_id
    run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=FakeTranscriber())
    doc = json.loads(storage.objects[f"productions/{PROD}/working/transcribe_lyrics/{LYR_HASH}/lyrics.json"])
    assert doc["lines"][0]["id"] == line_id(LYR_HASH, 0)


def test_transcribe_lyrics_english(client, storage, settings, separated):
    fake = FakeTranscriber("en", [FakeSegment("Hello", 0.0, 0.5, [FakeWord("Hello", 0.0, 0.5, 0.9)])])
    _, result = run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=fake)
    assert result.output["language"] == "en" and result.output["warnings"] == [] and result.warnings == []


def test_transcribe_lyrics_model_from_job_parameter_else_settings(client, settings, separated):
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters={"whisper_model": "tiny"}), transcriber=fake)
    assert fake.calls[0]["model"] == "tiny"
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, Settings(workspace_root=settings.workspace_root, whisper_model="base"),
        make_job("transcribe_lyrics", input_hash="12" * 32, input=lyrics_job(separated).input, parameters={}), transcriber=fake)
    assert fake.calls[0]["model"] == "base"


def test_transcribe_lyrics_rerun_reuses_without_model(client, storage, settings, separated):
    fake = FakeTranscriber()
    params = {"whisper_model": "small", "language": "ru"}
    _, first = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=params), transcriber=fake)
    puts = len(storage.puts)
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=params), transcriber=fake)
    assert len(fake.calls) == 1
    assert second.output == first.output and second.warnings == first.warnings and second.warnings
    assert len(storage.puts) == puts


def test_transcribe_lyrics_rejects_vocals_with_wrong_hash(client, storage, settings, separated):
    storage.objects[separated[1]["vocals"]["storage_key"]] = b"tampered"
    fake = FakeTranscriber()
    with pytest.raises(StageError) as info:
        run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=fake)
    assert (info.value.code, info.value.retryable) == ("input_integrity", False)
    assert fake.calls == []


@pytest.mark.parametrize("mutate", [
    lambda inp: {**inp, "separate": {}},
    lambda inp: {**inp, "separate": {**inp["separate"], "vocals": {**inp["separate"]["vocals"], "storage_key": f"sources/{PROD}/x"}}},
    lambda inp: {**inp, "ingest": {**inp["ingest"], "duration_ms": 0}},
    lambda inp: {**inp, "ingest": {**inp["ingest"], "duration_ms": "2000"}},
    lambda inp: {k: v for k, v in inp.items() if k != "ingest"},
])
def test_transcribe_lyrics_rejects_invalid_input(client, settings, separated, mutate):
    job = lyrics_job(separated)
    job = make_job("transcribe_lyrics", input_hash=LYR_HASH, input=mutate(job.input), parameters=job.parameters)
    fake = FakeTranscriber()
    with pytest.raises(StageError) as info:
        run("transcribe_lyrics", client, settings, job, transcriber=fake)
    assert (info.value.code, info.value.retryable) == ("invalid_input", False)
    assert fake.calls == []


def test_transcribe_lyrics_rejects_invalid_model_parameter(client, settings, separated):
    fake = FakeTranscriber()
    with pytest.raises(StageError) as info:
        run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters={"whisper_model": "../evil"}), transcriber=fake)
    assert (info.value.code, info.value.retryable) == ("invalid_parameter", False)
    assert fake.calls == []


def test_transcribe_lyrics_unsupported_language_fails_without_upload(client, storage, settings, separated):
    with pytest.raises(StageError) as info:
        run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=FakeTranscriber("de"))
    assert (info.value.code, info.value.retryable) == ("unsupported_language", False)
    assert not any("/transcribe_lyrics/" in k for k in storage.puts)


def test_make_handlers_shares_one_lazy_transcriber(monkeypatch, settings):
    created = []

    class Spy:
        def __init__(self, cpu_threads, factory=None):
            created.append(cpu_threads)

    monkeypatch.setattr("karaoke_worker.adapters.whisper.WhisperTranscriber", Spy)
    handlers = pipeline.make_handlers(Settings(workspace_root=settings.workspace_root, whisper_cpu_threads=2))
    assert created == [2] and "transcribe_lyrics" in handlers


def test_transcribe_lyrics_auto_detects_without_language_parameter(client, settings, separated):
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, settings, lyrics_job(separated), transcriber=fake)
    assert fake.calls[0]["language"] is None


@pytest.mark.parametrize("language", ["ru", "en"])
def test_transcribe_lyrics_passes_production_language(client, storage, settings, separated, language):
    fake = FakeTranscriber("de")  # what auto-detection would have said
    _, result = run("transcribe_lyrics", client, settings,
                    lyrics_job(separated, parameters={"whisper_model": "small", "language": language}), transcriber=fake)
    assert fake.calls[0]["language"] == language
    assert result.output["language"] == language
    assert json.loads(storage.objects[result.output["lyrics"]["storage_key"]])["language"] == language


@pytest.mark.parametrize("language,code", [("de", "unsupported_language"), ("ru-RU", "invalid_parameter"), (7, "invalid_parameter")])
def test_transcribe_lyrics_rejects_invalid_language_parameter(client, settings, separated, language, code):
    fake = FakeTranscriber()
    with pytest.raises(StageError) as info:
        run("transcribe_lyrics", client, settings,
            lyrics_job(separated, parameters={"whisper_model": "small", "language": language}), transcriber=fake)
    assert (info.value.code, info.value.retryable) == (code, False)
    assert fake.calls == []


# ---- parameter-sensitive reuse ----


def _lyrics_params(language=None, model="small"):
    params = {"demucs_model": "htdemucs", "whisper_model": model}
    if language is not None:
        params["language"] = language
    return params


def test_lyrics_reuse_requires_same_language(client, storage, settings, separated):
    fake = FakeTranscriber("en")
    _, first = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("en")), transcriber=fake)
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    assert [c["language"] for c in fake.calls] == ["en", "ru"]
    assert first.output["language"] == "en" and second.output["language"] == "ru"
    doc = json.loads(storage.objects[second.output["lyrics"]["storage_key"]])
    assert doc["language"] == "ru"
    manifest = json.loads(storage.objects[f"productions/{PROD}/working/transcribe_lyrics/{LYR_HASH}/stage.json"])
    assert manifest["output"]["language"] == "ru"


def test_lyrics_reuse_requires_same_model(client, settings, separated):
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru", "tiny")), transcriber=fake)
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru", "small")), transcriber=fake)
    assert [c["model"] for c in fake.calls] == ["tiny", "small"]
    assert second.output["model"] == "small"


def test_lyrics_reuse_with_same_parameters_skips_model_and_keeps_warnings(client, settings, separated):
    fake = FakeTranscriber()
    _, first = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    assert len(fake.calls) == 1
    assert second.output == first.output and second.warnings == first.warnings and second.warnings


@pytest.mark.parametrize("field", ["language", "model"])
def test_lyrics_manifest_missing_parameter_field_recomputes(client, storage, settings, separated, field):
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    key = f"productions/{PROD}/working/transcribe_lyrics/{LYR_HASH}/stage.json"
    manifest = json.loads(storage.objects[key])
    del manifest["output"][field]
    storage.objects[key] = json.dumps(manifest).encode()
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    assert len(fake.calls) == 2
    assert second.output["language"] == "ru" and second.output["model"] == "small"


def test_separate_reuse_requires_same_model(client, settings, ingested, fake_separate):
    run("separate", client, settings, separate_job(ingested))
    job = make_job("separate", input_hash=SEP_HASH, input=separate_job(ingested).input, parameters={"demucs_model": "htdemucs_ft"})
    _, second = run("separate", client, settings, job)
    assert [c["model"] for c in fake_separate.calls] == ["htdemucs", "htdemucs_ft"]
    assert second.output["model"] == "htdemucs_ft"


def test_separate_manifest_missing_model_recomputes(client, storage, settings, ingested, fake_separate):
    run("separate", client, settings, separate_job(ingested))
    key = f"productions/{PROD}/working/separate/{SEP_HASH}/stage.json"
    manifest = json.loads(storage.objects[key])
    del manifest["output"]["model"]
    storage.objects[key] = json.dumps(manifest).encode()
    run("separate", client, settings, separate_job(ingested))
    assert len(fake_separate.calls) == 2


def test_auto_language_never_reuses_explicit_language_result(client, storage, settings, separated):
    fake = FakeTranscriber("en")
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params("ru")), transcriber=fake)
    _, second = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params(None)), transcriber=fake)
    assert [c["language"] for c in fake.calls] == ["ru", None]
    assert second.output["language"] == "en"
    assert json.loads(storage.objects[second.output["lyrics"]["storage_key"]])["language"] == "en"


def test_auto_language_always_recomputes(client, settings, separated):
    fake = FakeTranscriber()
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params(None)), transcriber=fake)
    run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=_lyrics_params(None)), transcriber=fake)
    assert len(fake.calls) == 2


def _reported_codes(checkpoints, result):
    """Every warning code the API receives for one run: checkpoints plus completion."""
    return [w["code"] for cp in checkpoints for w in cp["warnings"]] + [w["code"] for w in result.warnings]


def test_asr_warnings_are_reported_once_for_fresh_and_reused_runs(client, storage, settings, separated):
    fake = FakeTranscriber()  # yields low_confidence
    params = {"whisper_model": "small", "language": "ru"}
    before = len(storage.checkpoints)
    _, fresh = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=params), transcriber=fake)
    assert _reported_codes(storage.checkpoints[before:], fresh) == ["low_confidence"]
    before = len(storage.checkpoints)
    _, reused = run("transcribe_lyrics", client, settings, lyrics_job(separated, parameters=params), transcriber=fake)
    assert len(fake.calls) == 1
    assert _reported_codes(storage.checkpoints[before:], reused) == ["low_confidence"]


# ---- transcribe_score ----

SCORE_HASH = "a1" * 32
BP_NOTES = {
    b"RIFF bass": [{"pitch": 40, "start_ms": 0, "duration_ms": 500, "velocity": 90}],
    b"RIFF other": [{"pitch": 64, "start_ms": 250, "duration_ms": 250, "velocity": 70},
                    {"pitch": 60, "start_ms": 0, "duration_ms": 1000, "velocity": 60}],
    b"RIFF vocals": [{"pitch": 72, "start_ms": 100, "duration_ms": 900, "velocity": 80}],
}


class FakeBasicPitch:
    def __init__(self, notes=None, warnings=None):
        self.notes = BP_NOTES if notes is None else notes
        self.warnings = warnings or {}
        self.calls = []

    def __call__(self, stem, out_dir, *, duration_ms, timeout, cancel_event):
        data = Path(stem).read_bytes()
        assert not Path(out_dir).exists() or not any(Path(out_dir).iterdir())
        self.calls.append(dict(bytes=data, out_dir=Path(out_dir), duration_ms=duration_ms, timeout=timeout, cancel_event=cancel_event))
        return [dict(n) for n in self.notes.get(data, [])], list(self.warnings.get(data, []))


class FakeRhythm:
    def __init__(self, bpm=128.0, tempo_warnings=(), drums=None):
        self.bpm, self.tempo_warnings = bpm, list(tempo_warnings)
        self.drums = [{"pitch": 36, "start_ms": 0, "duration_ms": 80, "velocity": 127}] if drums is None else drums
        self.tempo_calls, self.drum_calls = [], []

    def estimate_tempo(self, path):
        self.tempo_calls.append(Path(path).read_bytes())
        return self.bpm, list(self.tempo_warnings)

    def drum_notes(self, path, *, duration_ms):
        self.drum_calls.append((Path(path).read_bytes(), duration_ms))
        return [dict(n) for n in self.drums]


class FakeMRMT3:
    def __init__(self):
        self.calls = []
        self.midi_bytes = None

    def transcribe(self, working, out_dir, cache_dir, **kwargs):
        out_dir = Path(out_dir)
        self.calls.append((Path(working).read_bytes(), out_dir, Path(cache_dir), kwargs))
        out_dir.mkdir(parents=True)
        note = SimpleNamespace(pitch=40, start_time=0, end_time=0.5, velocity=90, program=33, is_drum=False)
        midi = out_dir / "mr_mt3.mid"
        midi.write_bytes(note_sequence_to_midi_bytes(SimpleNamespace(notes=[note])))
        self.midi_bytes = midi.read_bytes()
        return mr_mt3.TranscriptionResult(midi, {**mr_mt3.provenance(), "invalid_events": 0, "dropped_events": 0,
                                                  "peak_rss_bytes": 1024, "elapsed_ms": 100})


@pytest.fixture
def fake_mr_mt3(monkeypatch):
    fake = FakeMRMT3()
    monkeypatch.setattr(mr_mt3, "transcribe", fake.transcribe)
    monkeypatch.setattr(mr_mt3, "version", lambda: "0.1.0")
    return fake


@pytest.fixture
def fake_bp(monkeypatch):
    f = FakeBasicPitch()
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.transcribe_notes", f)
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: "0.4.0")
    return f


@pytest.fixture
def fake_rhythm(monkeypatch):
    f = FakeRhythm()
    monkeypatch.setattr("karaoke_worker.adapters.rhythm.estimate_tempo", f.estimate_tempo)
    monkeypatch.setattr("karaoke_worker.adapters.rhythm.drum_notes", f.drum_notes)
    return f


def score_job(separated, duration_ms=2000, input_hash=SCORE_HASH, parameters=None):
    wav, sep = separated
    lyrics_out = {"lyrics": {"kind": "lyrics", "storage_key": f"productions/{PROD}/working/transcribe_lyrics/{LYR_HASH}/lyrics.json",
                             "mime": "application/json", "size_bytes": 2, "sha256": "0" * 64}, "language": "ru"}
    return make_job("transcribe_score", input_hash=input_hash,
                    input={"source_key": SOURCE_KEY, "ingest": {"working_wav": wav, "duration_ms": duration_ms}, "separate": sep,
                           "transcribe_lyrics": lyrics_out},
                    parameters=parameters if parameters is not None else {"demucs_model": "htdemucs", "whisper_model": "small"})


def test_mr_mt3_uses_full_mix_only_vocal_basic_pitch_and_uploads_raw_midi(client, storage, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3):
    job = score_job(separated, parameters={"score_transcriber": "mr_mt3"})
    ctx, result = run("transcribe_score", client, settings, job)

    assert [call["bytes"] for call in fake_bp.calls] == [b"RIFF vocals"]
    vocal_call = fake_bp.calls[0]
    assert vocal_call["out_dir"].name == "vocals" and vocal_call["duration_ms"] == 2000
    assert vocal_call["timeout"] == settings.basic_pitch_timeout and vocal_call["cancel_event"] is ctx.lease_lost
    assert fake_rhythm.tempo_calls == [b"RIFF normalized"] and fake_rhythm.drum_calls == []

    working, out_dir, cache_dir, kwargs = fake_mr_mt3.calls[0]
    assert working == b"RIFF normalized" and out_dir.name == "mr_mt3"
    assert cache_dir == settings.mr_mt3_cache_dir
    assert kwargs["timeout"] == settings.mr_mt3_timeout
    assert kwargs["download_timeout"] == settings.mr_mt3_download_timeout
    assert kwargs["cancel_event"] is ctx.lease_lost

    assert result.output["score_transcriber"] == "mr_mt3"
    assert result.output["model"] == {
        "basic_pitch": "0.4.0", "librosa": pipeline.rhythm_version(), "other_program": 0, "score_builder": 2,
        **mr_mt3.provenance(),
    }
    assert result.output["model"]["checkpoint_sha256"] == mr_mt3.CHECKPOINT_SHA256
    assert result.output["resources"] == {"peak_rss_bytes": 1024, "elapsed_ms": 100}
    raw = result.output["model_midi"]
    assert raw["kind"] == "transcriber_midi" and raw["mime"] == "audio/midi"
    assert raw["storage_key"].endswith("/mr_mt3.mid")
    assert storage.objects[raw["storage_key"]] == fake_mr_mt3.midi_bytes
    assert result.assets.count(raw) == 1
    assert any(cp["progress"] == 75 and raw in cp["assets"] for cp in storage.checkpoints)

    score = json.loads(storage.objects[result.output["score"]["storage_key"]])
    assert 33 in [track["program"] for track in score["tracks"]]
    assert result.output["note_count"] == 2
    contract_json_dumps(result.output)


def test_legacy_job_without_transcriber_remains_basic_pitch(client, settings, separated, fake_bp, fake_rhythm):
    _, result = run("transcribe_score", client, settings, score_job(separated))
    assert result.output["score_transcriber"] == "basic_pitch"
    assert len(fake_bp.calls) == 3
    assert fake_rhythm.drum_calls == [(b"RIFF drums", 2000)]


def test_score_reuse_separates_model_and_checkpoint(client, storage, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3, monkeypatch):
    job = score_job(separated, parameters={"score_transcriber": "mr_mt3"})
    _, first = run("transcribe_score", client, settings, job)
    assert pipeline._score_expect(job, settings) == {"score_transcriber": "mr_mt3", "model": first.output["model"]}
    run("transcribe_score", client, settings, job)
    assert len(fake_mr_mt3.calls) == 1 and len(fake_bp.calls) == 1

    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", "e" * 64)
    _, changed = run("transcribe_score", client, settings, job)
    assert len(fake_mr_mt3.calls) == 2 and len(fake_bp.calls) == 2
    assert changed.output["model"]["checkpoint_sha256"] == "e" * 64


def test_score_transcriber_settings_and_timeouts_are_validated(tmp_path):
    configured = Settings.from_env({"SCORE_TRANSCRIBER": "mr_mt3", "KARAOKE_MR_MT3_TIMEOUT_S": "90",
                                    "KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S": "20", "KARAOKE_MR_MT3_CACHE_DIR": str(tmp_path)})
    assert configured.score_transcriber == "mr_mt3"
    assert configured.mr_mt3_timeout == 90.0 and configured.mr_mt3_download_timeout == 20.0
    assert configured.mr_mt3_cache_dir == tmp_path
    assert Settings().score_transcriber == "basic_pitch"
    for env in ({"SCORE_TRANSCRIBER": "auto"}, {"KARAOKE_MR_MT3_TIMEOUT_S": "0"},
                {"KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S": "-1"}):
        with pytest.raises(SystemExit):
            Settings.from_env(env)


@pytest.mark.parametrize("name", ["KARAOKE_MR_MT3_TIMEOUT_S", "KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S"])
@pytest.mark.parametrize("value", ["nan", "inf", "-inf"])
def test_mr_mt3_timeouts_must_be_finite(name, value):
    with pytest.raises(SystemExit):
        Settings.from_env({name: value})


def test_transcribe_score_rejects_invalid_job_transcriber(client, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3):
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, score_job(separated, parameters={"score_transcriber": "auto"}))
    assert (info.value.code, info.value.retryable) == ("invalid_parameter", False)
    assert fake_bp.calls == [] and fake_mr_mt3.calls == [] and fake_rhythm.drum_calls == []


def test_explicit_basic_pitch_ignores_worker_default(client, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3):
    import dataclasses
    configured = dataclasses.replace(settings, score_transcriber="mr_mt3")
    _, result = run("transcribe_score", client, configured,
                    score_job(separated, parameters={"score_transcriber": "basic_pitch"}))
    assert result.output["score_transcriber"] == "basic_pitch"
    assert len(fake_bp.calls) == 3 and fake_mr_mt3.calls == []
    assert fake_rhythm.drum_calls == [(b"RIFF drums", 2000)]


def test_mr_mt3_stage_error_has_no_basic_pitch_or_drum_fallback(client, storage, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3, monkeypatch):
    def failed(*args, **kwargs):
        raise StageError("transcription_failed", "MR-MT3 failed", False)

    monkeypatch.setattr(mr_mt3, "transcribe", failed)
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, score_job(separated, parameters={"score_transcriber": "mr_mt3"}))
    assert (info.value.code, info.value.retryable) == ("transcription_failed", False)
    assert fake_bp.calls == [] and fake_rhythm.drum_calls == []
    assert not any("transcribe_score" in key for key in storage.puts)


def test_mr_mt3_rejected_decoder_events_add_warning(client, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3, monkeypatch):
    def rejected(*args, **kwargs):
        result = fake_mr_mt3.transcribe(*args, **kwargs)
        result.metadata["invalid_events"] = 1
        return result

    monkeypatch.setattr(mr_mt3, "transcribe", rejected)
    _, result = run("transcribe_score", client, settings, score_job(separated, parameters={"score_transcriber": "mr_mt3"}))
    assert {"code": "model_events_rejected",
            "message": "MR-MT3 decoder rejected invalid or dropped events"} in result.warnings


def test_mr_mt3_score_contract_value_error_is_nonretryable(client, settings, separated, fake_bp, fake_rhythm, fake_mr_mt3, monkeypatch):
    def invalid_score(**kwargs):
        raise ValueError("invalid score")

    monkeypatch.setattr("karaoke_worker.score.model_draft.build_model_score", invalid_score)
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, score_job(separated, parameters={"score_transcriber": "mr_mt3"}))
    assert (info.value.code, info.value.retryable) == ("invalid_output", False)
    assert info.value.message == "The MR-MT3 score does not satisfy the score contract"
    assert [call["bytes"] for call in fake_bp.calls] == [b"RIFF vocals"]


def test_transcribe_score_builds_score_and_uploads_three_exports(client, storage, settings, separated, fake_bp, fake_rhythm):
    from karaoke_worker.domain import validate_score
    before = len(storage.checkpoints)
    ctx, result = run("transcribe_score", client, settings, score_job(separated))

    assert sorted(c["bytes"] for c in fake_bp.calls) == [b"RIFF bass", b"RIFF other", b"RIFF vocals"]
    assert all(c["duration_ms"] == 2000 and c["cancel_event"] is ctx.lease_lost and c["timeout"] == settings.basic_pitch_timeout
               for c in fake_bp.calls)
    assert len({c["out_dir"] for c in fake_bp.calls}) == 3
    assert fake_rhythm.tempo_calls == [b"RIFF normalized"] and fake_rhythm.drum_calls == [(b"RIFF drums", 2000)]

    prefix = f"productions/{PROD}/working/transcribe_score/{SCORE_HASH}/"
    expected = {"score": ("score.json", "application/json"), "midi": ("score.mid", "audio/midi"),
                "musicxml": ("score.musicxml", "application/vnd.recordare.musicxml+xml")}
    for kind, (name, mime) in expected.items():
        body = storage.objects[prefix + name]
        asset = {"kind": kind, "storage_key": prefix + name, "mime": mime, "size_bytes": len(body), "sha256": sha(body)}
        assert result.output[kind] == asset and asset in result.assets

    score = json.loads(storage.objects[prefix + "score.json"].decode("utf-8"))
    validate_score(score)
    assert score["duration_ms"] == 2000 and score["tempos"] == [{"time_ms": 0, "bpm": 128.0}]
    names = [(t["name"], t["muted"], len(t["notes"])) for t in score["tracks"]]
    assert names == [("Bass", False, 1), ("Other", False, 2), ("Drums", False, 1), ("Vocal melody (reference)", True, 1)]
    assert result.output["tempo_bpm"] == 128.0 and result.output["track_count"] == 4 and result.output["note_count"] == 5
    assert result.output["model"] == {"basic_pitch": "0.4.0", "other_program": 0, "score_builder": 2,
                                      "librosa": pipeline.rhythm_version()}
    assert result.output["score_transcriber"] == "basic_pitch"
    assert result.output["resources"]["peak_rss_bytes"] is None
    assert isinstance(result.output["resources"]["elapsed_ms"], int) and result.output["resources"]["elapsed_ms"] >= 0
    assert result.output["warnings"] == [] and result.warnings == []
    assert all(cp["warnings"] == [] for cp in storage.checkpoints[before:])
    assert any(result.output["score"] in cp["assets"] for cp in storage.checkpoints[before:])
    assert list(settings.workspace_root.iterdir()) == []
    contract_json_dumps(result.output)


def test_transcribe_score_ids_derive_from_input_hash(client, storage, settings, separated, fake_bp, fake_rhythm):
    from karaoke_worker.score.builder import note_id, track_id
    run("transcribe_score", client, settings, score_job(separated))
    score = json.loads(storage.objects[f"productions/{PROD}/working/transcribe_score/{SCORE_HASH}/score.json"])
    assert score["tracks"][0]["id"] == track_id(SCORE_HASH, "bass")
    assert score["tracks"][1]["notes"][0]["id"] == note_id(SCORE_HASH, "other", 0)
    assert score["tracks"][1]["notes"][0]["pitch"] == 60  # sorted by start before ids


def test_transcribe_score_other_program_setting(client, storage, settings, separated, fake_bp, fake_rhythm):
    import dataclasses
    run("transcribe_score", client, dataclasses.replace(settings, other_program=48), score_job(separated))
    score = json.loads(storage.objects[f"productions/{PROD}/working/transcribe_score/{SCORE_HASH}/score.json"])
    assert score["tracks"][1]["program"] == 48


def test_empty_transcription_is_a_valid_draft_with_warnings(client, storage, settings, separated, monkeypatch, fake_rhythm):
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.transcribe_notes", FakeBasicPitch(notes={}))
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: "0.4.0")
    fake_rhythm.drums = []
    fake_rhythm.tempo_warnings = [{"code": "tempo_default", "message": "No usable tempo"}]
    _, result = run("transcribe_score", client, settings, score_job(separated))
    assert result.output["note_count"] == 0 and result.output["track_count"] == 4
    assert [w["code"] for w in result.warnings] == ["tempo_default"] + ["notes_empty"] * 4
    assert result.output["warnings"] == result.warnings


def test_adapter_warnings_are_reported_once_for_fresh_and_reused_runs(client, storage, settings, separated, monkeypatch, fake_rhythm):
    fake = FakeBasicPitch(warnings={b"RIFF bass": [{"code": "notes_rejected", "message": "1 note dropped"}]})
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.transcribe_notes", fake)
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: "0.4.0")
    before = len(storage.checkpoints)
    _, fresh = run("transcribe_score", client, settings, score_job(separated))
    assert _reported_codes(storage.checkpoints[before:], fresh) == ["notes_rejected"]
    before = len(storage.checkpoints)
    _, reused = run("transcribe_score", client, settings, score_job(separated))
    assert len(fake.calls) == 3  # no new Basic Pitch runs
    assert _reported_codes(storage.checkpoints[before:], reused) == ["notes_rejected"]
    assert reused.output == fresh.output


def test_score_reuse_requires_same_basic_pitch_version_and_program(client, storage, settings, separated, fake_bp, fake_rhythm, monkeypatch):
    import dataclasses
    run("transcribe_score", client, settings, score_job(separated))
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: "0.4.1")
    run("transcribe_score", client, settings, score_job(separated))
    assert len(fake_bp.calls) == 6
    run("transcribe_score", client, dataclasses.replace(settings, other_program=5), score_job(separated))
    assert len(fake_bp.calls) == 9
    run("transcribe_score", client, dataclasses.replace(settings, other_program=5), score_job(separated))
    assert len(fake_bp.calls) == 9


def test_score_reuse_rejects_tampered_artifact(client, storage, settings, separated, fake_bp, fake_rhythm):
    run("transcribe_score", client, settings, score_job(separated))
    storage.objects[f"productions/{PROD}/working/transcribe_score/{SCORE_HASH}/score.mid"] = b"tampered"
    run("transcribe_score", client, settings, score_job(separated))
    assert len(fake_bp.calls) == 6


def test_score_never_reuses_without_basic_pitch(client, storage, settings, separated, fake_bp, fake_rhythm, monkeypatch):
    run("transcribe_score", client, settings, score_job(separated))
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: None)
    run("transcribe_score", client, settings, score_job(separated))
    assert len(fake_bp.calls) == 6


def test_transcribe_score_rejects_stem_with_wrong_hash(client, storage, settings, separated, fake_bp, fake_rhythm):
    _, sep = separated
    storage.objects[sep["bass"]["storage_key"]] = b"changed"
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, score_job(separated))
    assert info.value.code == "input_integrity" and fake_bp.calls == []
    assert not any("transcribe_score" in k for k in storage.puts)


@pytest.mark.parametrize("mutate", [
    lambda i: i["separate"].pop("other"),
    lambda i: i["separate"].pop("drums"),
    lambda i: i["ingest"].pop("working_wav"),
    lambda i: i["ingest"].update(duration_ms=0),
    lambda i: i["ingest"].update(duration_ms=True),
    lambda i: i["separate"].update(bass=dict(i["separate"]["bass"], storage_key=f"productions/{PROD}/../x/bass.wav")),
    lambda i: i["separate"].update(vocals=dict(i["separate"]["vocals"], storage_key="productions/00000000-0000-0000-0000-000000000000/working/x/vocals.wav")),
])
def test_transcribe_score_rejects_invalid_input(client, settings, separated, fake_bp, fake_rhythm, mutate):
    job = score_job(separated)
    job.input["separate"] = dict(job.input["separate"])
    job.input["ingest"] = dict(job.input["ingest"])
    mutate(job.input)
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, job)
    assert info.value.code == "invalid_input" and fake_bp.calls == []


def test_transcribe_score_propagates_basic_pitch_errors(client, storage, settings, separated, fake_rhythm, monkeypatch):
    def missing(*a, **k):
        raise StageError("tool_unavailable", "Basic Pitch is not installed", False)
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.transcribe_notes", missing)
    with pytest.raises(StageError) as info:
        run("transcribe_score", client, settings, score_job(separated))
    assert info.value.code == "tool_unavailable"
    assert list(settings.workspace_root.iterdir()) == []


def test_lost_lease_stops_score_before_upload(client, storage, settings, separated, fake_rhythm, monkeypatch):
    handler = pipeline.make_handlers(settings, transcriber=object())["transcribe_score"]
    ctx = JobContext(job=score_job(separated), client=client)

    def lose(*a, **k):
        ctx.lease_lost.set()
        return [], []
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.transcribe_notes", lose)
    monkeypatch.setattr("karaoke_worker.adapters.basic_pitch.version", lambda: "0.4.0")
    with pytest.raises(LeaseLost):
        handler(ctx)
    assert not any("transcribe_score" in k for k in storage.puts)


def test_settings_score_from_env():
    s = Settings.from_env({"KARAOKE_OTHER_PROGRAM": "48", "KARAOKE_BASIC_PITCH_TIMEOUT_S": "60"})
    assert (s.other_program, s.basic_pitch_timeout) == (48, 60.0)
    assert Settings().other_program == 0
    for env in ({"KARAOKE_OTHER_PROGRAM": "128"}, {"KARAOKE_OTHER_PROGRAM": "-1"}, {"KARAOKE_OTHER_PROGRAM": "x"},
                {"KARAOKE_BASIC_PITCH_TIMEOUT_S": "0"}):
        with pytest.raises(SystemExit):
            Settings.from_env(env)


def test_separate_six_stem_model_uploads_six_stems(client, storage, settings, ingested, fake_separate):
    job = make_job("separate", input_hash="ce" * 32,
                   input={"source_key": SOURCE_KEY, "ingest": {"working_wav": ingested, "duration_ms": 2000}},
                   parameters={"demucs_model": "htdemucs_6s"})
    _, result = run("separate", client, settings, job)
    assert result.output["model"] == "htdemucs_6s"
    assert {k for k in result.output if k != "model"} == {"vocals", "drums", "bass", "other", "piano", "guitar"}


def test_separate_reuse_rejects_legacy_four_stem_output_of_the_six_stem_model(client, storage, settings, ingested, fake_separate):
    job = make_job("separate", input_hash="ce" * 32,
                   input={"source_key": SOURCE_KEY, "ingest": {"working_wav": ingested, "duration_ms": 2000}},
                   parameters={"demucs_model": "htdemucs_6s"})
    run("separate", client, settings, job)
    key = f"productions/{PROD}/working/separate/{'ce' * 32}/stage.json"
    manifest = json.loads(storage.objects[key])
    for name in ("piano", "guitar"):
        del manifest["output"][name]
    manifest["artifacts"] = [a for a in manifest["artifacts"] if not a["storage_key"].endswith(("piano.wav", "guitar.wav"))]
    storage.objects[key] = json.dumps(manifest).encode()
    _, result = run("separate", client, settings, job)
    assert len(fake_separate.calls) == 2
    assert {k for k in result.output if k != "model"} == set(demucs.SIX_STEMS)


# ---- transcribe_score: stem_ensemble ----

REAL_BEAT_TRACK = beat_this.track
ENSEMBLE_PARAMS = {"demucs_model": "htdemucs_6s", "whisper_model": "small", "score_transcriber": "stem_ensemble"}
ENSEMBLE_PITCH = {"bass": 40, "guitar": 64, "piano": 60, "other": 67, "vocals": 72}


@pytest.fixture
def separated6(client, settings, ingested, fake_separate):
    job = make_job("separate", input_hash="ce" * 32,
                   input={"source_key": SOURCE_KEY, "ingest": {"working_wav": ingested, "duration_ms": 2000}},
                   parameters={"demucs_model": "htdemucs_6s"})
    _, result = run("separate", client, settings, job)
    return ingested, result.output


@pytest.fixture
def fake_ensemble(monkeypatch):
    calls = {"bp": [], "beats": [], "drums": []}

    def transcribe(stem, out_dir, *, timeout, cancel_event, options=None):
        out_dir = Path(out_dir)
        out_dir.mkdir(parents=True)
        calls["bp"].append((Path(stem).read_bytes(), options, timeout, cancel_event))
        midi = out_dir / "x_basic_pitch.mid"
        midi.write_bytes(b"MThd" + Path(stem).read_bytes())
        return midi

    def read_notes(midi, *, duration_ms):
        name = Path(midi).read_bytes()[len(b"MThdRIFF "):].decode()
        return [{"pitch": ENSEMBLE_PITCH[name], "start_ms": 1020, "duration_ms": 300, "velocity": 90}], []

    def track(working, out_dir, cache_dir, **kwargs):
        calls["beats"].append((Path(working).read_bytes(), Path(cache_dir), kwargs))
        return beat_this.Beats([0, 500, 1000, 1500], [0])

    def drums(path, *, duration_ms):
        calls["drums"].append((Path(path).read_bytes(), duration_ms))
        return [{"pitch": 38, "start_ms": 510, "duration_ms": 80, "velocity": 100}]

    monkeypatch.setattr(basic_pitch, "transcribe", transcribe)
    monkeypatch.setattr(basic_pitch, "read_notes", read_notes)
    monkeypatch.setattr(basic_pitch, "version", lambda: "0.4.0")
    monkeypatch.setattr(basic_pitch, "executable", lambda: "/usr/bin/basic-pitch")
    monkeypatch.setattr(beat_this, "track", track)
    monkeypatch.setattr(beat_this, "version", lambda: "1.1.0")
    monkeypatch.setattr(drum_bands, "drum_notes", drums)
    return calls


def test_stem_ensemble_builds_six_tracks_on_the_beat_grid(client, storage, settings, separated6, fake_ensemble):
    ctx, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    out = result.output
    assert out["score_transcriber"] == "stem_ensemble" and out["track_count"] == 6
    score = json.loads(storage.objects[out["score"]["storage_key"]])
    by_name = {t["name"]: t for t in score["tracks"]}
    assert by_name["Guitar"]["notes"][0]["start_ms"] == 1000        # quantized (20 ms off a 125 ms step)
    assert by_name["Vocal melody (reference)"]["notes"][0]["start_ms"] == 1020  # vocals never quantized
    assert by_name["Drums"]["notes"][0]["start_ms"] == 500
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    assert out["tempo_bpm"] == 120.0
    assert {o.describe().get("maximum_frequency") for _, o, _, _ in fake_ensemble["bp"]} >= {400.0, 1400.0, 4200.0}
    assert [b for b, *_ in fake_ensemble["bp"]] == [b"RIFF " + n.encode() for n in pipeline.ENSEMBLE_STEMS]
    assert all(t == settings.basic_pitch_timeout and c is ctx.lease_lost for _, _, t, c in fake_ensemble["bp"])
    raw = sorted(a["storage_key"].rsplit("/", 1)[1] for a in result.assets if a["kind"] == "transcriber_midi")
    assert raw == ["bass.raw.mid", "guitar.raw.mid", "other.raw.mid", "piano.raw.mid", "vocals.raw.mid"]
    assert out["model"]["stem_presets"]["version"] == 1 and out["model"]["beat_this"]["checkpoint"] == "final0"
    assert out["model"]["drum_bands"] == drum_bands.describe() and out["model"]["beatgrid"] == beatgrid.describe()
    assert out["drum_onsets"] == 1 and out["quantized_notes"] == 4
    assert fake_ensemble["drums"] == [(b"RIFF drums", 2000)]
    working, cache_dir, kwargs = fake_ensemble["beats"][0]
    assert working == b"RIFF normalized" and cache_dir == settings.beat_this_cache_dir
    assert kwargs == {"duration_ms": 2000, "timeout": settings.beat_this_timeout,
                      "download_timeout": settings.beat_this_download_timeout, "cancel_event": ctx.lease_lost}
    assert isinstance(out["resources"]["elapsed_ms"], int) and out["resources"]["peak_rss_bytes"] is None
    assert storage.checkpoints[-1]["progress"] == 90
    raw_assets = [a for a in result.assets if a["kind"] == "transcriber_midi"]
    registered = [a for cp in storage.checkpoints for a in cp["assets"] if a["kind"] == "transcriber_midi"]
    assert registered == raw_assets  # each raw MIDI registered once, at its own stem checkpoint
    assert [cp["progress"] for cp in storage.checkpoints if any(a in raw_assets for a in cp["assets"])] == [25, 35, 45, 55, 65]
    assert list(settings.workspace_root.iterdir()) == []
    contract_json_dumps(out)


def test_stem_ensemble_model_has_flat_scalar_provenance_for_packages(client, settings, separated6, fake_ensemble):
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    model = result.output["model"]
    flat = {"beat_this_version": "1.1.0", "beat_this_checkpoint_sha256": beat_this.CHECKPOINT_SHA256,
            "stem_presets_version": stem_presets.STEM_PRESETS_VERSION, "drum_bands_version": drum_bands.VERSION,
            "beatgrid_version": beatgrid.VERSION}
    assert {k: model[k] for k in flat} == flat
    assert all(isinstance(model[k], (str, int)) and not isinstance(model[k], bool) for k in flat)


def test_stem_ensemble_requires_six_stem_demucs(client, settings, separated, fake_ensemble):
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings,
            score_job(separated, parameters={**ENSEMBLE_PARAMS, "demucs_model": "htdemucs"}))
    assert (err.value.code, err.value.retryable) == ("invalid_parameter", False)
    assert fake_ensemble["bp"] == [] and fake_ensemble["beats"] == []


def test_stem_ensemble_without_beats_uses_one_tempo_and_warns(client, storage, settings, separated6, fake_ensemble,
                                                              fake_rhythm, monkeypatch):
    monkeypatch.setattr(beat_this, "track", lambda *a, **k: beat_this.Beats([700], [700]))
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    score = json.loads(storage.objects[result.output["score"]["storage_key"]])
    assert score["tempos"] == [{"time_ms": 0, "bpm": 128.0}]
    assert "beats_insufficient" in [w["code"] for w in result.warnings]
    tracks = {t["name"]: t for t in score["tracks"]}
    assert tracks["Guitar"]["notes"][0]["start_ms"] == 1020 and tracks["Drums"]["notes"][0]["start_ms"] == 510
    assert fake_rhythm.tempo_calls == [b"RIFF normalized"] and result.output["quantized_notes"] == 0


@pytest.mark.parametrize("name", demucs.SIX_STEMS)
def test_stem_ensemble_missing_stem_is_stem_missing(client, settings, separated6, fake_ensemble, name):
    job = score_job(separated6, parameters=ENSEMBLE_PARAMS)
    job.input["separate"] = {k: v for k, v in job.input["separate"].items() if k != name}
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings, job)
    assert (err.value.code, err.value.retryable) == ("stem_missing", False)
    assert fake_ensemble["bp"] == [] and fake_ensemble["beats"] == []


def test_stem_ensemble_missing_working_audio_stays_invalid_input(client, settings, separated6, fake_ensemble):
    job = score_job(separated6, parameters=ENSEMBLE_PARAMS)
    job.input["ingest"] = {k: v for k, v in job.input["ingest"].items() if k != "working_wav"}
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings, job)
    assert err.value.code == "invalid_input"


@pytest.mark.parametrize("missing", ["version", "executable"])
def test_stem_ensemble_without_basic_pitch_fails_before_beat_tracking(client, settings, separated6, fake_ensemble,
                                                                     monkeypatch, missing):
    monkeypatch.setattr(basic_pitch, missing, lambda: None)
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    assert (err.value.code, err.value.retryable) == ("model_unavailable", False)
    assert fake_ensemble["beats"] == [] and fake_ensemble["bp"] == []


def test_classic_basic_pitch_ignores_six_stem_inputs(client, settings, separated6, fake_bp, fake_rhythm, fake_ensemble):
    _, result = run("transcribe_score", client, settings, score_job(separated6))
    assert result.output["score_transcriber"] == "basic_pitch" and result.output["track_count"] == 4
    assert len(fake_bp.calls) == 3 and fake_ensemble["bp"] == [] and fake_ensemble["beats"] == []
    assert fake_ensemble["drums"] == [] and "drum_onsets" not in result.output


def test_stem_ensemble_reuse_requires_same_presets_classifier_and_grid(client, settings, separated6, fake_ensemble,
                                                                      monkeypatch):
    job = score_job(separated6, parameters=ENSEMBLE_PARAMS)
    _, first = run("transcribe_score", client, settings, job)
    assert pipeline._score_expect(job, settings) == {"score_transcriber": "stem_ensemble", "model": first.output["model"]}
    _, again = run("transcribe_score", client, settings, job)
    assert len(fake_ensemble["beats"]) == 1 and again.output == first.output

    monkeypatch.setattr(stem_presets, "STEM_PRESETS_VERSION", 2)
    run("transcribe_score", client, settings, job)
    assert len(fake_ensemble["beats"]) == 2
    monkeypatch.setattr(drum_bands, "describe", lambda: {"version": 3})
    run("transcribe_score", client, settings, job)
    assert len(fake_ensemble["beats"]) == 3
    monkeypatch.setattr(beatgrid, "SNAP_FRACTION", 0.2)
    run("transcribe_score", client, settings, job)
    assert len(fake_ensemble["beats"]) == 4
    run("transcribe_score", client, settings, job)
    assert len(fake_ensemble["beats"]) == 4


def test_stem_ensemble_never_reuses_a_classic_result(client, settings, separated6, fake_bp, fake_rhythm, fake_ensemble):
    run("transcribe_score", client, settings,
        score_job(separated6, parameters={**ENSEMBLE_PARAMS, "score_transcriber": "basic_pitch"}))
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    assert result.output["score_transcriber"] == "stem_ensemble" and len(fake_ensemble["beats"]) == 1


def test_stem_ensemble_without_beat_this_fails_without_fallback(client, storage, settings, separated6, fake_bp,
                                                                fake_rhythm, fake_ensemble, monkeypatch):
    job = score_job(separated6, parameters=ENSEMBLE_PARAMS)
    run("transcribe_score", client, settings, job)
    puts = len(storage.puts)
    monkeypatch.setattr(beat_this, "track", REAL_BEAT_TRACK)
    monkeypatch.setattr(beat_this, "version", lambda: None)
    assert pipeline._score_expect(job, settings) is None  # never reuses without the pinned package
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings, job)
    assert (err.value.code, err.value.retryable) == ("model_unavailable", False)
    assert len(fake_ensemble["bp"]) == 5 and fake_bp.calls == [] and fake_rhythm.drum_calls == []
    assert len(storage.puts) == puts


def test_stem_ensemble_propagates_beat_tracking_errors(client, settings, separated6, fake_ensemble, monkeypatch):
    def failed(*a, **k):
        raise StageError("model_integrity", "checkpoint mismatch", False)
    monkeypatch.setattr(beat_this, "track", failed)
    with pytest.raises(StageError) as err:
        run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    assert err.value.code == "model_integrity" and fake_ensemble["bp"] == []


def test_stem_ensemble_warnings_keep_one_stem_prefix(client, settings, separated6, fake_ensemble, monkeypatch):
    def read_notes(midi, *, duration_ms):
        name = Path(midi).read_bytes()[len(b"MThdRIFF "):].decode()
        if name == "other":  # the other preset drops velocities under 25
            return [{"pitch": 67, "start_ms": 1020, "duration_ms": 300, "velocity": 10}], []
        return [], ([{"code": "notes_rejected", "message": "1 note dropped"}] if name == "guitar" else [])
    monkeypatch.setattr(basic_pitch, "read_notes", read_notes)
    _, result = run("transcribe_score", client, settings, score_job(separated6, parameters=ENSEMBLE_PARAMS))
    messages = {w["code"]: w["message"] for w in result.warnings}
    assert messages["notes_rejected"] == "guitar stem: 1 note dropped"
    assert messages["notes_filtered"] == "other stem: 1 note(s) removed by the other preset"
    assert [w["code"] for w in result.warnings].count("notes_empty") == 5  # near-silent stems are empty tracks


def test_stem_ensemble_lost_lease_stops_between_stems(client, storage, settings, separated6, fake_ensemble, monkeypatch):
    handler = pipeline.make_handlers(settings, transcriber=object())["transcribe_score"]
    ctx = JobContext(job=score_job(separated6, parameters=ENSEMBLE_PARAMS), client=client)
    fake = basic_pitch.transcribe

    def lose(stem, out_dir, **kwargs):
        midi = fake(stem, out_dir, **kwargs)
        ctx.lease_lost.set()
        return midi
    monkeypatch.setattr(basic_pitch, "transcribe", lose)
    with pytest.raises(LeaseLost):
        handler(ctx)
    assert len(fake_ensemble["bp"]) == 1 and fake_ensemble["drums"] == []
    assert not any("transcribe_score" in k for k in storage.puts)


def test_ensemble_score_runs_without_a_stage(tmp_path, settings, fake_ensemble):
    local = {"working": tmp_path / "working.wav"}
    local["working"].write_bytes(b"RIFF normalized")
    for name in demucs.SIX_STEMS:
        local[name] = tmp_path / f"{name}.wav"
        local[name].write_bytes(b"RIFF " + name.encode())
    uploaded, progress = [], []
    score, paths, warnings, extras = pipeline.ensemble_score(
        local, tmp_path / "ws", seed="ab" * 32, duration_ms=2000, settings=settings, cancel_event=None,
        upload=lambda name, path: uploaded.append(name) or {"name": name},
        progress=lambda pct, assets=(): progress.append((pct, list(assets))))
    assert len(score["tracks"]) == 6 and paths["score"].is_file()
    assert uploaded == [f"{n}.raw.mid" for n in pipeline.ENSEMBLE_STEMS]
    assert progress == [(20, []), *[(25 + 10 * i, [{"name": f"{n}.raw.mid"}]) for i, n in enumerate(pipeline.ENSEMBLE_STEMS)]]
    assert extras["tempos"] == [{"time_ms": 0, "bpm": 120.0}] and extras["tempo_bpm"] == 120.0
    assert (extras["drum_onsets"], extras["quantized_notes"]) == (1, 4)
    assert extras["raw_assets"] == [{"name": f"{n}.raw.mid"} for n in pipeline.ENSEMBLE_STEMS]
    assert fake_ensemble["beats"][0][2]["cancel_event"] is None
    # Without callbacks nothing is uploaded and nothing is registered.
    _, _, _, bare = pipeline.ensemble_score(local, tmp_path / "ws2", seed="ab" * 32, duration_ms=2000,
                                            settings=settings, cancel_event=None)
    assert bare["raw_assets"] == []


def test_settings_accept_stem_ensemble(tmp_path):
    s = Settings.from_env({"SCORE_TRANSCRIBER": "stem_ensemble", "DEMUCS_MODEL": "htdemucs_6s",
                           "KARAOKE_BEAT_THIS_TIMEOUT_S": "90", "KARAOKE_BEAT_THIS_DOWNLOAD_TIMEOUT_S": "20",
                           "KARAOKE_BEAT_THIS_CACHE_DIR": str(tmp_path)})
    assert s.score_transcriber == "stem_ensemble"
    assert (s.beat_this_timeout, s.beat_this_download_timeout, s.beat_this_cache_dir) == (90.0, 20.0, tmp_path)
    d = Settings()
    assert (d.beat_this_timeout, d.beat_this_download_timeout, d.beat_this_cache_dir) == (1800.0, 300.0, Path("/models/beat-this"))
    for env in ({"SCORE_TRANSCRIBER": "stem_ensemble"}, {"SCORE_TRANSCRIBER": "stem_ensemble", "DEMUCS_MODEL": "htdemucs"},
                {"KARAOKE_BEAT_THIS_TIMEOUT_S": "0"}, {"KARAOKE_BEAT_THIS_DOWNLOAD_TIMEOUT_S": "nan"}):
        with pytest.raises(SystemExit):
            Settings.from_env(env)
