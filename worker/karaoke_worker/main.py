"""Worker process: poll the API for one job at a time and dispatch it.

Stage handlers are registered per job kind (media/ML stages arrive in later
tasks). A handler receives a :class:`JobContext` and returns a
:class:`HandlerResult`; the dispatcher heartbeats in the background every 30
seconds and publishes the result only while the lease is still held.

Logs carry only job id, kind, attempt and elapsed time (plus, for an
unexpected ``internal_error``, the traceback's file/line/function frames
without the exception message), never tokens, presigned URLs or job payloads.
"""

from __future__ import annotations

import logging
import os
import re
import signal
import socket
import threading
import time
import traceback
from dataclasses import dataclass, field
from typing import Any, Callable, Mapping

import httpx

from .api_client import (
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

log = logging.getLogger("karaoke_worker")

HEARTBEAT_INTERVAL = 30.0
POLL_INTERVAL = 2.0
_CODE = re.compile(r"^[a-z][a-z0-9_]{0,63}$")
_MAX_MESSAGE = 2000


@dataclass
class HandlerResult:
    output: Mapping[str, Any]
    assets: list[Mapping[str, Any]] = field(default_factory=list)
    warnings: list[Mapping[str, str]] = field(default_factory=list)


class UnsupportedJob(Exception):
    """Defensive: claims name supported kinds, so this means a bypassed contract."""

    code = "unsupported_kind"
    retryable = False

    def __init__(self, kind: str):
        self.message = f"This worker has no handler for job kind {kind!r}"
        super().__init__(self.message)


@dataclass
class JobContext:
    job: Job
    client: Any
    lease_lost: threading.Event = field(default_factory=threading.Event)

    def check(self) -> None:
        """Raise LeaseLost once the lease is gone; call between long steps."""
        if self.lease_lost.is_set():
            raise LeaseLost(409, "lease_lost", "Lease lost during processing")


Handler = Callable[[JobContext], HandlerResult]


class Dispatcher:
    def __init__(self, client: Any, handlers: Mapping[str, Handler], heartbeat_interval: float = HEARTBEAT_INTERVAL):
        self.client = client
        self.handlers = dict(handlers)
        self.heartbeat_interval = heartbeat_interval

    @property
    def supported_kinds(self) -> list[str]:
        """Kinds sent with every claim, so the API leases only these."""
        return sorted(self.handlers)

    def _heartbeat(self, ctx: JobContext, stop: threading.Event) -> None:
        while not stop.wait(self.heartbeat_interval):
            try:
                self.client.heartbeat(ctx.job)
            except LeaseLost:
                ctx.lease_lost.set()
                log.warning("job %s kind=%s attempt=%d lease lost", ctx.job.id, ctx.job.kind, ctx.job.attempt)
                return
            except Exception as exc:  # transient: the lease outlives several missed beats
                log.warning("job %s heartbeat failed: %s", ctx.job.id, type(exc).__name__)

    def dispatch(self, job: Job) -> None:
        handler = self.handlers.get(job.kind)
        if handler is None:
            raise UnsupportedJob(job.kind)
        started = time.monotonic()
        log.info("job %s kind=%s attempt=%d started", job.id, job.kind, job.attempt)
        ctx = JobContext(job=job, client=self.client)
        stop = threading.Event()
        beat = threading.Thread(target=self._heartbeat, args=(ctx, stop), name=f"heartbeat-{job.id}", daemon=True)
        beat.start()
        try:
            result = handler(ctx)
        finally:
            stop.set()
            beat.join()
        ctx.check()
        if not isinstance(result, HandlerResult):
            result = HandlerResult(output=dict(result))
        self.client.complete(job, result.output, warnings=result.warnings, assets=result.assets)
        log.info("job %s kind=%s attempt=%d completed elapsed=%.1fs", job.id, job.kind, job.attempt, time.monotonic() - started)


def classify_error(exc: BaseException) -> WorkerError:
    """Map an exception to the structured worker error body.

    Stage errors and :class:`StorageError` (anything with string
    ``code``/``message`` and bool ``retryable`` attributes) keep their
    classification. Connection and API
    availability problems are retryable. Anything else is a nonretryable
    ``internal_error`` whose message names only the exception type, so
    secrets in exception text never reach the API.
    """
    code, message, retryable = getattr(exc, "code", None), getattr(exc, "message", None), getattr(exc, "retryable", None)
    if isinstance(code, str) and _CODE.match(code) and isinstance(message, str) and message.strip() and isinstance(retryable, bool):
        return WorkerError(code, message[:_MAX_MESSAGE], retryable)
    if isinstance(exc, (ApiUnavailable, httpx.TransportError, ConnectionError, TimeoutError)):
        return WorkerError("connection_error", f"Connection problem during processing ({type(exc).__name__})", True)
    if isinstance(exc, ServerError):
        return WorkerError("api_error", f"The API answered HTTP {exc.status}", True)
    return WorkerError("internal_error", f"Unexpected worker error ({type(exc).__name__})", False)


def code_location(exc: BaseException) -> str:
    """The traceback frames (file, line, function) of ``exc`` without its
    message or source lines, which may contain tokens or signed URLs."""
    frames = traceback.extract_tb(exc.__traceback__)
    return "\n".join(f'  File "{f.filename}", line {f.lineno}, in {f.name}' for f in frames)


def run_forever(config: ClientConfig, client: Any, dispatcher: Any) -> None:
    """Claim and dispatch one job at a time until the client is stopped.

    Claims name the dispatcher's supported kinds; jobs of other kinds stay
    queued for a worker that supports them instead of failing here.
    """
    kinds = list(dispatcher.supported_kinds)
    if not kinds:
        raise SystemExit("worker has no stage handlers")
    while not client.stopped:
        try:
            job = client.claim(kinds)
        except (ApiUnavailable, ServerError) as exc:
            log.warning("claim failed: %s", type(exc).__name__)
            client.interruptible_sleep(POLL_INTERVAL)
            continue
        if job is None:
            client.interruptible_sleep(POLL_INTERVAL)
            continue
        started = time.monotonic()
        try:
            dispatcher.dispatch(job)
        except LeaseLost:
            log.warning("job %s kind=%s attempt=%d abandoned: lease lost elapsed=%.1fs", job.id, job.kind, job.attempt, time.monotonic() - started)
        except Exception as exc:
            error = classify_error(exc)
            log.warning("job %s kind=%s attempt=%d failed code=%s retryable=%s elapsed=%.1fs",
                        job.id, job.kind, job.attempt, error.code, error.retryable, time.monotonic() - started)
            if error.code == "internal_error":
                log.warning("job %s %s at:\n%s", job.id, type(exc).__name__, code_location(exc))
            try:
                client.fail(job, error)
            except LeaseLost:
                log.warning("job %s: lease lost before failure was recorded", job.id)
            except Exception as fail_exc:
                log.warning("job %s: could not record failure: %s", job.id, type(fail_exc).__name__)


def load_config(env: Mapping[str, str] = os.environ) -> ClientConfig:
    token = env.get("WORKER_TOKEN", "")
    if len(token) < 32:
        raise SystemExit("WORKER_TOKEN must be set (at least 32 characters)")
    raw = env.get("KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S") or "1800"
    try:
        package_timeout = float(raw)
    except ValueError:
        package_timeout = 0.0
    if not package_timeout > 0 or package_timeout == float("inf"):
        raise SystemExit("KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S must be a positive number of seconds")
    return ClientConfig(
        api_base=env.get("KARAOKE_API_URL", "http://localhost:8080"),
        worker_token=token,
        worker_id=env.get("WORKER_ID") or f"{socket.gethostname()}-{os.getpid()}"[:128],
        package_complete_timeout=package_timeout,
    )


def default_handlers(env: Mapping[str, str] = os.environ) -> dict[str, Handler]:
    """Stage handlers: CPU ingest, separation, lyrics, score, previews and package rendering."""
    from .pipeline import Settings, make_handlers

    return make_handlers(Settings.from_env(env))


def configure_logging() -> None:
    """INFO for the worker; HTTP client libraries only from WARNING, because
    httpx logs every request URL (presigned query strings included) at INFO."""
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    logging.getLogger("karaoke_worker").setLevel(logging.INFO)
    for name in ("httpx", "httpcore"):
        logging.getLogger(name).setLevel(logging.WARNING)


def main() -> None:
    configure_logging()
    config = load_config()
    client = ApiClient(config)

    def stop(signum: int, _frame: Any) -> None:
        log.info("signal %d received; stopping after the current job", signum)
        client.stop()

    signal.signal(signal.SIGINT, stop)
    signal.signal(signal.SIGTERM, stop)
    try:
        run_forever(config, client, Dispatcher(client, default_handlers()))
    except RequestRejected as exc:
        raise SystemExit(f"worker stopped: {exc}") from None
    finally:
        client.close()


if __name__ == "__main__":
    # Under ``python -m`` this file runs as ``__main__``, a second copy of the
    # module; the stages import karaoke_worker.main, so run that copy's main()
    # or HandlerResult/LeaseLost checks would compare different classes.
    from karaoke_worker.main import main as _package_main

    _package_main()
