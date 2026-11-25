import sys
import threading
import time

import pytest

from karaoke_worker.adapters.base import MAX_CAPTURE, StageError, run_bounded
from karaoke_worker.main import classify_error


def py(code):
    return [sys.executable, "-c", code]


def test_run_bounded_returns_completed_process():
    done = run_bounded(py("import sys; sys.stdout.write('out'); sys.stderr.write('err')"), timeout=30, cancel_event=None)
    assert done.returncode == 0
    assert done.stdout == b"out" and done.stderr == b"err"


def test_run_bounded_caps_captured_output():
    done = run_bounded(py("import sys; sys.stdout.write('x' * 300000); sys.stderr.write('y' * 300000)"), timeout=30, cancel_event=None)
    assert len(done.stdout) == MAX_CAPTURE and len(done.stderr) == MAX_CAPTURE


def test_run_bounded_larger_capture_when_asked():
    done = run_bounded(py("import sys; sys.stdout.write('x' * 100000)"), timeout=30, cancel_event=None, max_capture=1 << 20)
    assert len(done.stdout) == 100000


def test_nonzero_exit_is_nonretryable_stage_error_without_output():
    with pytest.raises(StageError) as info:
        run_bounded(py("import sys; sys.stderr.write('secret-path'); sys.exit(3)"), timeout=30, cancel_event=None, failure_code="ffmpeg_failed")
    err = info.value
    assert (err.code, err.retryable) == ("ffmpeg_failed", False)
    assert "3" in err.message and "secret-path" not in err.message


def test_timeout_kills_process_and_is_retryable():
    started = time.monotonic()
    with pytest.raises(StageError) as info:
        run_bounded(py("import time; time.sleep(60)"), timeout=0.5, cancel_event=None)
    assert time.monotonic() - started < 20
    assert (info.value.code, info.value.retryable) == ("process_timeout", True)


def test_cancel_event_terminates_process_and_is_retryable():
    cancel = threading.Event()
    threading.Timer(0.3, cancel.set).start()
    started = time.monotonic()
    with pytest.raises(StageError) as info:
        run_bounded(py("import time; time.sleep(60)"), timeout=120, cancel_event=cancel)
    assert time.monotonic() - started < 20
    assert (info.value.code, info.value.retryable) == ("process_cancelled", True)


def test_missing_executable_is_nonretryable():
    with pytest.raises(StageError) as info:
        run_bounded(["definitely-not-a-real-tool-xyz", "-h"], timeout=5, cancel_event=None)
    assert (info.value.code, info.value.retryable) == ("tool_unavailable", False)


@pytest.mark.parametrize("command", [[], "ffmpeg -i x", ["ok", 1]])
def test_command_must_be_list_of_strings(command):
    with pytest.raises(ValueError):
        run_bounded(command, timeout=5, cancel_event=None)


def test_stage_error_is_sanitized_and_classified():
    err = StageError("missing_audio", "no audio\x00 stream\n" + "m" * 5000, retryable=False)
    assert "\x00" not in err.message and len(err.message) <= 2000
    classified = classify_error(err)
    assert (classified.code, classified.message, classified.retryable) == ("missing_audio", err.message, False)
    with pytest.raises(ValueError):
        StageError("Bad Code", "m", False)
