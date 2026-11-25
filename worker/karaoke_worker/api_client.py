"""Typed HTTP client for the API's internal worker protocol.

Retry policy (explicit and bounded):

* Connection failures where the request never reached the API
  (``httpx.ConnectError`` / ``httpx.ConnectTimeout``) are retried up to
  ``connect_retries`` times with a linear, interruptible back-off.
* Every other transport failure (read/write timeouts, dropped connections) is
  raised as :class:`ApiUnavailable` without retry, because a non-idempotent
  call may already have been applied. The lease protocol makes the outcome
  safe: a repeated completion is answered with 409 ``lease_lost``.
* 4xx responses are deterministic and never retried: 409 ``lease_lost`` raises
  :class:`LeaseLost`, anything else :class:`RequestRejected`.
* 5xx responses raise :class:`ServerError` without retry; the caller decides.

Secrets: the worker token, lease tokens and presigned URLs (whose query string
is a credential) never appear in exception messages, reprs or logs.
"""

from __future__ import annotations

import hashlib
import re
import threading
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable, Iterable, Mapping

import httpx

_MAX_MESSAGE = 500

# Every job kind the API knows (the job_kind enum). A worker claims only the
# kinds it has handlers for; other queued jobs stay queued for other workers.
JOB_KINDS = frozenset({"ingest", "separate", "transcribe_lyrics", "transcribe_score", "render_preview", "render_package"})


@dataclass(frozen=True)
class ClientConfig:
    api_base: str
    worker_token: str = field(repr=False)
    worker_id: str
    timeout: float = 30.0
    connect_retries: int = 3
    retry_backoff: float = 1.0
    # render_package completions verify, copy and re-hash every package object
    # before answering, so they get their own (long) read/write timeout. All
    # other calls keep ``timeout``. A timeout is still ApiUnavailable (retryable).
    package_complete_timeout: float = 1800.0


@dataclass(frozen=True)
class Job:
    id: str
    kind: str
    production_id: str
    revision_id: str | None
    input_hash: str
    input: Mapping[str, Any]
    parameters: Mapping[str, Any]
    attempt: int
    lease_token: str = field(repr=False)

    @classmethod
    def from_claim(cls, body: Mapping[str, Any]) -> "Job":
        try:
            job = cls(
                id=str(body["id"]),
                kind=str(body["kind"]),
                production_id=str(body["production_id"]),
                revision_id=body.get("revision_id"),
                input_hash=body["input_hash"],
                input=dict(body["input"]),
                parameters=dict(body["parameters"]),
                attempt=int(body.get("attempt", 1)),
                lease_token=str(body["lease_token"]),
            )
        except (KeyError, TypeError, ValueError):
            raise RequestRejected(200, "invalid_claim", "Claim response is missing required fields") from None
        if not isinstance(job.input_hash, str) or not job.input_hash:
            raise RequestRejected(200, "invalid_claim", "Claim response is missing required fields")
        return job


@dataclass(frozen=True)
class WorkerError:
    code: str
    message: str
    retryable: bool


class ApiError(Exception):
    """An HTTP error answered by the API. Never carries tokens."""

    def __init__(self, status: int, code: str, message: str):
        self.status, self.code, self.message = status, code, message[:_MAX_MESSAGE]
        super().__init__(status, code)

    def __str__(self) -> str:
        return f"API {self.status} {self.code}"


class LeaseLost(ApiError):
    """The lease is no longer held: stop work and never publish results."""


class RequestRejected(ApiError):
    """A deterministic 4xx rejection; retrying the same request cannot help."""


class ServerError(ApiError):
    """A 5xx answer from the API."""


class ApiUnavailable(Exception):
    """The API could not be reached."""


def _storage_fault(status: int) -> tuple[str, bool]:
    """Classify an object-storage HTTP status as (code, retryable).

    5xx, 408 and 429 are transient. 403 is retryable because the usual cause is
    an expired presigned URL, and a new job attempt signs fresh URLs. Other 4xx
    (400, 404, ...) are deterministic.
    """
    if status >= 500:
        return "storage_unavailable", True
    if status == 408:
        return "storage_timeout", True
    if status == 429:
        return "storage_throttled", True
    if status == 403:
        return "storage_access_denied", True
    if status == 404:
        return "storage_not_found", False
    return "storage_rejected", False


class StorageError(Exception):
    """Object storage answered a presigned request with an error status.

    Exposes ``code``/``message``/``retryable`` like stage errors so the worker
    reports it as-is. The message names only the operation and status, never
    the presigned URL or any token. There is no inner retry of the same URL;
    retryable faults use the job's own attempt budget.
    """

    def __init__(self, operation: str, status: int):
        self.operation, self.status = operation, status
        self.code, self.retryable = _storage_fault(status)
        self.message = f"Object storage {operation} failed with HTTP {status}"
        super().__init__(self.message)


_SAFE_CODE = re.compile(r"^[a-z][a-z0-9_]{0,63}$")


def _scrub(text: str, *secrets: str) -> str:
    for s in secrets:
        if s:
            text = text.replace(s, "[redacted]")
    return text


class ApiClient:
    def __init__(
        self,
        config: ClientConfig,
        transport: httpx.BaseTransport | None = None,
        sleep: Callable[[float], Any] | None = None,
    ):
        self.config = config
        self._stop = threading.Event()
        self._sleep = sleep or self.interruptible_sleep
        timeout = httpx.Timeout(config.timeout, connect=min(10.0, config.timeout))
        self._http = httpx.Client(
            base_url=config.api_base.rstrip("/"),
            headers={"Authorization": "Bearer " + config.worker_token},
            timeout=timeout,
            transport=transport,
        )
        # Presigned object URLs must never receive the worker bearer token.
        self._storage = httpx.Client(timeout=httpx.Timeout(300.0, connect=10.0), transport=transport)

    # ---- lifecycle ----

    @property
    def stopped(self) -> bool:
        return self._stop.is_set()

    def stop(self) -> None:
        self._stop.set()

    def interruptible_sleep(self, seconds: float) -> bool:
        """Sleep up to ``seconds``; return False if stopped meanwhile."""
        return not self._stop.wait(seconds)

    def close(self) -> None:
        self._http.close()
        self._storage.close()

    # ---- transport ----

    def _send(self, client: httpx.Client, method: str, url: str, **kw: Any) -> httpx.Response:
        attempts = 1 + max(0, self.config.connect_retries)
        for attempt in range(1, attempts + 1):
            try:
                return client.request(method, url, **kw)
            except (httpx.ConnectError, httpx.ConnectTimeout):
                if attempt == attempts or self.stopped:
                    break
                self._sleep(self.config.retry_backoff * attempt)
            except httpx.TransportError as exc:
                raise ApiUnavailable(f"{method} request failed: {type(exc).__name__}") from None
        raise ApiUnavailable(f"could not connect after {attempts} attempts")

    def _call(self, path: str, body: Mapping[str, Any], secrets: Iterable[str] = (), timeout: httpx.Timeout | None = None) -> dict | None:
        kw: dict[str, Any] = {"json": body}
        if timeout is not None:
            kw["timeout"] = timeout
        resp = self._send(self._http, "POST", path, **kw)
        if resp.status_code == 204:
            return None
        if 200 <= resp.status_code < 300:
            return resp.json()
        code, message = "http_error", resp.reason_phrase or ""
        try:
            problem = resp.json()
            if isinstance(problem, dict):
                if isinstance(problem.get("code"), str) and _SAFE_CODE.match(problem["code"]):
                    code = problem["code"]
                if isinstance(problem.get("message"), str):
                    message = problem["message"]
        except ValueError:
            pass
        message = _scrub(message, self.config.worker_token, *secrets)
        status = resp.status_code
        if status == 409 and code == "lease_lost":
            raise LeaseLost(status, code, message)
        if 400 <= status < 500:
            raise RequestRejected(status, code, message)
        raise ServerError(status, code, message)

    def _job_call(self, job: Job, action: str, body: Mapping[str, Any], timeout: httpx.Timeout | None = None) -> dict | None:
        return self._call(f"/internal/v1/jobs/{job.id}/{action}", {"lease_token": job.lease_token, **body}, (job.lease_token,), timeout)

    # ---- protocol ----

    def claim(self, kinds: Iterable[str]) -> Job | None:
        """Lease the oldest available job of one of ``kinds`` (sent sorted)."""
        wanted = sorted(set(kinds))
        if not wanted or not all(k in JOB_KINDS for k in wanted):
            raise ValueError("claim needs at least one known job kind")
        body = self._call("/internal/v1/jobs/claim", {"worker_id": self.config.worker_id, "kinds": wanted})
        return None if body is None else Job.from_claim(body)

    def heartbeat(self, job: Job) -> str:
        body = self._job_call(job, "heartbeat", {}) or {}
        return str(body.get("lease_expires_at", ""))

    def revision(self, job: Job) -> dict:
        """The job's exact immutable revision (score, lyrics, visualizer), authorized by the lease."""
        body = self._job_call(job, "revision", {})
        if not isinstance(body, dict):
            raise RequestRejected(200, "invalid_revision_response", "Revision response is not an object")
        return body

    def checkpoint(self, job: Job, progress: int, warnings: Iterable[Mapping[str, str]] = (), assets: Iterable[Mapping[str, Any]] = ()) -> None:
        self._job_call(job, "checkpoint", {"progress": int(progress), "warnings": list(warnings), "assets": list(assets)})

    def complete(self, job: Job, output: Mapping[str, Any], warnings: Iterable[Mapping[str, str]] = (), assets: Iterable[Mapping[str, Any]] = ()) -> None:
        timeout = None
        if job.kind == "render_package":
            t = self.config.package_complete_timeout
            timeout = httpx.Timeout(t, connect=min(10.0, t))
        self._job_call(job, "complete", {"output": dict(output), "warnings": list(warnings), "assets": list(assets)}, timeout)

    def fail(self, job: Job, error: WorkerError) -> dict:
        body = {"code": error.code, "message": error.message, "retryable": bool(error.retryable)}
        return self._job_call(job, "fail", body) or {}

    def sign(self, job: Job, key: str, operation: str, content_type: str | None = None, size: int | None = None) -> dict:
        body: dict[str, Any] = {"job_id": job.id, "lease_token": job.lease_token, "key": key, "operation": operation}
        if operation == "PUT":
            body["content_type"] = content_type
            body["size"] = size
        signed = self._call("/internal/v1/assets/sign", body, (job.lease_token,))
        if not signed or not isinstance(signed.get("url"), str):
            raise RequestRejected(200, "invalid_signature_response", "Sign response has no URL")
        return signed

    def download(self, job: Job, key: str, dest: Path) -> Path:
        """Stream one object of the job's production to ``dest``."""
        signed = self.sign(job, key, "GET")
        dest = Path(dest)
        tmp = dest.with_name(dest.name + ".part")
        try:
            with self._storage.stream("GET", signed["url"], headers=signed.get("headers") or {}) as resp:
                if resp.status_code != 200:
                    raise StorageError("GET", resp.status_code)
                with open(tmp, "wb") as fh:
                    for chunk in resp.iter_bytes():
                        fh.write(chunk)
        except httpx.TransportError as exc:
            tmp.unlink(missing_ok=True)
            raise ApiUnavailable(f"storage GET failed: {type(exc).__name__}") from None
        except BaseException:
            tmp.unlink(missing_ok=True)
            raise
        tmp.replace(dest)
        return dest

    def upload(self, job: Job, key: str, path: Path, content_type: str, kind: str = "artifact") -> dict:
        """Upload ``path`` to ``key`` and return its asset metadata."""
        path = Path(path)
        digest = hashlib.sha256()
        size = 0
        with open(path, "rb") as fh:
            for chunk in iter(lambda: fh.read(1 << 20), b""):
                digest.update(chunk)
                size += len(chunk)
        signed = self.sign(job, key, "PUT", content_type=content_type, size=size)
        headers = dict(signed.get("headers") or {})
        headers.setdefault("Content-Type", content_type)
        # The signature covers Content-Length; stream the file with that exact
        # length instead of chunked encoding.
        headers["Content-Length"] = str(size)
        try:
            with open(path, "rb") as fh:
                resp = self._storage.request("PUT", signed["url"], content=fh, headers=headers)
        except httpx.TransportError as exc:
            raise ApiUnavailable(f"storage PUT failed: {type(exc).__name__}") from None
        if not 200 <= resp.status_code < 300:
            raise StorageError("PUT", resp.status_code)
        return {"kind": kind, "storage_key": key, "mime": content_type, "size_bytes": size, "sha256": digest.hexdigest()}
