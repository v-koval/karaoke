"""render_package completions get a long per-request timeout; every other call keeps the default."""

import json
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import httpx
import pytest

from karaoke_worker.api_client import ApiClient, ApiUnavailable, ClientConfig, Job
from karaoke_worker.main import classify_error, load_config

TOKEN = "t" * 40
JOB_ID = "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d"
PROD = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"


def job(kind):
    return Job(id=JOB_ID, kind=kind, production_id=PROD, revision_id=None, input_hash="ab" * 32, input={}, parameters={},
               attempt=1, lease_token="lease")


class Recorder:
    def __init__(self):
        self.timeouts = {}

    def __call__(self, request):
        self.timeouts[request.url.path.rsplit("/", 1)[-1]] = request.extensions["timeout"]
        return httpx.Response(200, json={})


@pytest.mark.parametrize("kind,read", [("render_package", 1800.0), ("render_preview", 30.0), ("ingest", 30.0),
                                       ("transcribe_score", 30.0)])
def test_long_timeout_only_for_render_package_completion(kind, read):
    rec = Recorder()
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token=TOKEN, worker_id="w"), transport=httpx.MockTransport(rec))
    j = job(kind)
    client.complete(j, {"a": 1})
    client.heartbeat(j)
    client.checkpoint(j, 10)
    assert rec.timeouts["complete"]["read"] == read and rec.timeouts["complete"]["write"] == read
    assert rec.timeouts["complete"]["connect"] == 10.0
    assert rec.timeouts["heartbeat"]["read"] == 30.0 and rec.timeouts["checkpoint"]["read"] == 30.0


def test_package_timeout_is_configurable():
    rec = Recorder()
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token=TOKEN, worker_id="w", package_complete_timeout=90.0),
                       transport=httpx.MockTransport(rec))
    client.complete(job("render_package"), {})
    assert rec.timeouts["complete"]["read"] == 90.0


def test_load_config_reads_package_timeout():
    env = {"WORKER_TOKEN": TOKEN}
    assert load_config(env).package_complete_timeout == 1800.0
    assert load_config(dict(env, KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S="120")).package_complete_timeout == 120.0
    for bad in ("0", "-1", "x"):
        with pytest.raises(SystemExit):
            load_config(dict(env, KARAOKE_PACKAGE_COMPLETE_TIMEOUT_S=bad))


class SlowHandler(BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        time.sleep(1.5)
        body = json.dumps({"id": JOB_ID, "status": "succeeded"}).encode()
        try:
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except OSError:
            pass

    def log_message(self, *args):
        pass


@pytest.fixture
def slow_api():
    server = ThreadingHTTPServer(("127.0.0.1", 0), SlowHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_address[1]}"
    server.shutdown()
    server.server_close()


def test_short_configured_package_timeout_is_a_retryable_api_unavailable(slow_api):
    client = ApiClient(ClientConfig(api_base=slow_api, worker_token=TOKEN, worker_id="w", connect_retries=0,
                                    package_complete_timeout=0.3))
    with pytest.raises(ApiUnavailable) as err:
        client.complete(job("render_package"), {})
    assert classify_error(err.value).retryable is True
    assert TOKEN not in str(err.value) and "lease" not in str(err.value)
    # the same slow API answers within the default 30 s for other completions
    client.complete(job("render_preview"), {})
    client.close()
