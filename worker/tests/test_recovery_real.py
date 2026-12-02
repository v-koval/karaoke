"""Failure recovery of the real Python worker against the real Go API,
PostgreSQL and MinIO (marked ``slow``).

The fixture builds and starts the API (``go build ./cmd/api``) on a scratch
database, with its object-storage endpoint behind a small fault-injecting
HTTP proxy in front of MinIO; the worker runs in-process with the real
``ApiClient``, ``Dispatcher``/``run_forever`` and the real ingest stage
(FFmpeg/FFprobe). Nothing on the protocol or storage path is mocked:

* restart after a checkpoint: worker A uploads ``working.wav`` and
  ``stage.json`` and dies before completing; its lease expires; worker B
  claims attempt 2 and must reuse the stored, hash-verified stage
  (``_Stage.reuse``) without re-running FFmpeg or re-uploading anything;
* retryable storage failures: the proxy answers 503 to the worker's first two
  signed source downloads; the worker reports ``storage_unavailable``
  (retryable) through ``/fail``, the API backs off, attempt 3 succeeds;
* invalid media: garbage bytes uploaded as WAV fail FFprobe; the job fails
  once with ``unsupported_media`` (not retryable) and is never claimed again.

Run (PostgreSQL role with CREATEDB, MinIO, Go, FFmpeg on PATH):

    KARAOKE_RECOVERY_DATABASE_URL=postgres://karaoke:karaoke@127.0.0.1:15433/karaoke \\
    KARAOKE_RECOVERY_S3_ENDPOINT=http://127.0.0.1:9100 \\
    uv run --locked --directory worker pytest tests/test_recovery_real.py -m slow -q -s
"""

from __future__ import annotations

import http.client
import json
import math
import os
import secrets
import shutil
import socket
import subprocess
import threading
import time
import wave
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

import httpx
import pytest

from karaoke_worker import pipeline
from karaoke_worker.api_client import ApiClient, ClientConfig, LeaseLost
from karaoke_worker.main import Dispatcher, run_forever

from .test_real_pipeline import Api, MIX_VERSION, _put

pytestmark = pytest.mark.slow

ROOT = Path(__file__).resolve().parents[2]
DB_URL = os.environ.get("KARAOKE_RECOVERY_DATABASE_URL", "")
S3_URL = os.environ.get("KARAOKE_RECOVERY_S3_ENDPOINT", "").rstrip("/")
ACCESS = os.environ.get("KARAOKE_RECOVERY_S3_ACCESS_KEY", "karaoke")
SECRET = os.environ.get("KARAOKE_RECOVERY_S3_SECRET_KEY", "karaoke-local-only")


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class FaultProxy:
    """Forwards every request to MinIO unchanged (Host header kept, so
    signatures stay valid) unless a rule answers it with an injected status."""

    def __init__(self, upstream: str):
        self.upstream = urlsplit(upstream)
        self.rules: list[dict] = []
        self.log: list[tuple[str, str, int]] = []
        self.lock = threading.Lock()
        proxy = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args):  # keep test output readable
                pass

            def _handle(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length) if length else None
                with proxy.lock:
                    rule = next((r for r in proxy.rules if r["remaining"] > 0 and r["match"](self.command, self.path)), None)
                    if rule:
                        rule["remaining"] -= 1
                        rule["hits"] += 1
                if rule:
                    proxy.log.append((self.command, self.path, rule["status"]))
                    payload = b"<Error><Code>SlowDown</Code></Error>"
                    self.send_response(rule["status"])
                    self.send_header("Content-Length", str(len(payload)))
                    self.end_headers()
                    self.wfile.write(payload)
                    return
                conn = http.client.HTTPConnection(proxy.upstream.hostname, proxy.upstream.port, timeout=300)
                headers = {k: v for k, v in self.headers.items() if k.lower() != "connection"}
                conn.request(self.command, self.path, body=body, headers=headers)
                resp = conn.getresponse()
                data = resp.read()
                proxy.log.append((self.command, self.path, resp.status))
                self.send_response(resp.status)
                head = self.command == "HEAD"
                for k, v in resp.getheaders():
                    if k.lower() in ("transfer-encoding", "connection") or (k.lower() == "content-length" and not head):
                        continue
                    self.send_header(k, v)
                if not head:
                    self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                if self.command != "HEAD":
                    self.wfile.write(data)
                conn.close()

            do_GET = do_PUT = do_POST = do_HEAD = do_DELETE = _handle

        class Server(ThreadingHTTPServer):
            daemon_threads = True

            def handle_error(self, request, client_address):  # clients closing keep-alive sockets
                pass

        self.server = Server(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def fail(self, match, status: int, times: int) -> dict:
        rule = {"match": match, "status": status, "remaining": times, "hits": 0}
        with self.lock:
            self.rules.append(rule)
        return rule

    def requests(self, method: str, fragment: str) -> list[tuple[str, str, int]]:
        return [r for r in self.log if r[0] == method and fragment in r[1]]

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(10)


class Stack:
    """The API on a scratch database behind the fault proxy. Construction is
    exception-safe: whatever was created before a failure is cleaned up."""

    def __init__(self, tmp: Path):
        import psycopg

        self.psycopg = psycopg
        self.db_name = self.proxy = self.log = self.process = None
        self.tmp = tmp
        try:
            self._start(tmp)
        except BaseException:
            try:
                self.close()
            except Exception as cleanup:  # keep the original error primary
                print(f"recovery stack cleanup after failed start also failed: {cleanup!r}")
            raise

    def _start(self, tmp: Path):
        psycopg = self.psycopg
        suffix = secrets.token_hex(4)
        name = f"karaoke_recovery_{suffix}"
        with psycopg.connect(DB_URL, autocommit=True) as admin:
            admin.execute(f"CREATE DATABASE {name}")
        self.db_name = name
        parts = urlsplit(DB_URL)
        self.db_url = parts._replace(path=f"/{self.db_name}").geturl()
        self.proxy = FaultProxy(S3_URL)
        binary = os.environ.get("KARAOKE_RECOVERY_API_BIN")
        if not binary:
            binary = str(tmp / ("api.exe" if os.name == "nt" else "api"))
            subprocess.run(["go", "build", "-o", binary, "./cmd/api"], cwd=ROOT, check=True)
        port = free_port()
        self.url = f"http://127.0.0.1:{port}"
        self.worker_token = secrets.token_hex(24)
        self.admin = ("admin@recovery.example.com", secrets.token_urlsafe(18))
        env = {**os.environ, "DATABASE_URL": self.db_url, "S3_ENDPOINT": self.proxy.url, "S3_PUBLIC_ENDPOINT": self.proxy.url,
               "S3_REGION": "us-east-1", "S3_BUCKET": f"karaoke-recovery-{suffix}", "S3_ACCESS_KEY": ACCESS, "S3_SECRET_KEY": SECRET,
               "WORKER_TOKEN": self.worker_token, "LISTEN_ADDRESS": f"127.0.0.1:{port}", "WEB_DIST": "off",
               "ADMIN_EMAIL": self.admin[0], "ADMIN_PASSWORD": self.admin[1]}
        self.log = open(tmp / "api.log", "wb")
        self.process = subprocess.Popen([binary], env=env, stdout=self.log, stderr=subprocess.STDOUT)
        deadline = time.monotonic() + 60
        while True:
            try:
                if httpx.get(self.url + "/healthz", timeout=2).status_code == 200:
                    break
            except httpx.HTTPError:
                pass
            if self.process.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError(f"API did not start: {(tmp / 'api.log').read_text(errors='replace')[-2000:]}")
            time.sleep(0.5)
        self.staff = Api(self.url)
        self.staff.login(*self.admin)

    def sql(self, query: str, *args):
        with self.psycopg.connect(self.db_url, autocommit=True) as conn:
            cur = conn.execute(query, args)
            return cur.fetchall() if cur.description else None

    def worker(self, name: str) -> ApiClient:
        return ApiClient(ClientConfig(api_base=self.url, worker_token=self.worker_token, worker_id=name))

    def upload(self, body: bytes, mime: str = "audio/wav") -> tuple[str, str]:
        prod = self.staff.json("POST", "/v1/productions", {"title": f"Recovery {secrets.token_hex(3)}", "artist": "", "language": "en"})
        ticket = self.staff.json("POST", f"/v1/productions/{prod['id']}/source-upload",
                                 {"filename": "source.wav", "content_type": mime, "size": len(body)})
        _put(ticket, body)
        done = self.staff.json("POST", f"/v1/productions/{prod['id']}/source-complete", {"key": ticket["key"]})
        return prod["id"], done["job"]["id"]

    def close(self):
        """Stops the API, the proxy and drops the scratch database; every step
        runs even if an earlier one fails, and failures are reported together."""
        errors: list[str] = []
        if self.process is not None:
            try:
                self.process.terminate()
                try:
                    self.process.wait(10)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait(10)
            except Exception as exc:
                errors.append(f"stop API: {exc!r}")
            self.process = None
        if self.log is not None:
            try:
                self.log.close()
            except Exception as exc:
                errors.append(f"close API log: {exc!r}")
            self.log = None
        if self.proxy is not None:
            try:
                self.proxy.close()
            except Exception as exc:
                errors.append(f"stop proxy: {exc!r}")
            self.proxy = None
        if self.db_name is not None:
            try:
                with self.psycopg.connect(DB_URL, autocommit=True) as admin:
                    admin.execute(f"DROP DATABASE IF EXISTS {self.db_name} WITH (FORCE)")
            except Exception as exc:
                errors.append(f"drop database {self.db_name}: {exc!r}")
            self.db_name = None
        if errors:
            raise RuntimeError("recovery stack cleanup failed: " + "; ".join(errors))


@pytest.fixture(scope="module")
def stack(tmp_path_factory):
    if not (DB_URL and S3_URL):
        pytest.skip("KARAOKE_RECOVERY_DATABASE_URL and KARAOKE_RECOVERY_S3_ENDPOINT not set")
    for tool in ("ffmpeg", "ffprobe"):
        assert shutil.which(tool), f"{tool} is required"
    s = Stack(tmp_path_factory.mktemp("recovery"))
    try:
        yield s
    finally:
        s.close()


def test_failed_startup_cleans_up_database_and_proxy(tmp_path, monkeypatch):
    """A stack whose API cannot start leaves no scratch database or proxy behind."""
    if not (DB_URL and S3_URL):
        pytest.skip("KARAOKE_RECOVERY_DATABASE_URL and KARAOKE_RECOVERY_S3_ENDPOINT not set")
    import psycopg

    monkeypatch.setenv("KARAOKE_RECOVERY_API_BIN", str(tmp_path / "missing-api-binary"))
    created: list[Stack] = []
    real_start = Stack._start

    def tracking_start(self, tmp):
        created.append(self)
        return real_start(self, tmp)

    monkeypatch.setattr(Stack, "_start", tracking_start)
    query = "SELECT datname FROM pg_database WHERE datname LIKE 'karaoke_recovery_%'"
    with psycopg.connect(DB_URL, autocommit=True) as admin:
        before = {r[0] for r in admin.execute(query).fetchall()}
    with pytest.raises(OSError):
        Stack(tmp_path)
    (stack,) = created
    assert stack.db_name is None and stack.proxy is None and stack.process is None
    with psycopg.connect(DB_URL, autocommit=True) as admin:
        after = {r[0] for r in admin.execute(query).fetchall()}
    assert after <= before, after - before


def tone_wav(seconds: float = 2.0, rate: int = 44100) -> bytes:
    path_frames = b"".join(int(9000 * math.sin(2 * math.pi * 440 * i / rate)).to_bytes(2, "little", signed=True)
                           for i in range(int(seconds * rate)))
    import io

    buf = io.BytesIO()
    with wave.open(buf, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(path_frames)
    return buf.getvalue()


def ingest_dispatcher(client: ApiClient, tmp: Path) -> Dispatcher:
    handlers = pipeline.make_handlers(pipeline.Settings(workspace_root=tmp))
    return Dispatcher(client, {"ingest": handlers["ingest"]}, heartbeat_interval=5)


def render_dispatcher(client: ApiClient, tmp: Path) -> Dispatcher:
    handlers = pipeline.make_handlers(pipeline.Settings(workspace_root=tmp))
    return Dispatcher(client, {"render_package": handlers["render_package"]}, heartbeat_interval=5)


def run_until(client: ApiClient, dispatcher: Dispatcher, done, timeout: float = 120.0) -> None:
    """run_forever in a thread until done() is true (checked every 0.5 s)."""
    config = client.config
    thread = threading.Thread(target=run_forever, args=(config, client, dispatcher), daemon=True)
    thread.start()
    deadline = time.monotonic() + timeout
    try:
        while not done():
            assert thread.is_alive(), "worker loop exited"
            assert time.monotonic() < deadline, "timed out waiting for the worker"
            time.sleep(0.5)
    finally:
        client.stop()
        thread.join(30)
        client.close()


class Killed(Exception):
    """The worker process dies (no completion, no failure report)."""


def test_restarted_worker_reuses_the_checkpointed_stage_from_storage(stack, tmp_path, monkeypatch):
    pid, job_id = stack.upload(tone_wav())
    # Worker A: runs the real ingest, uploads working.wav and stage.json, and
    # dies just before completing.
    a = stack.worker("worker-a")
    job = a.claim(["ingest"])
    assert job is not None and job.id == job_id and job.attempt == 1
    monkeypatch.setattr(a, "complete", lambda *args, **kw: (_ for _ in ()).throw(Killed()))
    with pytest.raises(Killed):
        ingest_dispatcher(a, tmp_path).dispatch(job)
    monkeypatch.undo()
    status, attempts, progress = stack.sql("SELECT status::text, attempts, progress FROM jobs WHERE id = %s::uuid", job_id)[0]
    assert (status, attempts, progress) == ("leased", 1, 80)
    assert len(stack.proxy.requests("PUT", "/working.wav")) == 1 and len(stack.proxy.requests("PUT", "/stage.json")) == 1

    # The lease runs out; worker B (a fresh process) claims attempt 2. Reuse
    # must verify the stored manifest and artifact hashes: running FFmpeg
    # again or uploading anything would mean the stage was recomputed.
    stack.sql("UPDATE jobs SET lease_expires_at = now() - interval '1 second' WHERE id = %s::uuid", job_id)

    def recomputed(*args, **kwargs):
        raise AssertionError("the restarted worker re-ran FFmpeg instead of reusing the stored stage")

    monkeypatch.setattr(pipeline.ffmpeg, "ingest", recomputed)
    b = stack.worker("worker-b")
    job_b = b.claim(["ingest"])
    assert job_b is not None and job_b.id == job_id and job_b.attempt == 2
    ingest_dispatcher(b, tmp_path).dispatch(job_b)
    assert len(stack.proxy.requests("PUT", "/working.wav")) == 1 and len(stack.proxy.requests("PUT", "/stage.json")) == 1
    assert stack.proxy.requests("GET", "/stage.json")[-1][2] == 200  # the manifest was read back from MinIO
    assert stack.proxy.requests("GET", "/working.wav")[-1][2] == 200  # and the artifact re-hashed
    status, attempts = stack.sql("SELECT status::text, attempts FROM jobs WHERE id = %s::uuid", job_id)[0]
    assert (status, attempts) == ("succeeded", 2)
    kinds = dict(stack.sql("SELECT kind, count(*) FROM assets WHERE production_id = %s::uuid GROUP BY kind", pid))
    assert kinds == {"normalized_audio": 1, "stage_manifest": 1}, kinds
    assert stack.sql("SELECT count(*) FROM jobs WHERE production_id = %s::uuid AND kind = 'separate'", pid)[0][0] == 1
    # The dead worker's late completion is refused.
    with pytest.raises(LeaseLost):
        a.complete(job, {"stale": True})
    a.close()
    b.close()


def test_retryable_storage_failures_back_off_and_the_third_attempt_succeeds(stack, tmp_path):
    pid, job_id = stack.upload(tone_wav(1.5))
    source_get = stack.proxy.fail(lambda m, p: m == "GET" and f"/sources/{pid}/" in p and "X-Amz-Signature" in p, 503, 2)
    client = stack.worker("worker-retry")
    fails: list[tuple[str, bool, dict, datetime]] = []
    real_fail = client.fail

    def recording_fail(job, error):
        answer = real_fail(job, error)
        fails.append((error.code, error.retryable, answer, datetime.now(timezone.utc)))
        return answer

    client.fail = recording_fail
    state = lambda: stack.sql("SELECT status::text, attempts FROM jobs WHERE id = %s::uuid", job_id)[0]  # noqa: E731
    run_until(client, ingest_dispatcher(client, tmp_path), lambda: state()[0] in ("succeeded", "failed"))
    assert source_get["hits"] == 2
    assert [(c, r) for c, r, _, _ in fails] == [("storage_unavailable", True), ("storage_unavailable", True)]
    for attempt, (_, _, answer, at) in enumerate(fails, start=1):
        assert answer["status"] == "queued" and answer["attempts"] == attempt, answer
        wait = (datetime.fromisoformat(answer["available_at"].replace("Z", "+00:00")) - at).total_seconds()
        assert 2 ** attempt - 1.5 <= wait <= 2 ** attempt + 0.5, (attempt, wait)  # exponential: ~2 s, ~4 s
    assert state() == ("succeeded", 3)
    assert stack.sql("SELECT count(*) FROM jobs WHERE production_id = %s::uuid AND kind = 'separate'", pid)[0][0] == 1


def test_invalid_media_fails_once_with_a_structured_nonretryable_error(stack, tmp_path):
    garbage = b"RIFF" + secrets.token_bytes(60_000)
    pid, job_id = stack.upload(garbage)
    client = stack.worker("worker-invalid")
    fails = []
    real_fail = client.fail
    client.fail = lambda job, error: (fails.append(error), real_fail(job, error))[1]
    state = lambda: stack.sql("SELECT status::text, attempts, error FROM jobs WHERE id = %s::uuid", job_id)[0]  # noqa: E731
    run_until(client, ingest_dispatcher(client, tmp_path), lambda: state()[0] in ("succeeded", "failed"))
    status, attempts, error = state()
    assert (status, attempts) == ("failed", 1)
    assert error["code"] == "unsupported_media" and error["retryable"] is False, error
    assert [(e.code, e.retryable) for e in fails] == [("unsupported_media", False)]
    prod_status, last_error = stack.sql("SELECT status::text, last_error FROM productions WHERE id = %s::uuid", pid)[0]
    assert prod_status == "failed" and last_error["code"] == "unsupported_media"
    # Never retried: still one attempt and nothing to claim after the backoff window.
    time.sleep(3)
    other = stack.worker("worker-late")
    assert other.claim(["ingest"]) is None
    other.close()
    assert stack.sql("SELECT attempts FROM jobs WHERE id = %s::uuid", job_id)[0][0] == 1


def test_separated_render_storage_failures_publish_nothing_before_recovery(stack, tmp_path):
    """Real separated render retries its exact stem download without partial publication."""
    pid, _ = stack.upload(tone_wav())
    source_key, source_sha = stack.sql("SELECT storage_key, sha256 FROM sources WHERE production_id = %s::uuid", pid)[0]
    separation_hash = secrets.token_hex(32)
    stack.sql("INSERT INTO jobs (production_id, kind, input_hash, input, parameters, created_at, available_at) VALUES "
              "(%s::uuid, 'separate', %s, %s::jsonb, %s::jsonb, '1970-01-01', '1970-01-01')",
              pid, separation_hash, json.dumps({"source_key": source_key}), json.dumps({"demucs_model": "htdemucs"}))
    separate_client = stack.worker("worker-separated-input")
    separate_job = separate_client.claim(["separate"])
    assert separate_job is not None and separate_job.production_id == pid
    descriptors = {}
    for name in ("drums", "bass", "other", "vocals"):
        path = tmp_path / f"{name}.wav"
        path.write_bytes(tone_wav())
        key = f"productions/{pid}/working/separate/{separation_hash}/{name}.wav"
        descriptors[name] = separate_client.upload(separate_job, key, path, "audio/wav", kind=f"stem_{name}")
    separate_client.close()
    output = {"model": "htdemucs", **descriptors}
    stack.sql("UPDATE jobs SET status='succeeded', output=%s::jsonb, completed_at=now(), lease_owner=NULL, "
              "lease_token_hash=NULL, lease_expires_at=NULL WHERE id=%s::uuid", json.dumps(output), separate_job.id)

    score = {"schema_version": 1, "duration_ms": 2000, "ppq": 480, "tempos": [{"time_ms": 0, "bpm": 120.0}],
             "tracks": [{"id": "8b2c7048-23ef-45aa-9767-efabf17fbf55", "name": "Empty", "kind": "pitched",
                         "channel": 0, "program": 0, "volume": 110, "pan": 64, "muted": False, "notes": []}]}
    lyrics = {"schema_version": 1, "duration_ms": 2000, "language": "en", "lines": []}
    visualizer = {"schema_version": 1, "theme": "dark", "background": "#101828", "foreground": "#F4F4F5", "show_wave": True}
    revision_id = stack.sql(
        "INSERT INTO revisions (production_id, number, version, score, lyrics, visualizer, created_by, source_sha256) "
        "SELECT p.id, 1, 1, %s::jsonb, %s::jsonb, %s::jsonb, p.created_by, s.sha256 FROM productions p "
        "JOIN sources s ON s.production_id=p.id WHERE p.id=%s::uuid RETURNING id::text",
        json.dumps(score), json.dumps(lyrics), json.dumps(visualizer), pid)[0][0]
    stack.sql("UPDATE sources SET media_kind='audio', duration_ms=2000 WHERE production_id=%s::uuid", pid)
    stack.sql("UPDATE productions SET status='needs_editing', duration_ms=2000, current_revision_id=%s::uuid WHERE id=%s::uuid",
              revision_id, pid)
    render = stack.staff.json("POST", f"/v1/revisions/{revision_id}/render",
                              {"accompaniment_mode": "demucs_no_vocals", "reviewed": True, "allow_empty_score": False})
    job_id = render["job"]["id"]

    stem_get = stack.proxy.fail(lambda m, p: m == "GET" and "/drums.wav" in p and "X-Amz-Signature" in p, 503, 2)
    client = stack.worker("worker-separated-recovery")
    failures = []
    real_fail = client.fail

    def recording_fail(job, error):
        answer = real_fail(job, error)
        failures.append((error.code, error.retryable, answer))
        # Neither a retryable failure nor its staging artifacts can create a
        # final package row/object. The API publishes only after full verification.
        assert stack.sql("SELECT count(*) FROM packages WHERE production_id=%s::uuid", pid)[0][0] == 0
        assert stack.sql("SELECT count(*) FROM assets WHERE production_id=%s::uuid AND storage_key LIKE 'packages/%%'", pid)[0][0] == 0
        return answer

    client.fail = recording_fail
    state = lambda: stack.sql("SELECT status::text, attempts FROM jobs WHERE id=%s::uuid", job_id)[0]  # noqa: E731
    run_until(client, render_dispatcher(client, tmp_path / "render"), lambda: state()[0] in ("succeeded", "failed"), timeout=180)
    assert stem_get["hits"] == 2
    assert [(code, retryable) for code, retryable, _ in failures] == [("storage_unavailable", True)] * 2
    assert state() == ("succeeded", 3)
    stored_output = stack.sql("SELECT output FROM jobs WHERE id=%s::uuid", job_id)[0][0]
    package_id = stored_output["published_package_id"]
    package = stack.staff.json("GET", f"/v1/packages/{package_id}")
    manifest = package["manifest"]
    assert package["accompaniment_mode"] == "demucs_no_vocals" and manifest["format_version"] == 2
    assert manifest["accompaniment"]["mix_version"] == MIX_VERSION
    assert manifest["accompaniment"]["stems"] == {name: {"sha256": descriptors[name]["sha256"],
                                                        "size_bytes": descriptors[name]["size_bytes"]}
                                                  for name in ("drums", "bass", "other")}
    assert "soundfont" not in manifest and "storage_key" not in json.dumps(manifest)
    assert stack.sql("SELECT count(*) FROM packages WHERE production_id=%s::uuid", pid)[0][0] == 1
    assert stack.sql("SELECT count(*) FROM assets WHERE production_id=%s::uuid AND storage_key LIKE 'packages/%%'", pid)[0][0] == 10
    print(f"[separated recovery] two storage failures, no partial package; attempt 3 published {package_id}")


def test_cleanup_continues_after_a_failing_step_and_reports_it():
    """A failing log close must not skip stopping the proxy; errors are aggregated."""
    class BrokenLog:
        def close(self):
            raise OSError("disk gone")

    class Proxy:
        closed = False

        def close(self):
            Proxy.closed = True

    stack = Stack.__new__(Stack)
    stack.process, stack.log, stack.proxy, stack.db_name = None, BrokenLog(), Proxy(), None
    with pytest.raises(RuntimeError, match="close API log"):
        stack.close()
    assert Proxy.closed and stack.proxy is None and stack.log is None
