import hashlib
import json
from pathlib import Path

import httpx
import pytest

from karaoke_worker import pipeline
from karaoke_worker.adapters.base import StageError
from karaoke_worker.adapters.ffmpeg import IngestResult
from karaoke_worker.api_client import ApiClient, ClientConfig, Job, LeaseLost
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker.main import Dispatcher, HandlerResult, JobContext, default_handlers
from karaoke_worker.pipeline import Settings, artifact_key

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
        for name in ("vocals", "drums", "bass", "other"):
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


def test_default_handlers_register_ingest_separate_and_lyrics_but_not_score():
    assert sorted(default_handlers()) == ["ingest", "separate", "transcribe_lyrics"]
    assert Dispatcher(None, default_handlers()).supported_kinds == ["ingest", "separate", "transcribe_lyrics"]
    assert "transcribe_score" not in default_handlers()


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
