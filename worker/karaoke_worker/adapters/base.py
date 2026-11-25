"""Structured stage errors and the one bounded subprocess runner.

Every external tool (FFprobe, FFmpeg, Demucs) runs through :func:`run_bounded`:
an argument list (never a shell), its own process group, a wall-clock timeout,
cooperative cancellation and at most ``max_capture`` bytes of captured stdout
and stderr each. Captured output is returned to the caller but never placed in
error messages, so local paths and tool chatter do not reach the API.

Classification: a timeout or a cancellation (lease lost) is retryable, since
another attempt may succeed. A missing executable and a nonzero exit are
deterministic for the same input and are not retryable.
"""

from __future__ import annotations

import os
import re
import signal
import subprocess
import threading
import time
from pathlib import Path
from typing import IO, Mapping, Sequence

MAX_CAPTURE = 64 * 1024
_KILL_GRACE = 5.0
_POLL = 0.1
_CODE = re.compile(r"^[a-z][a-z0-9_]{0,63}$")
_CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f\x7f]")
_MAX_MESSAGE = 2000


class StageError(Exception):
    """A structured stage failure, reported to the API as-is by classify_error."""

    def __init__(self, code: str, message: str, retryable: bool = False):
        if not isinstance(code, str) or not _CODE.match(code):
            raise ValueError(f"stage error code must be snake_case: {code!r}")
        text = _CONTROL.sub(" ", str(message)).strip()[:_MAX_MESSAGE] or code
        self.code, self.message, self.retryable = code, text, bool(retryable)
        super().__init__(self.message)

    def __repr__(self) -> str:
        return f"StageError({self.code!r}, retryable={self.retryable})"


def _drain(stream: IO[bytes], sink: bytearray, limit: int) -> None:
    """Read a pipe to EOF, keeping only the first ``limit`` bytes."""
    try:
        for chunk in iter(lambda: stream.read(65536), b""):
            room = limit - len(sink)
            if room > 0:
                sink.extend(chunk[:room])
    except (OSError, ValueError):
        pass
    finally:
        try:
            stream.close()
        except OSError:
            pass


def _popen_group_kwargs() -> dict:
    if os.name == "nt":
        return {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP}
    return {"start_new_session": True}


def _kill_group(proc: subprocess.Popen) -> None:
    """Terminate the spawned process and its descendants, nothing else."""
    if proc.poll() is not None:
        return
    if os.name == "nt":
        try:
            subprocess.run(["taskkill", "/T", "/F", "/PID", str(proc.pid)], stdin=subprocess.DEVNULL,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=_KILL_GRACE, check=False)
        except (OSError, subprocess.SubprocessError):
            pass
        if proc.poll() is None:
            proc.kill()
    else:
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except (ProcessLookupError, PermissionError):
            pass
        try:
            proc.wait(_KILL_GRACE)
            return
        except subprocess.TimeoutExpired:
            pass
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass
    try:
        proc.wait(_KILL_GRACE)
    except subprocess.TimeoutExpired:
        pass


def run_bounded(
    command: Sequence[str],
    timeout: float,
    cancel_event: threading.Event | None = None,
    *,
    failure_code: str = "process_failed",
    cwd: Path | None = None,
    env: Mapping[str, str] | None = None,
    max_capture: int = MAX_CAPTURE,
) -> subprocess.CompletedProcess:
    """Run ``command`` without a shell and return its (bounded) output.

    Raises :class:`StageError`: ``tool_unavailable`` (not retryable) when the
    executable cannot be started, ``process_timeout`` / ``process_cancelled``
    (retryable) after killing the process group, and ``failure_code`` (not
    retryable) for a nonzero exit. On POSIX a death by signal that this
    function did not send is ``process_interrupted`` (retryable).
    """
    if not isinstance(command, (list, tuple)) or not command or not all(isinstance(a, str) and a for a in command):
        raise ValueError("command must be a non-empty list of strings")
    tool = Path(command[0]).name
    try:
        proc = subprocess.Popen(
            list(command), stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            cwd=cwd, env=dict(env) if env is not None else None, shell=False, **_popen_group_kwargs(),
        )
    except (FileNotFoundError, PermissionError, NotADirectoryError):
        raise StageError("tool_unavailable", f"{tool} could not be started; is it installed?", False) from None

    out, err = bytearray(), bytearray()
    readers = [threading.Thread(target=_drain, args=(proc.stdout, out, max_capture), daemon=True),
               threading.Thread(target=_drain, args=(proc.stderr, err, max_capture), daemon=True)]
    for r in readers:
        r.start()
    deadline = time.monotonic() + timeout
    outcome = None
    try:
        while proc.poll() is None:
            if cancel_event is not None and cancel_event.is_set():
                outcome = "cancelled"
                break
            if time.monotonic() >= deadline:
                outcome = "timeout"
                break
            try:
                proc.wait(_POLL)
            except subprocess.TimeoutExpired:
                pass
    finally:
        if proc.poll() is None:
            _kill_group(proc)
        for r in readers:
            r.join(_KILL_GRACE)

    if outcome == "cancelled":
        raise StageError("process_cancelled", f"{tool} was cancelled", True)
    if outcome == "timeout":
        raise StageError("process_timeout", f"{tool} exceeded its {timeout:g}s time limit", True)
    rc = proc.returncode
    if rc < 0:
        raise StageError("process_interrupted", f"{tool} was interrupted by signal {-rc}", True)
    if rc != 0:
        raise StageError(failure_code, f"{tool} exited with status {rc}", False)
    return subprocess.CompletedProcess(list(command), rc, bytes(out), bytes(err))
