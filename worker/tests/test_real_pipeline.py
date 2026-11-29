"""Real CPU acceptance against a running API + worker + PostgreSQL + MinIO.

Nothing here is mocked: the fixture is uploaded through the API's presigned
PUT, the worker container runs FFmpeg, Demucs, faster-whisper and the selected
Basic Pitch or pinned MR-MT3 score transcriber, and the published package is
downloaded and checked byte for byte. The test
plays the editor through the same revision API the UI uses (note, General
MIDI program and word boundary edits), renders a preview and the package,
and validates the package (schema, hashes, sizes, durations, streams) and
that ``final.mp4`` carries only the synthesized accompaniment.

Run against the acceptance stack (see docs/operations.md, "Real acceptance"):

    KARAOKE_ACCEPT_URL=http://localhost:18180 \\
    KARAOKE_ACCEPT_ADMIN_EMAIL=... KARAOKE_ACCEPT_ADMIN_PASSWORD=... \\
    KARAOKE_ACCEPT_SOUNDFONT=/path/FluidR3_GM.sf2 \\
    uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s

Fixtures come from ``scripts/generate_fixtures.py`` (``KARAOKE_ACCEPT_FIXTURES``,
default ``web/e2e/fixtures``). ffmpeg/ffprobe must be on PATH. Without
``KARAOKE_ACCEPT_URL`` the test is skipped and reported as skipped.
"""

from __future__ import annotations

import copy
import hashlib
import io
import json
import os
import shutil
import subprocess
import time
import uuid
import zipfile
from pathlib import Path

import httpx
import numpy as np
import pytest

from karaoke_worker.contracts import validate_contract

pytestmark = pytest.mark.slow

ROOT = Path(__file__).resolve().parents[2]
URL = os.environ.get("KARAOKE_ACCEPT_URL", "").rstrip("/")
FIXTURES = Path(os.environ.get("KARAOKE_ACCEPT_FIXTURES", ROOT / "web" / "e2e" / "fixtures"))
PIPELINE_TIMEOUT_S = float(os.environ.get("KARAOKE_ACCEPT_TIMEOUT_S", "2400"))
CASES = [("ru-audio.wav", "audio/wav", "ru", "audio"), ("en-video.mp4", "video/mp4", "en", "video")]
PACKAGE_PATHS = {"cover.jpg", "audio/accompaniment.flac", "audio/accompaniment.m4a", "video/final.mp4", "score/score.mid",
                 "score/score.musicxml", "lyrics/cues.vtt", "lyrics/words.json", "visualizer.json"}
PIPELINE = ["ingest", "separate", "transcribe_lyrics", "transcribe_score"]


def _require(name: str) -> str:
    value = os.environ.get(name, "")
    if not value:
        pytest.fail(f"{name} is required when KARAOKE_ACCEPT_URL is set")
    return value


class Api:
    """Staff session against the real API (cookies + CSRF header)."""

    def __init__(self, base: str):
        self.http = httpx.Client(base_url=base, timeout=60, follow_redirects=False)

    def login(self, email: str, password: str) -> dict:
        r = self.http.post("/v1/auth/login", json={"email": email, "password": password})
        assert r.status_code == 200, r.text
        return r.json()

    def _csrf(self) -> dict:
        return {"X-CSRF-Token": self.http.cookies.get("karaoke_csrf", "")}

    def get(self, path: str, **kw) -> httpx.Response:
        return self.http.get(path, **kw)

    def post(self, path: str, body: dict | None = None) -> httpx.Response:
        return self.http.post(path, json=body or {}, headers=self._csrf())

    def json(self, method: str, path: str, body: dict | None = None, ok=(200, 201, 202)) -> dict:
        r = self.get(path) if method == "GET" else self.post(path, body)
        assert r.status_code in ok, f"{method} {path}: {r.status_code} {r.text}"
        return r.json()

    def signed_get(self, path: str) -> bytes:
        r = self.get(path)
        assert r.status_code == 302, f"{path}: {r.status_code} {r.text}"
        media = httpx.get(r.headers["location"], timeout=120)
        assert media.status_code == 200, media.status_code
        return media.content


def _put(ticket: dict, body: bytes) -> None:
    r = httpx.request(ticket["method"], ticket["url"], headers=ticket["headers"], content=body, timeout=600)
    assert r.status_code == 200, f"PUT {r.status_code} {r.text[:200]}"


def ensure_soundfont(api: Api, path: Path) -> dict:
    data = path.read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    for sf in api.json("GET", "/v1/soundfonts")["items"]:
        if sf["sha256"] == digest:
            return sf
    ticket = api.json("POST", "/v1/soundfonts/upload", {"filename": path.name, "size": len(data), "name": "FluidR3_GM",
                                                         "version": "3.1-5.3 (Debian fluid-soundfont-gm)",
                                                         "license_text": "MIT License. Copyright (c) Frank Wen. "
                                                                         "Debian package fluid-soundfont-gm 3.1-5.3."})
    _put(ticket, data)
    return api.json("POST", "/v1/soundfonts/complete", {"key": ticket["key"]})["soundfont"]


def wait_for(api: Api, production: str, wanted: set[str], timeout: float) -> tuple[dict, list[dict]]:
    deadline, last = time.monotonic() + timeout, None
    while True:
        prod = api.json("GET", f"/v1/productions/{production}")
        jobs = api.json("GET", f"/v1/jobs?production_id={production}")["items"]
        state = (prod["status"], tuple((j["kind"], j["status"], j["progress"]) for j in jobs))
        if state != last:
            print(f"  {time.strftime('%H:%M:%S')} {prod['status']}: " + ", ".join(f"{k}={s}/{p}%" for k, s, p in state[1]), flush=True)
            last = state
        if prod["status"] in wanted:
            return prod, jobs
        failed = [j for j in jobs if j["status"] in ("failed", "cancelled")]
        if prod["status"] in ("failed", "cancelled") or failed:
            pytest.fail(f"production {prod['status']}; jobs: {json.dumps(jobs, ensure_ascii=False)[:4000]}")
        if time.monotonic() > deadline:
            pytest.fail(f"timed out after {timeout:.0f}s in {prod['status']}; jobs: {json.dumps(jobs)[:4000]}")
        time.sleep(3)


def wait_job(api: Api, production: str, job_id: str, timeout: float) -> dict:
    deadline = time.monotonic() + timeout
    while True:
        job = next(j for j in api.json("GET", f"/v1/jobs?production_id={production}")["items"] if j["id"] == job_id)
        if job["status"] == "succeeded":
            return job
        if job["status"] in ("failed", "cancelled"):
            pytest.fail(f"job {job['kind']} {job['status']}: {job['error']}")
        if time.monotonic() > deadline:
            pytest.fail(f"job {job['kind']} timed out in {job['status']}")
        time.sleep(2)


def seconds(job: dict) -> float:
    from datetime import datetime
    parse = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))  # noqa: E731
    return (parse(job["completed_at"]) - parse(job["created_at"])).total_seconds()


def ffprobe(path: Path) -> dict:
    out = subprocess.run(["ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", str(path)],
                         check=True, capture_output=True, text=True).stdout
    return json.loads(out)


def pcm(path: Path, rate: int = 16000) -> np.ndarray:
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", str(path), "-map", "0:a:0", "-ac", "1", "-ar", str(rate), "-f", "f32le", "-"],
                         check=True, capture_output=True).stdout
    return np.frombuffer(raw, dtype="<f4").astype(np.float64)


def correlation(a: np.ndarray, b: np.ndarray) -> float:
    n = min(len(a), len(b))
    a, b = a[:n] - a[:n].mean(), b[:n] - b[:n].mean()
    denom = float(np.linalg.norm(a) * np.linalg.norm(b))
    return float(a @ b / denom) if denom else 0.0


NOTE_PITCH, NEW_PROGRAM = 72, 40  # added C5; GM program 41 (Violin)


def edited_track(score: dict) -> dict:
    """An unmuted pitched track whose GM program can still change to the test target."""
    pitched = [t for t in score["tracks"]
               if t["kind"] == "pitched" and not t["muted"] and t["program"] != NEW_PROGRAM]
    assert pitched, "No audible pitched track can demonstrate a GM program edit"
    return next((t for t in pitched if t["name"] == "Other"), None) or max(pitched, key=lambda t: len(t["notes"]))


def add_note(score: dict) -> dict:
    score = copy.deepcopy(score)
    beat = round(60000 / score["tempos"][0]["bpm"])
    edited_track(score)["notes"].append({"id": str(uuid.uuid4()), "pitch": NOTE_PITCH, "start_ms": 0,
                                         "duration_ms": min(beat, score["duration_ms"]), "velocity": 110})
    return score


def change_program(score: dict) -> dict:
    score = copy.deepcopy(score)
    track = edited_track(score)
    assert track["program"] != NEW_PROGRAM, "fixture track already uses the edited program"
    track["program"] = NEW_PROGRAM
    return score


def edit_word(lyrics: dict) -> tuple[dict, dict | None]:
    lyrics = copy.deepcopy(lyrics)
    for line in lyrics["lines"]:
        if line["words"]:
            word = line["words"][0]
            if word["end_ms"] - word["start_ms"] >= 2:
                old_end = word["end_ms"]
                word["end_ms"] = word["start_ms"] + (old_end - word["start_ms"]) // 2
                return lyrics, {"line": line["id"], "text": word["text"], "start_ms": word["start_ms"], "old_end_ms": old_end,
                                "end_ms": word["end_ms"]}
    return lyrics, None


def relative_difference(a: np.ndarray, b: np.ndarray) -> float:
    """||a - b|| / max(||a||, ||b||) over the common length (0 = identical)."""
    n = min(len(a), len(b))
    a, b = a[:n], b[:n]
    scale = max(float(np.linalg.norm(a)), float(np.linalg.norm(b)), 1e-9)
    return float(np.linalg.norm(a - b)) / scale


def midi_track(mid_bytes: bytes, name: str, channel: int) -> tuple[set[int], list[tuple[int, int]]]:
    """Program changes and (absolute tick, pitch) note-ons for one named MIDI track and channel."""
    import mido

    mid = mido.MidiFile(file=io.BytesIO(mid_bytes))
    for track in mid.tracks:
        named = any(m.type == "track_name" and m.name == name for m in track)
        on_channel = any(getattr(m, "channel", None) == channel for m in track)
        if named and on_channel:
            tick, programs, notes = 0, set(), []
            for m in track:
                tick += m.time
                if getattr(m, "channel", None) != channel:
                    continue
                if m.type == "program_change":
                    programs.add(m.program)
                elif m.type == "note_on" and m.velocity > 0:
                    notes.append((tick, m.note))
            return programs, notes
    raise AssertionError(f"MIDI has no track named {name!r} on channel {channel}")


@pytest.mark.skipif(not URL, reason="KARAOKE_ACCEPT_URL not set: no running acceptance stack")
@pytest.mark.parametrize("fixture,mime,language,media_kind", CASES, ids=[c[0] for c in CASES])
def test_real_cpu_pipeline_to_published_package(fixture, mime, language, media_kind, tmp_path):
    assert shutil.which("ffprobe") and shutil.which("ffmpeg"), "ffmpeg/ffprobe are required"
    source_path = FIXTURES / fixture
    assert source_path.is_file(), f"{source_path} missing: run python scripts/generate_fixtures.py"
    api = Api(URL)
    api.login(_require("KARAOKE_ACCEPT_ADMIN_EMAIL"), _require("KARAOKE_ACCEPT_ADMIN_PASSWORD"))
    soundfont = ensure_soundfont(api, Path(_require("KARAOKE_ACCEPT_SOUNDFONT")))
    timings: dict[str, float] = {}

    # Upload through the presigned PUT, exactly like the browser.
    body = source_path.read_bytes()
    prod = api.json("POST", "/v1/productions", {"title": f"Acceptance {fixture} {uuid.uuid4().hex[:6]}", "artist": "Karaoke CI",
                                                "language": language})
    pid = prod["id"]
    ticket = api.json("POST", f"/v1/productions/{pid}/source-upload", {"filename": fixture, "content_type": mime, "size": len(body)})
    _put(ticket, body)
    started = time.monotonic()
    done = api.json("POST", f"/v1/productions/{pid}/source-complete", {"key": ticket["key"]})
    assert done["job"]["kind"] == "ingest"

    prod, jobs = wait_for(api, pid, {"needs_editing"}, PIPELINE_TIMEOUT_S)
    timings["pipeline_wall"] = time.monotonic() - started
    by_kind = {j["kind"]: j for j in jobs}
    assert [j["kind"] for j in jobs] == PIPELINE and all(j["status"] == "succeeded" for j in jobs)
    for kind in PIPELINE:
        timings[kind] = seconds(by_kind[kind])
    expected_transcriber = os.environ.get("KARAOKE_ACCEPT_SCORE_TRANSCRIBER", "basic_pitch")
    assert expected_transcriber in {"basic_pitch", "mr_mt3"}
    score_output = by_kind["transcribe_score"]["output"]
    assert score_output["score_transcriber"] == expected_transcriber
    if expected_transcriber == "mr_mt3":
        assert score_output["model"]["model_id"] == "mr_mt3"
        assert score_output["model"]["device"] == "cpu"
        assert score_output["model"]["checkpoint_sha256"] == "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
        assert score_output["model_midi"]["kind"] == "transcriber_midi"
        assert score_output["model_midi"]["mime"] == "audio/midi"
        assert score_output["model_midi"]["storage_key"].startswith(f"productions/{pid}/working/transcribe_score/")
        assert score_output["model_midi"]["storage_key"].endswith("/mr_mt3.mid")
    elif expected_transcriber == "basic_pitch":
        assert "model_midi" not in score_output
    lyrics_out = by_kind["transcribe_lyrics"]["output"]
    # The production language is the ASR hint and the configured tiny model ran.
    assert lyrics_out["language"] == language and lyrics_out["model"] == os.environ.get("KARAOKE_ACCEPT_WHISPER_MODEL", "tiny")
    assert by_kind["separate"]["output"]["model"] == "htdemucs"
    assert by_kind["ingest"]["output"]["media_kind"] == media_kind
    warnings = {k: [w["code"] for w in (by_kind[k]["warnings"] or [])] for k in PIPELINE}

    revs = api.json("GET", f"/v1/productions/{pid}/revisions")["items"]
    current = next(r for r in revs if r["current"])
    rev = api.json("GET", f"/v1/revisions/{current['id']}")
    validate_contract("score", rev["score"])
    validate_contract("lyrics", rev["lyrics"])
    assert rev["lyrics"]["language"] == language
    transcribed = [t for t in rev["score"]["tracks"] if t["kind"] == "pitched" and not t["muted"]]
    detected = sum(len(t["notes"]) for t in transcribed)
    assert detected >= 1, "Score transcription found no audible pitched note"
    low = [w["text"] for line in rev["lyrics"]["lines"] for w in line["words"] if (w.get("confidence") or 1) < 0.5]
    words = [w["text"] for line in rev["lyrics"]["lines"] for w in line["words"]]

    # Editor edits as child revisions (what the UI autosave sends), each
    # rendered as a preview with the same SoundFont and range, so the edits'
    # effect on the synthesized audio is measured against the unedited draft.
    range_ms = {"start_ms": 0, "end_ms": min(5_000, rev["score"]["duration_ms"]), "soundfont_id": soundfont["id"]}

    def save(parent: dict, score: dict, lyrics: dict, summary: str) -> dict:
        child = api.json("POST", f"/v1/revisions/{parent['id']}/children", {"base_version": parent["version"], "score": score,
                                                                             "lyrics": lyrics, "visualizer": parent["visualizer"],
                                                                             "change_summary": summary})
        assert child["parent_id"] == parent["id"]
        return api.json("GET", f"/v1/revisions/{child['id']}")

    def render_preview(revision: dict, name: str) -> np.ndarray:
        job = api.json("POST", f"/v1/revisions/{revision['id']}/previews", range_ms)["job"]
        done = wait_job(api, pid, job["id"], 600)
        timings.setdefault("render_preview", seconds(done))
        url = api.json("GET", f"/v1/jobs/{done['id']}/preview-url")["url"]
        media = httpx.get(url, timeout=60)
        assert media.status_code == 200
        path = tmp_path / f"preview-{name}.m4a"
        path.write_bytes(media.content)
        return pcm(path)

    baseline = render_preview(rev, "baseline")
    same = save(rev, rev["score"], rev["lyrics"], "acceptance: identical content (control)")
    control = render_preview(same, "control")
    noted = save(same, add_note(same["score"]), same["lyrics"], "acceptance: add a note")
    note_only = render_preview(noted, "note")
    lyrics, edited_word = edit_word(noted["lyrics"])
    track = edited_track(noted["score"])
    track_name, track_channel = track["name"], track["channel"]
    child = save(noted, change_program(noted["score"]), lyrics, "acceptance: GM program and word boundary")
    edited = render_preview(child, "edited")
    audio_diff = {"control": relative_difference(baseline, control), "note": relative_difference(baseline, note_only),
                  "program": relative_difference(note_only, edited), "edited": relative_difference(baseline, edited)}
    for name, rendered in (("baseline", baseline), ("note", note_only), ("edited", edited)):
        assert np.sqrt(np.mean(rendered ** 2)) > 1e-3, f"{name} preview is silent"
    # Same content renders the same audio (deterministic FluidSynth + AAC) ...
    assert audio_diff["control"] < 0.02, audio_diff
    # ... while each edit changes it substantially.
    assert audio_diff["note"] > 0.1 and audio_diff["program"] > 0.1 and audio_diff["edited"] > 0.2, audio_diff
    edits = {"track": track_name, "channel": track_channel, "program": NEW_PROGRAM, "word": edited_word}

    original = api.json("GET", f"/v1/productions/{pid}/source-url")["url"]
    assert httpx.get(original, timeout=60).content == body

    # Reviewed render and publication.
    render = api.json("POST", f"/v1/revisions/{child['id']}/render", {"soundfont_id": soundfont["id"], "reviewed": True,
                                                                      "allow_empty_score": False})
    rjob = wait_job(api, pid, render["job"]["id"], 1800)
    timings["render_package"] = seconds(rjob)
    prod, _ = wait_for(api, pid, {"published"}, 60)
    pkg_id = rjob["output"]["published_package_id"]
    pkg = api.json("GET", f"/v1/packages/{pkg_id}")
    manifest = pkg["manifest"]
    assert "mr_mt3.mid" not in {Path(f["path"]).name for f in manifest["files"]}
    validate_contract("manifest", manifest)
    assert manifest["revision_id"] == child["id"] and manifest["language"] == language
    assert manifest["soundfont"]["sha256"] == soundfont["sha256"]
    assert {f["path"] for f in manifest["files"]} == PACKAGE_PATHS
    files = {}
    for f in manifest["files"]:
        data = api.signed_get(f"/v1/packages/{pkg_id}/files/{f['path']}")
        assert len(data) == f["size_bytes"] and hashlib.sha256(data).hexdigest() == f["sha256"], f["path"]
        files[f["path"]] = data
        (tmp_path / f["path"]).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / f["path"]).write_bytes(data)
    zipped = zipfile.ZipFile(io.BytesIO(api.get(f"/v1/packages/{pkg_id}/download").content))
    assert sorted(zipped.namelist()) == sorted(["manifest.json", *PACKAGE_PATHS])

    # Edited timing and program reached the package.
    words_doc = json.loads(files["lyrics/words.json"])
    if edits["word"]:
        line = next(line for line in words_doc["lines"] if line["id"] == edits["word"]["line"])
        assert line["words"][0]["end_ms"] == edits["word"]["end_ms"]
    else:
        # Empty recognition is allowed only with its visible warning; nothing is fabricated.
        assert not words and warnings["transcribe_lyrics"], warnings
    validate_contract("visualizer", json.loads(files["visualizer.json"]))
    programs, notes = midi_track(files["score/score.mid"], edits["track"], edits["channel"])
    assert NEW_PROGRAM in programs, programs  # the GM program edit reached the MIDI
    assert (0, NOTE_PITCH) in notes, notes[:10]  # the added note reached the MIDI

    # Streams and durations.
    final = tmp_path / "video/final.mp4"
    probe = ffprobe(final)
    kinds = sorted(s["codec_type"] for s in probe["streams"])
    assert kinds == ["audio", "video"], kinds
    video = next(s for s in probe["streams"] if s["codec_type"] == "video")
    audio = next(s for s in probe["streams"] if s["codec_type"] == "audio")
    assert video["codec_name"] == "h264" and audio["codec_name"] == "aac"
    duration_ms = manifest["duration_ms"]
    assert abs(float(probe["format"]["duration"]) * 1000 - duration_ms) <= 100
    for path in ("audio/accompaniment.flac", "audio/accompaniment.m4a"):
        assert abs(float(ffprobe(tmp_path / path)["format"]["duration"]) * 1000 - duration_ms) <= 100, path
    if media_kind == "video":
        assert (video["width"], video["height"]) == (640, 360)  # the source picture is kept
    else:
        assert (video["width"], video["height"]) == (1280, 720)  # generated visualizer

    # final.mp4 carries the synthesized accompaniment, never the source audio.
    final_pcm, synth, source = pcm(final), pcm(tmp_path / "audio/accompaniment.flac"), pcm(source_path)
    assert np.sqrt(np.mean(synth ** 2)) > 1e-3, "synthesized accompaniment is silent"
    with_synth, with_source = correlation(final_pcm, synth), correlation(final_pcm, source)
    assert with_synth > 0.95 and abs(with_source) < 0.5, (with_synth, with_source)

    report = {"fixture": fixture, "production": pid, "package": pkg_id, "timings_s": {k: round(v, 1) for k, v in timings.items()},
              "warnings": warnings, "words": words, "low_confidence_words": low, "detected_notes": detected,
              "track_notes": {t["name"]: len(t["notes"]) for t in rev["score"]["tracks"]},
              "corr_final_synth": round(with_synth, 4), "corr_final_source": round(with_source, 4),
              "audio_relative_difference": {k: round(v, 4) for k, v in audio_diff.items()}}
    print("ACCEPTANCE " + json.dumps(report, ensure_ascii=False), flush=True)
