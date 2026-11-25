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


def run(kind, client, settings, job=None):
    handler = pipeline.make_handlers(settings)[kind]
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


def test_default_handlers_register_only_ingest_and_separate():
    assert sorted(default_handlers()) == ["ingest", "separate"]
    assert Dispatcher(None, default_handlers()).supported_kinds == ["ingest", "separate"]


def test_settings_from_env():
    s = Settings.from_env({"MAX_DURATION_MS": "60000", "MAX_SOURCE_BYTES": "1000", "DEMUCS_MODEL": "htdemucs_ft",
                           "KARAOKE_FFMPEG_TIMEOUT_S": "30", "KARAOKE_DEMUCS_TIMEOUT_S": "90"})
    assert (s.max_duration_ms, s.max_source_bytes, s.demucs_model, s.ffmpeg_timeout, s.demucs_timeout) == (60000, 1000, "htdemucs_ft", 30.0, 90.0)
    with pytest.raises(SystemExit):
        Settings.from_env({"MAX_DURATION_MS": "-1"})
