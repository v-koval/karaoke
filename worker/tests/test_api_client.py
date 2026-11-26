import hashlib
import json
import threading

import httpx
import pytest

from karaoke_worker.api_client import (
    ApiClient,
    ApiUnavailable,
    ClientConfig,
    Job,
    LeaseLost,
    RequestRejected,
    ServerError,
    StorageError,
    WorkerError,
)
from karaoke_worker.main import Dispatcher, HandlerResult, classify_error, run_forever

TOKEN = "worker-token-0123456789abcdef-secret"
LEASE = "lease-token-abcdef-secret"
JOB_ID = "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d"
PROD_ID = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
CLAIM_BODY = {
    "id": JOB_ID,
    "kind": "ingest",
    "lease_token": LEASE,
    "production_id": PROD_ID,
    "revision_id": None,
    "input_hash": "ab" * 32,
    "input": {"source_key": f"sources/{PROD_ID}/" + "ab" * 32},
    "parameters": {"whisper_model": "small", "demucs_model": "htdemucs"},
    "attempt": 1,
}


def config(**kw):
    base = dict(api_base="http://api.test", worker_token=TOKEN, worker_id="cpu-1", connect_retries=2, retry_backoff=0.0)
    base.update(kw)
    return ClientConfig(**base)


class Recorder:
    """httpx.MockTransport handler that records requests and replays responses."""

    def __init__(self, *responses):
        self.responses = list(responses)
        self.requests = []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        r = self.responses.pop(0) if len(self.responses) > 1 else self.responses[0]
        if isinstance(r, Exception):
            raise r
        if callable(r):
            return r(request)
        return r


def client_for(rec, **kw):
    return ApiClient(config(**kw), transport=httpx.MockTransport(rec), sleep=lambda s: None)


def job():
    return Job.from_claim(CLAIM_BODY)


def test_claim_204_returns_none_and_sends_bearer_worker_id_and_sorted_kinds():
    rec = Recorder(httpx.Response(204))
    c = client_for(rec)
    assert c.claim(["separate", "ingest"]) is None
    req = rec.requests[0]
    assert req.method == "POST"
    assert req.url == "http://api.test/internal/v1/jobs/claim"
    assert req.headers["Authorization"] == "Bearer " + TOKEN
    assert json.loads(req.content) == {"worker_id": "cpu-1", "kinds": ["ingest", "separate"]}


@pytest.mark.parametrize("kinds", [[], ["bogus"], ["ingest", "Ingest"]])
def test_claim_requires_known_kinds(kinds):
    rec = Recorder(httpx.Response(204))
    with pytest.raises(ValueError):
        client_for(rec).claim(kinds)
    assert rec.requests == []


def test_claim_returns_typed_job():
    rec = Recorder(httpx.Response(200, json=CLAIM_BODY))
    j = client_for(rec).claim(["ingest"])
    assert isinstance(j, Job)
    assert j.input_hash == "ab" * 32
    assert (j.id, j.kind, j.production_id, j.revision_id, j.attempt) == (JOB_ID, "ingest", PROD_ID, None, 1)
    assert j.input["source_key"].startswith(f"sources/{PROD_ID}/")
    assert j.parameters["demucs_model"] == "htdemucs"
    assert j.lease_token == LEASE
    assert LEASE not in repr(j) and LEASE not in str(j)


def test_claim_rejects_malformed_job_body():
    rec = Recorder(httpx.Response(200, json={"id": JOB_ID}))
    with pytest.raises(RequestRejected):
        client_for(rec).claim(["ingest"])


def test_claim_requires_input_hash():
    body = {k: v for k, v in CLAIM_BODY.items() if k != "input_hash"}
    with pytest.raises(RequestRejected):
        client_for(Recorder(httpx.Response(200, json=body))).claim(["ingest"])


def test_heartbeat_409_raises_lease_lost():
    rec = Recorder(httpx.Response(409, json={"code": "lease_lost", "message": "The job lease is no longer held by this token"}))
    with pytest.raises(LeaseLost) as info:
        client_for(rec).heartbeat(job())
    assert json.loads(rec.requests[0].content) == {"lease_token": LEASE}
    assert rec.requests[0].url.path == f"/internal/v1/jobs/{JOB_ID}/heartbeat"
    assert LEASE not in str(info.value) and TOKEN not in str(info.value)


@pytest.mark.parametrize("status", [400, 401, 422])
def test_deterministic_4xx_is_not_retried(status):
    rec = Recorder(httpx.Response(status, json={"code": "validation_failed", "message": "progress must be between 0 and 100"}))
    with pytest.raises(RequestRejected) as info:
        client_for(rec).checkpoint(job(), progress=101)
    assert len(rec.requests) == 1
    assert info.value.status == status and info.value.code == "validation_failed"


def test_5xx_is_raised_without_retry():
    rec = Recorder(httpx.Response(503, text="upstream down"))
    with pytest.raises(ServerError) as info:
        client_for(rec).complete(job(), {"a": 1})
    assert len(rec.requests) == 1
    assert info.value.status == 503


def test_connection_errors_are_retried_a_bounded_number_of_times():
    rec = Recorder(httpx.ConnectError("connection refused"))
    with pytest.raises(ApiUnavailable) as info:
        client_for(rec, connect_retries=2).claim(["ingest"])
    assert len(rec.requests) == 3  # one try plus two retries
    assert TOKEN not in str(info.value) and TOKEN not in repr(info.value)
    assert info.value.__cause__ is None


def test_connection_error_then_success():
    rec = Recorder(httpx.ConnectError("refused"), httpx.Response(204))
    assert client_for(rec).claim(["ingest"]) is None
    assert len(rec.requests) == 2


def test_read_timeout_is_not_retried():
    rec = Recorder(httpx.ReadTimeout("slow"))
    with pytest.raises(ApiUnavailable):
        client_for(rec).complete(job(), {})
    assert len(rec.requests) == 1


def test_errors_never_contain_tokens():
    body = {"code": "lease_lost", "message": f"echo {LEASE} {TOKEN}"}
    rec = Recorder(httpx.Response(409, json=body))
    with pytest.raises(LeaseLost) as info:
        client_for(rec).fail(job(), WorkerError("x", "y", False))
    text = str(info.value) + repr(info.value) + repr(info.value.args)
    assert LEASE not in text and TOKEN not in text
    assert TOKEN not in repr(config())


def test_checkpoint_complete_fail_bodies():
    rec = Recorder(httpx.Response(200, json={"status": "ok"}))
    c = client_for(rec)
    asset = {"kind": "stem", "storage_key": "k", "mime": "audio/wav", "size_bytes": 1, "sha256": "a" * 64}
    c.checkpoint(job(), progress=40, warnings=[{"code": "clipping", "message": "m"}], assets=[asset])
    c.complete(job(), {"duration_ms": 2000}, assets=[asset])
    c.fail(job(), WorkerError("unsupported_media", "no audio", False))
    bodies = [json.loads(r.content) for r in rec.requests]
    assert bodies[0] == {"lease_token": LEASE, "progress": 40, "warnings": [{"code": "clipping", "message": "m"}], "assets": [asset]}
    assert bodies[1] == {"lease_token": LEASE, "output": {"duration_ms": 2000}, "warnings": [], "assets": [asset]}
    assert bodies[2] == {"lease_token": LEASE, "code": "unsupported_media", "message": "no audio", "retryable": False}
    assert [r.url.path.rsplit("/", 1)[1] for r in rec.requests] == ["checkpoint", "complete", "fail"]


def test_download_signs_then_streams_without_bearer(tmp_path):
    payload = b"source-bytes"

    def handler(request):
        if request.url.host == "api.test":
            assert json.loads(request.content) == {"job_id": JOB_ID, "lease_token": LEASE, "key": "sources/x", "operation": "GET"}
            return httpx.Response(200, json={"method": "GET", "url": "http://minio.test/b/sources/x?X-Amz-Signature=sig", "headers": {}, "expires_at": "2026-01-01T00:00:00Z"})
        assert "Authorization" not in request.headers
        return httpx.Response(200, content=payload)

    rec = Recorder(handler)
    dest = client_for(rec).download(job(), "sources/x", tmp_path / "in.wav")
    assert dest.read_bytes() == payload
    assert [r.url.host for r in rec.requests] == ["api.test", "minio.test"]


def test_upload_signs_size_and_type_and_returns_asset(tmp_path):
    src = tmp_path / "out.wav"
    src.write_bytes(b"RIFF....")
    key = f"productions/{PROD_ID}/working/ingest/{'ab' * 32}/out.wav"

    def handler(request):
        if request.url.host == "api.test":
            body = json.loads(request.content)
            assert body == {"job_id": JOB_ID, "lease_token": LEASE, "key": key, "operation": "PUT", "content_type": "audio/wav", "size": 8}
            return httpx.Response(200, json={"method": "PUT", "url": "http://minio.test/b/k?X-Amz-Signature=sig", "headers": {"Content-Type": "audio/wav"}, "expires_at": "x"})
        assert request.method == "PUT" and request.content == b"RIFF...."
        assert request.headers["Content-Type"] == "audio/wav"
        assert "Authorization" not in request.headers
        return httpx.Response(200)

    asset = client_for(Recorder(handler)).upload(job(), key, src, "audio/wav", kind="normalized_audio")
    assert asset == {"kind": "normalized_audio", "storage_key": key, "mime": "audio/wav", "size_bytes": 8, "sha256": hashlib.sha256(b"RIFF....").hexdigest()}


def test_storage_error_does_not_leak_presigned_url(tmp_path):
    def handler(request):
        if request.url.host == "api.test":
            return httpx.Response(200, json={"method": "GET", "url": "http://minio.test/b/k?X-Amz-Signature=supersecret", "headers": {}, "expires_at": "x"})
        return httpx.Response(403, text="AccessDenied")

    with pytest.raises(StorageError) as info:
        client_for(Recorder(handler)).download(job(), "k", tmp_path / "x")
    assert "supersecret" not in str(info.value) and "supersecret" not in repr(info.value)
    assert not (tmp_path / "x").exists()


def test_interruptible_sleep_returns_early_when_stopped():
    c = ApiClient(config(), transport=httpx.MockTransport(Recorder(httpx.Response(204))))
    threading.Timer(0.05, c.stop).start()
    assert c.interruptible_sleep(10.0) is False
    assert c.stopped


# ---- main loop ----


class FakeClient:
    def __init__(self, jobs, stop_after=None):
        self.jobs = list(jobs)
        self.stopped = False
        self.sleeps = []
        self.failed = []
        self.completed = []
        self.heartbeats = 0
        self.heartbeat_error = None
        self.claimed_kinds = []

    def claim(self, kinds):
        self.claimed_kinds.append(list(kinds))
        if not self.jobs:
            self.stopped = True
            return None
        return self.jobs.pop(0)

    def interruptible_sleep(self, seconds):
        self.sleeps.append(seconds)
        return not self.stopped

    def fail(self, job, error):
        self.failed.append((job.id, error))

    def complete(self, job, output, warnings=(), assets=()):
        self.completed.append((job.id, output, list(assets)))

    def heartbeat(self, job):
        self.heartbeats += 1
        if self.heartbeat_error:
            raise self.heartbeat_error


def test_run_forever_polls_dispatches_and_fails_on_exception():
    j = job()
    c = FakeClient([None, j, j])
    calls = []

    class D:
        supported_kinds = ["ingest", "separate"]

        def dispatch(self, job):
            calls.append(job.id)
            if len(calls) == 2:
                raise RuntimeError(f"boom {TOKEN}")

    run_forever(config(), c, D())
    assert c.sleeps and c.sleeps[0] == 2.0
    assert calls == [JOB_ID, JOB_ID]
    assert c.claimed_kinds and all(k == ["ingest", "separate"] for k in c.claimed_kinds)
    assert len(c.failed) == 1
    err = c.failed[0][1]
    assert (err.code, err.retryable) == ("internal_error", False)
    assert TOKEN not in err.message


def test_unexpected_error_logs_its_code_location_but_never_its_message(caplog):
    """Operators can find an internal_error in the worker log (file, line,
    function of every frame) without the exception text, which may carry a
    token or a signed URL."""
    j = job()
    c = FakeClient([j])

    class D:
        supported_kinds = ["ingest"]

        def dispatch(self, job):
            raise TypeError(f"secret {TOKEN} https://minio/x?X-Amz-Signature=abc")

    with caplog.at_level("WARNING", logger="karaoke_worker"):
        run_forever(config(), c, D())
    text = caplog.text
    assert "internal_error" in text and "TypeError" in text
    assert "test_api_client.py" in text and "in dispatch" in text
    assert TOKEN not in text and "X-Amz-Signature" not in text


def test_run_forever_does_not_fail_a_lost_lease():
    c = FakeClient([job()])

    class D:
        supported_kinds = ["ingest"]

        def dispatch(self, job):
            raise LeaseLost(409, "lease_lost", "gone")

    run_forever(config(), c, D())
    assert c.failed == []


def test_dispatcher_completes_with_handler_result():
    c = FakeClient([])
    d = Dispatcher(c, {"ingest": lambda ctx: HandlerResult(output={"duration_ms": 5}, assets=[{"k": 1}])}, heartbeat_interval=10)
    d.dispatch(job())
    assert c.completed == [(JOB_ID, {"duration_ms": 5}, [{"k": 1}])]


def test_dispatcher_unknown_kind_is_nonretryable():
    d = Dispatcher(FakeClient([]), {}, heartbeat_interval=10)
    with pytest.raises(Exception) as info:
        d.dispatch(job())
    err = classify_error(info.value)
    assert (err.code, err.retryable) == ("unsupported_kind", False)


def test_lost_heartbeat_prevents_completion():
    c = FakeClient([])
    c.heartbeat_error = LeaseLost(409, "lease_lost", "gone")
    seen = threading.Event()

    def handler(ctx):
        assert ctx.lease_lost.wait(2.0)
        seen.set()
        return HandlerResult(output={})

    d = Dispatcher(c, {"ingest": handler}, heartbeat_interval=0.01)
    with pytest.raises(LeaseLost):
        d.dispatch(job())
    assert seen.is_set() and c.heartbeats >= 1
    assert c.completed == []


def test_classify_error():
    class StageError(Exception):
        def __init__(self, code, message, retryable):
            super().__init__(message)
            self.code, self.message, self.retryable = code, message, retryable

    assert classify_error(StageError("missing_audio", "no audio stream", False)) == WorkerError("missing_audio", "no audio stream", False)
    assert classify_error(ApiUnavailable("down")).retryable is True
    assert classify_error(httpx.ConnectError("x")).code == "connection_error"
    assert classify_error(ConnectionResetError()).retryable is True
    assert classify_error(ServerError(502, "bad_gateway", "x")).retryable is True
    generic = classify_error(ValueError("secret detail " + TOKEN))
    assert generic.code == "internal_error" and generic.retryable is False and TOKEN not in generic.message
    bad = classify_error(StageError("Not A Code", "m" * 5000, True))
    assert bad.code == "internal_error" and bad.retryable is False


# ---- storage fault classification ----


def _signed_then(status):
    def handler(request):
        if request.url.host == "api.test":
            return httpx.Response(200, json={"method": "GET", "url": "http://minio.test/b/k?X-Amz-Signature=supersecret", "headers": {}, "expires_at": "x"})
        return httpx.Response(status, text="<Error>details</Error>")

    return handler


@pytest.mark.parametrize(
    "status,code,retryable",
    [
        (500, "storage_unavailable", True),
        (503, "storage_unavailable", True),
        (408, "storage_timeout", True),
        (429, "storage_throttled", True),
        (403, "storage_access_denied", True),
        (400, "storage_rejected", False),
        (404, "storage_not_found", False),
        (409, "storage_rejected", False),
    ],
)
def test_storage_http_errors_are_structured(tmp_path, status, code, retryable):
    rec = Recorder(_signed_then(status))
    with pytest.raises(StorageError) as info:
        client_for(rec).download(job(), "k", tmp_path / "x")
    err = info.value
    assert (err.status, err.code, err.retryable) == (status, code, retryable)
    assert err.message and str(status) in err.message
    assert len(rec.requests) == 2  # no inner same-URL retry
    for text in (str(err), repr(err), err.message, repr(err.args)):
        assert "supersecret" not in text and "minio.test" not in text and LEASE not in text and TOKEN not in text
    classified = classify_error(err)
    assert classified == WorkerError(code, err.message, retryable)


def test_storage_put_errors_are_structured(tmp_path):
    src = tmp_path / "out.wav"
    src.write_bytes(b"RIFF")

    def handler(request):
        if request.url.host == "api.test":
            return httpx.Response(200, json={"method": "PUT", "url": "http://minio.test/b/k?X-Amz-Signature=supersecret", "headers": {}, "expires_at": "x"})
        return httpx.Response(503)

    with pytest.raises(StorageError) as info:
        client_for(Recorder(handler)).upload(job(), "k", src, "audio/wav")
    assert (info.value.code, info.value.retryable, info.value.operation) == ("storage_unavailable", True, "PUT")


def test_storage_transport_errors_stay_retryable(tmp_path):
    def handler(request):
        if request.url.host == "api.test":
            return httpx.Response(200, json={"method": "GET", "url": "http://minio.test/b/k?X-Amz-Signature=supersecret", "headers": {}, "expires_at": "x"})
        raise httpx.ReadTimeout("slow")

    with pytest.raises(ApiUnavailable) as info:
        client_for(Recorder(handler)).download(job(), "k", tmp_path / "x")
    assert "supersecret" not in str(info.value)
    assert classify_error(info.value).retryable is True
    assert not (tmp_path / "x.part").exists()


def test_revision_posts_lease_token_and_returns_documents():
    rec = Recorder(httpx.Response(200, json={"id": "r", "score": {}, "lyrics": {}, "visualizer": {}}))
    client = ApiClient(config(), transport=httpx.MockTransport(rec))
    job = Job.from_claim(dict(CLAIM_BODY, kind="render_package"))
    assert client.revision(job)["id"] == "r"
    req = rec.requests[0]
    assert req.url.path == f"/internal/v1/jobs/{JOB_ID}/revision" and json.loads(req.content) == {"lease_token": LEASE}


def test_revision_lease_lost():
    rec = Recorder(httpx.Response(409, json={"code": "lease_lost", "message": "gone"}))
    client = ApiClient(config(), transport=httpx.MockTransport(rec))
    with pytest.raises(LeaseLost):
        client.revision(Job.from_claim(CLAIM_BODY))


def test_logging_setup_never_logs_request_urls():
    """httpx logs every request URL at INFO, including presigned query strings."""
    import logging
    from karaoke_worker.main import configure_logging

    configure_logging()
    for name in ("httpx", "httpcore"):
        assert logging.getLogger(name).getEffectiveLevel() >= logging.WARNING
    assert logging.getLogger("karaoke_worker").getEffectiveLevel() <= logging.INFO


@pytest.mark.filterwarnings("ignore:'karaoke_worker.main' found in sys.modules:RuntimeWarning")
def test_module_entry_point_runs_the_package_module(monkeypatch):
    """``python -m karaoke_worker.main`` must dispatch with the classes the
    stages import (karaoke_worker.main), not a second ``__main__`` copy whose
    HandlerResult isinstance checks fail (TypeError in dispatch)."""
    import runpy
    import karaoke_worker.main as package_main

    calls = []
    monkeypatch.setattr(package_main, "main", lambda: calls.append("package"))
    runpy.run_module("karaoke_worker.main", run_name="__main__")
    assert calls == ["package"]
