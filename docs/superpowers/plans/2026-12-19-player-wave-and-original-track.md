# Player Wave Modes and Original Track Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Participants can pick the background wave mode (normal / pale / off) and switch between the backing track and the original track without interrupting playback; these choices, the caption size and high contrast are remembered per browser.

**Architecture:** The worker stops burning the FFmpeg `showwaves` line into `final.mp4` and instead publishes two optional package files: `audio/original.m4a` (source audio) and `visualizer/waves.json` (per-frame wave samples of both tracks). The API signs them for participants when the manifest lists them. The browser draws the wave on a `<canvas>` over the video, and plays the original in a hidden `<audio>` element kept in sync with the `<video>` (the master clock); switching only flips `muted`.

**Tech Stack:** Python worker (FFmpeg, numpy, pytest), Go API (net/http, MinIO-backed tests), React + TypeScript (Vitest, Testing Library).

**Spec:** `docs/superpowers/specs/2026-12-19-player-wave-and-original-track-design.md`.
**Deviation from spec (decided while planning):** one `visualizer/waves.json` holds both tracks (instead of `wave-accompaniment.json` + `wave-original.json`) and carries the wave colour, so the player needs neither a second file nor `visualizer.json`. Points per frame: 64 (not 128) to keep the file ≈ 1 MB for 4 minutes.

---

## File map

Worker
- Modify `worker/karaoke_worker/manifest.py` — optional package files.
- Create `worker/karaoke_worker/waves.py` — wave envelope encoder + `waves.json` writer.
- Create `worker/karaoke_worker/original.py` — decode source audio to an exact-length WAV.
- Modify `worker/karaoke_worker/adapters/video.py` — drop `showwaves`.
- Modify `worker/karaoke_worker/render.py` — produce the two new files.
- Modify `contracts/manifest.schema.json`, `contracts/manifest_v2.schema.json` — `maxItems` 11.
- Tests: `worker/tests/test_manifest.py`, `worker/tests/test_waves.py` (new), `worker/tests/test_original.py` (new), `worker/tests/test_video.py`, `worker/tests/test_render_pipeline.py`.

API
- Modify `internal/packages/verify.go` — optional files in verification.
- Modify `internal/packages/participant.go` — sign optional files.
- Modify `internal/catalog/model.go`, `internal/catalog/service.go` — descriptor fields.
- Tests: `internal/packages/service_test.go` (helper), `internal/packages/verify_optional_test.go` (new), `internal/packages/participant_test.go`, `internal/catalog/player_test.go`.

Web
- Modify `web/src/api/catalog.ts`, `web/src/api/packages.ts` — types + paths.
- Create `web/src/packages/playerPrefs.ts` (+ test) — browser-local preferences.
- Create `web/src/packages/waves.ts` (+ test) — parse `waves.json`, frame lookup, geometry.
- Create `web/src/packages/trackSync.ts` (+ test) — keeps `<audio>` in sync with `<video>`.
- Create `web/src/packages/WaveCanvas.tsx` (+ test) — draws the wave.
- Modify `web/src/packages/KaraokePlayerCore.tsx`, `web/src/packages/player.css` — controls, audio element, canvas.
- Modify `web/src/packages/KaraokePlayer.tsx`, `web/src/catalog/ParticipantPlayerPage.tsx` — pass loaders.
- Tests: `web/src/packages/KaraokePlayer.test.tsx`, `web/src/catalog/ParticipantPlayerPage.test.tsx`.

Docs
- Modify `docs/operations.md` and comments that say source audio is never published.

Commands used throughout:
- Worker: `cd worker && python -m pytest tests/<file> -q`
- Go: `go test ./internal/packages/ ./internal/catalog/ ./internal/contracts/`
- Web: `cd web && npx vitest run <path>` and `cd web && npx tsc -b`

---

## Shared constants (used by several tasks — keep names exact)

- **Original path:** `audio/original.m4a`, MIME `audio/mp4`.
- **Waves path:** `visualizer/waves.json`, MIME `application/json`.
- **Waves format:** `{"version":1,"fps":30,"points":64,"frames":N,"color":"#RRGGBB","tracks":{"accompaniment":"<b64>","original":"<b64>"}}`. Each track is `N*64` signed int8 samples; frame `i` covers `[i/30, (i+1)/30)` s; the `original` key is absent when there is no original.
- **Storage keys:** `karaoke.player.wave` (normal, pale, off); `karaoke.player.track` (accompaniment, original); `karaoke.player.caption-size` (small, medium, large, xlarge); `karaoke.player.contrast` (high, normal).

---

### Task 1: Manifest accepts optional files (contracts + worker)

**Files:**
- Modify: `contracts/manifest.schema.json:28`, `contracts/manifest_v2.schema.json` (`files` → `maxItems`)
- Modify: `worker/karaoke_worker/manifest.py`
- Test: `worker/tests/test_manifest.py`

- [ ] **Step 1: Write the failing tests** (append to `worker/tests/test_manifest.py`)

```python
def _write_core(root):
    for path in mf.PACKAGE_FILES:
        p = root.joinpath(*path.split("/"))
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(b"x " + path.encode())


def test_optional_files_are_listed_when_present(tmp_path):
    _write_core(tmp_path)
    (tmp_path / "audio" / "original.m4a").write_bytes(b"orig")
    (tmp_path / "visualizer").mkdir()
    (tmp_path / "visualizer" / "waves.json").write_bytes(b"{}")
    files = mf.package_file_entries(tmp_path)
    paths = [f["path"] for f in files]
    assert paths == list(mf.PACKAGE_FILES) + ["audio/original.m4a", "visualizer/waves.json"]
    assert files[-2]["mime"] == "audio/mp4" and files[-1]["mime"] == "application/json"


def test_optional_files_are_omitted_when_absent(tmp_path):
    _write_core(tmp_path)
    assert [f["path"] for f in mf.package_file_entries(tmp_path)] == list(mf.PACKAGE_FILES)


def test_validate_rejects_unknown_extra_file_and_missing_core_file(tmp_path):
    _write_core(tmp_path)
    (tmp_path / "audio" / "original.m4a").write_bytes(b"orig")
    m = mf.build_manifest(package_id=PKG, revision_id=REV, title="t", artist="a", language="ru", duration_ms=1000,
                          soundfont=SF, renderer_versions={"fluidsynth": "1", "ffmpeg": "1", "worker_format": "1"}, root=tmp_path)
    mf.validate_manifest(m)  # core + one optional is valid
    bad = dict(m, files=m["files"] + [dict(m["files"][0], path="extra.bin")])
    with pytest.raises(StageError):
        mf.validate_manifest(bad)
    missing = dict(m, files=[f for f in m["files"] if f["path"] != "cover.jpg"])
    with pytest.raises(StageError):
        mf.validate_manifest(missing)
```

Use the module's existing `PKG`, `REV`, `SF` fixtures if present in the file; if they have other names, use those (check the top of `test_manifest.py`).

- [ ] **Step 2: Run to verify failure**

Run: `cd worker && python -m pytest tests/test_manifest.py -q`
Expected: FAIL — `AttributeError: module ... has no attribute 'package_file_entries'`.

- [ ] **Step 3: Implement** in `worker/karaoke_worker/manifest.py`

Update the module docstring: "A package is `manifest.json` plus the nine required files of `PACKAGE_FILES` and any of `OPTIONAL_PACKAGE_FILES`…". Then:

```python
# Files a package may additionally carry (packages rendered since 2026-12-19).
OPTIONAL_PACKAGE_FILES: dict[str, str] = {
    "audio/original.m4a": "audio/mp4",
    "visualizer/waves.json": "application/json",
}
ALL_PACKAGE_FILES: dict[str, str] = {**PACKAGE_FILES, **OPTIONAL_PACKAGE_FILES}
```

In `file_entry` use `ALL_PACKAGE_FILES[path]`. Add:

```python
def package_file_entries(root: Path) -> list[dict]:
    """Entries of the nine required files, then of each optional file present under ``root``."""
    entries = [file_entry(root, path) for path in PACKAGE_FILES]
    entries += [file_entry(root, path) for path in OPTIONAL_PACKAGE_FILES if _local(root, path).is_file()]
    return entries
```

In `validate_manifest` replace the file-set check:

```python
    paths = [f["path"] for f in manifest["files"]]
    if len(set(paths)) != len(paths) or not set(PACKAGE_FILES) <= set(paths) or not set(paths) <= set(ALL_PACKAGE_FILES):
        raise _invalid("manifest files must list the nine package files and only known optional files")
    for f in manifest["files"]:
        if not is_safe_path(f["path"]) or f["mime"] != ALL_PACKAGE_FILES[f["path"]]:
            raise _invalid(f"package file {f['path']} has an unexpected path or MIME type")
```

In `build_manifest` and `build_manifest_v2` replace `[file_entry(root, path) for path in PACKAGE_FILES]` with `package_file_entries(root)`.

In both schemas change `"minItems": 9, "maxItems": 9` to `"minItems": 9, "maxItems": 11` (for v2 the `files` array definition, wherever `minItems`/`maxItems` sit).

- [ ] **Step 4: Run tests**

Run: `cd worker && python -m pytest tests/test_manifest.py -q`
Expected: PASS (all, including old ones).

- [ ] **Step 5: Regenerate web contract types**

Run: `cd web && node scripts/generate-contracts.mjs && git status --short`
Expected: generated file(s) may change only in the `files` array comment/tuple; keep whatever the generator writes.

- [ ] **Step 6: Commit**

```bash
git add contracts worker/karaoke_worker/manifest.py worker/tests/test_manifest.py web/src
git commit -m "feat(packages): manifest accepts optional original audio and waves files"
```

---

### Task 2: Wave envelope encoder (`waves.py`)

**Files:**
- Create: `worker/karaoke_worker/waves.py`
- Test: `worker/tests/test_waves.py`

- [ ] **Step 1: Write the failing tests** (`worker/tests/test_waves.py`)

```python
import base64
import json
import wave
from pathlib import Path

import numpy as np
import pytest

from karaoke_worker import waves
from karaoke_worker.adapters.base import StageError


def write_wav(path: Path, samples: np.ndarray, rate: int = 44100) -> Path:
    stereo = np.stack([samples, samples], axis=1).astype("<i2")
    with wave.open(str(path), "wb") as w:
        w.setnchannels(2)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(stereo.tobytes())
    return path


def test_frames_cover_duration_and_have_fixed_points(tmp_path):
    t = np.arange(44100) / 44100
    wav = write_wav(tmp_path / "a.wav", (np.sin(2 * np.pi * 220 * t) * 16000).astype(np.int16))
    data = waves.encode_track(wav, duration_ms=1000)
    assert len(data) == 30 * waves.POINTS
    assert max(abs(b) for b in data) > 60  # loud sine reaches near full scale


def test_silence_encodes_to_zero(tmp_path):
    wav = write_wav(tmp_path / "s.wav", np.zeros(44100, dtype=np.int16))
    assert set(waves.encode_track(wav, duration_ms=1000)) == {0}


def test_short_audio_is_padded_with_silence(tmp_path):
    wav = write_wav(tmp_path / "s.wav", np.full(4410, 20000, dtype=np.int16))  # 100 ms
    data = waves.encode_track(wav, duration_ms=1000)
    assert len(data) == 30 * waves.POINTS and data[-1] == 0


def test_write_waves_document(tmp_path):
    acc = write_wav(tmp_path / "acc.wav", np.full(44100, 8000, dtype=np.int16))
    orig = write_wav(tmp_path / "orig.wav", np.full(44100, -8000, dtype=np.int16))
    out = waves.write_waves(acc, orig, tmp_path / "waves.json", duration_ms=1000, color="#F4F4F5")
    doc = json.loads(out.read_text("utf-8"))
    assert (doc["version"], doc["fps"], doc["points"], doc["frames"], doc["color"]) == (1, 30, 64, 30, "#F4F4F5")
    a = np.frombuffer(base64.b64decode(doc["tracks"]["accompaniment"]), dtype=np.int8)
    o = np.frombuffer(base64.b64decode(doc["tracks"]["original"]), dtype=np.int8)
    assert a.size == o.size == 30 * 64 and a.mean() > 0 > o.mean()


def test_write_waves_without_original(tmp_path):
    acc = write_wav(tmp_path / "acc.wav", np.zeros(44100, dtype=np.int16))
    doc = json.loads(waves.write_waves(acc, None, tmp_path / "w.json", duration_ms=1000, color="#000000").read_text("utf-8"))
    assert set(doc["tracks"]) == {"accompaniment"}


def test_rejects_non_pcm16(tmp_path):
    path = tmp_path / "bad.wav"
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(1)
        w.setframerate(8000)
        w.writeframes(b"\x80" * 8000)
    with pytest.raises(StageError):
        waves.encode_track(path, duration_ms=1000)
```

- [ ] **Step 2: Run to verify failure**

Run: `cd worker && python -m pytest tests/test_waves.py -q`
Expected: FAIL — `ImportError: cannot import name 'waves'`.

- [ ] **Step 3: Implement** `worker/karaoke_worker/waves.py`

```python
"""Browser-drawn wave data: ``visualizer/waves.json``.

Replaces the FFmpeg ``showwaves`` line once burned into the visualizer video.
For every 1/FPS s frame the track's mono mix is resampled to POINTS signed
int8 samples (the frame's waveform, like ``showwaves`` ``cline``), so the
player can draw the same picture at any opacity, or not at all.
"""

from __future__ import annotations

import base64
import json
import math
import wave
from pathlib import Path

import numpy as np

from .adapters.base import StageError

FPS = 30
POINTS = 64
VERSION = 1


def _read_mono(path: Path) -> tuple[np.ndarray, int]:
    try:
        with wave.open(str(path), "rb") as w:
            if w.getsampwidth() != 2:
                raise StageError("encode_failed", "Wave data needs 16-bit PCM audio", False)
            channels, rate = w.getnchannels(), w.getframerate()
            raw = np.frombuffer(w.readframes(w.getnframes()), dtype="<i2")
    except (wave.Error, EOFError) as exc:
        raise StageError("encode_failed", f"Unreadable audio for wave data: {exc}", False) from None
    mono = raw.reshape(-1, channels).astype(np.float32).mean(axis=1) / 32768.0
    return mono, rate


def encode_track(wav: Path, *, duration_ms: int) -> np.ndarray:
    """``frames * POINTS`` int8 samples; frame ``i`` is the waveform of ``[i/FPS, (i+1)/FPS)``."""
    mono, rate = _read_mono(Path(wav))
    frames = math.ceil(duration_ms * FPS / 1000)
    per_frame = rate / FPS
    out = np.zeros((frames, POINTS), dtype=np.int8)
    for i in range(frames):
        start = int(round(i * per_frame))
        end = int(round((i + 1) * per_frame))
        chunk = mono[start:end]
        if chunk.size == 0:
            continue
        idx = np.linspace(0, chunk.size - 1, POINTS).astype(np.int64)
        out[i] = np.clip(np.round(chunk[idx] * 127), -127, 127).astype(np.int8)
    return out.reshape(-1)


def _b64(samples: np.ndarray) -> str:
    return base64.b64encode(samples.astype(np.int8).tobytes()).decode("ascii")


def write_waves(accompaniment: Path, original: Path | None, out: Path, *, duration_ms: int, color: str) -> Path:
    tracks = {"accompaniment": _b64(encode_track(accompaniment, duration_ms=duration_ms))}
    if original is not None:
        tracks["original"] = _b64(encode_track(original, duration_ms=duration_ms))
    doc = {"version": VERSION, "fps": FPS, "points": POINTS, "frames": math.ceil(duration_ms * FPS / 1000),
           "color": color, "tracks": tracks}
    out = Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(doc, separators=(",", ":")), "utf-8")
    return out
```

`encode_track` returns a flat int8 `np.ndarray` (so tests can read signed values); `write_waves` base64-encodes its bytes.

- [ ] **Step 4: Run tests**

Run: `cd worker && python -m pytest tests/test_waves.py -q`
Expected: PASS (6 tests).

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/waves.py worker/tests/test_waves.py
git commit -m "feat(worker): wave data encoder for browser-drawn waves"
```

---

### Task 3: Source audio decode (`original.py`)

**Files:**
- Create: `worker/karaoke_worker/original.py`
- Test: `worker/tests/test_original.py`

- [ ] **Step 1: Write the failing tests** (`worker/tests/test_original.py`)

```python
from pathlib import Path

import pytest

from karaoke_worker import original, package
from karaoke_worker.adapters.base import StageError


def test_decode_command_maps_first_audio_stream_to_exact_length_pcm():
    cmd = original.decode_command(Path("src.mp4"), Path("out.wav"), duration_ms=4000)
    assert cmd[:4] == ["ffmpeg", "-nostdin", "-y", "-i"]
    assert cmd[cmd.index("-map") + 1] == "0:a:0"
    assert "-vn" in cmd
    af = cmd[cmd.index("-af") + 1]
    frames = package.frames_for(4000)
    assert f"apad=whole_len={frames}" in af and f"atrim=end_sample={frames}" in af
    assert cmd[cmd.index("-c:a") + 1] == "pcm_s16le" and cmd[-1] == "out.wav"


def test_has_audio():
    assert original.has_audio({"streams": [{"codec_type": "video"}, {"codec_type": "audio"}]})
    assert not original.has_audio({"streams": [{"codec_type": "video"}]})


def test_decode_checks_duration(monkeypatch, tmp_path):
    monkeypatch.setattr(original, "run_bounded", lambda cmd, *a, **k: Path(cmd[-1]).write_bytes(b"RIFF"))
    monkeypatch.setattr(original.ffmpeg, "probe", lambda *a, **k: {})
    monkeypatch.setattr(original.ffmpeg, "decoded_duration_ms", lambda body: 3990)
    with pytest.raises(StageError) as err:
        original.decode_wav(tmp_path / "src", tmp_path / "o.wav", duration_ms=4000, timeout=5, cancel_event=None)
    assert err.value.code == "duration_drift"
```

(If `StageError` exposes the code under another attribute name, check `worker/karaoke_worker/adapters/base.py` and use it.)

- [ ] **Step 2: Run to verify failure**

Run: `cd worker && python -m pytest tests/test_original.py -q`
Expected: FAIL — `ImportError`.

- [ ] **Step 3: Implement** `worker/karaoke_worker/original.py`

```python
"""The original track: the source's own audio, published as ``audio/original.m4a``.

Decoded to the same exact-length 44.1 kHz stereo s16 WAV as the
accompaniment, so both tracks share one timeline in the player.
"""

from __future__ import annotations

import threading
from pathlib import Path
from typing import Any, Mapping

from .adapters import ffmpeg
from .adapters.base import StageError, run_bounded
from .package import SAMPLE_RATE, frames_for


def has_audio(probe: Mapping[str, Any]) -> bool:
    return any(s.get("codec_type") == "audio" for s in probe.get("streams", []))


def decode_command(source: Path, out: Path, *, duration_ms: int) -> list[str]:
    frames = frames_for(duration_ms)
    return ["ffmpeg", "-nostdin", "-y", "-i", str(source), "-map", "0:a:0", "-vn", "-af",
            f"aresample={SAMPLE_RATE},aformat=sample_fmts=s16:channel_layouts=stereo,"
            f"apad=whole_len={frames},atrim=end_sample={frames}",
            "-ar", str(SAMPLE_RATE), "-ac", "2", "-c:a", "pcm_s16le", str(out)]


def decode_wav(source: Path, out: Path, *, duration_ms: int, timeout: float,
               cancel_event: threading.Event | None) -> Path:
    out = Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    run_bounded(decode_command(source, out, duration_ms=duration_ms), timeout, cancel_event, failure_code="encode_failed")
    got = ffmpeg.decoded_duration_ms(ffmpeg.probe(out, timeout=timeout, cancel_event=cancel_event))
    if got != duration_ms:
        raise StageError("duration_drift", f"The original audio is {got} ms, expected {duration_ms} ms", False)
    return out
```

- [ ] **Step 4: Run tests**

Run: `cd worker && python -m pytest tests/test_original.py -q`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/original.py worker/tests/test_original.py
git commit -m "feat(worker): decode the source audio as the original track"
```

---

### Task 4: Visualizer video without the burned-in wave

**Files:**
- Modify: `worker/karaoke_worker/adapters/video.py:12-14` (docstring), `:120-140` (`visualizer_command`)
- Test: `worker/tests/test_video.py:85-101`

- [ ] **Step 1: Update tests first**

Replace `test_visualizer_command_uses_theme_wave_and_cover` and `test_visualizer_without_wave_has_no_showwaves` with:

```python
def test_visualizer_command_draws_theme_and_cover_without_wave():
    for vis in (VIS, dict(VIS, show_wave=False)):
        cmd = video.visualizer_command(Path("acc.wav"), Path("cover.jpg"), Path("out.mp4"), vis, duration_ms=5000)
        joined = " ".join(cmd)
        assert "color=c=0x101828:s=1280x720:r=30" in joined
        graph = cmd[cmd.index("-filter_complex") + 1]
        assert "showwaves" not in graph and "overlay" in graph
        maps = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"]
        assert maps == ["[v]", "2:a:0"]
        assert cmd[cmd.index("-c:v") + 1] == "libx264" and cmd[cmd.index("-pix_fmt") + 1] == "yuv420p"
        assert cmd[cmd.index("-r") + 1] == "30" and cmd[cmd.index("-c:a") + 1] == "aac"
```

- [ ] **Step 2: Run to verify failure**

Run: `cd worker && python -m pytest tests/test_video.py -q`
Expected: FAIL — `showwaves` still in graph.

- [ ] **Step 3: Implement**

In `visualizer_command` delete the `if visualizer.get("show_wave"): ...` branch so the graph always ends with `";[bg]format=yuv420p[v]"`; drop the now-unused `foreground` local. In the module docstring replace the `show_wave` sentence with: "Audio sources: a 1280x720, 30 fps visualizer: the theme background colour and the cover centred near the top. The wave is drawn by the player from `visualizer/waves.json`." Also rewrite the first paragraph: "Every command maps exactly two streams: the picture and the backing track (`1:a:0` / `2:a:0`). The source's own audio is never mixed into the video; it is published separately as `audio/original.m4a`."

- [ ] **Step 4: Run tests**

Run: `cd worker && python -m pytest tests/test_video.py -q`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/adapters/video.py worker/tests/test_video.py
git commit -m "feat(worker): stop burning the wave into the visualizer video"
```

---

### Task 5: `render_package` publishes original audio and waves

**Files:**
- Modify: `worker/karaoke_worker/render.py` (docstring lines 42-49; `_final_video` 331-360; `render_package` 363-445)
- Test: `worker/tests/test_render_pipeline.py` (`Media` fake ~225-320, tests at ~330 and ~762)

Behaviour:
- The source is always downloaded (`r.download_verified(source["key"], source["sha256"], r.ws / "source", "source")`), once, and passed to `_final_video` (which stops downloading by itself).
- If the source probe has an audio stream: `original.decode_wav(...)` → `orig_wav`; `package.encode_aac(orig_wav, root/"audio"/"original.m4a", ...)`; `video.check_audio(probe(original.m4a), duration, "aac")`. Otherwise no original.
- If the source has no video picture (visualizer path) **and** `visualizer["show_wave"]`: `waves.write_waves(wav, orig_wav, root/"visualizer"/"waves.json", duration_ms=duration, color=visualizer["foreground"])`.
- Manifest built through the updated builders (Task 1) lists the optional files automatically.

- [ ] **Step 1: Extend the `Media` fake and update tests**

In `class Media.__init__` add `self.originals, self.waves = [], []`. Add methods:

```python
    def decode_original(self, source, out, *, duration_ms, timeout, cancel_event):
        self.originals.append((Path(source).read_bytes(), duration_ms))
        Path(out).parent.mkdir(parents=True, exist_ok=True)
        Path(out).write_bytes(b"RIFF original")
        return Path(out)

    def write_waves(self, accompaniment, original, out, *, duration_ms, color):
        self.waves.append({"acc": Path(accompaniment).read_bytes(), "orig": original and Path(original).read_bytes(),
                           "duration_ms": duration_ms, "color": color})
        Path(out).parent.mkdir(parents=True, exist_ok=True)
        Path(out).write_bytes(b'{"version":1}')
        return Path(out)
```

Change `encode_aac` in the fake to write `b"m4a original"` when the target name is `original.m4a`, else `b"m4a preview"`:

```python
    def encode_aac(self, wav, m4a, *, timeout, cancel_event):
        Path(m4a).write_bytes(b"m4a original" if Path(m4a).name == "original.m4a" else b"m4a preview")
```

In the `media` fixture add:

```python
    monkeypatch.setattr("karaoke_worker.original.decode_wav", m.decode_original)
    monkeypatch.setattr("karaoke_worker.waves.write_waves", m.write_waves)
```

In `probe`, the source path name is `source`; the default branch already returns `source_streams or [video, audio mp3]`. For audio sources tests set `media.source_streams` — check how `package_job()` marks `media_kind`; for the audio-source default make the fallback branch return `[{"index": 0, "codec_type": "audio", "codec_name": "mp3"}]` when the job is an audio source. Simplest: add `self.source_streams_audio = [{"index": 0, "codec_type": "audio", "codec_name": "mp3"}]` and in tests for audio sources set `media.source_streams = media.source_streams_audio` inside the test (or in `package_job` callers). Because `_final_video` only probes the source for video sources today, the new code probes it for both kinds; the audio-source tests must set `source_streams` accordingly.

Update `test_render_package_uploads_nine_files_then_manifest_last` (rename to `..._uploads_package_files_then_manifest_last`):

```python
    media.source_streams = [{"index": 0, "codec_type": "audio", "codec_name": "mp3"}]
    result = run("render_package", package_job(), client, settings)
    assert api.puts[-1] == PREFIX + "manifest.json"
    expected = list(mf.PACKAGE_FILES) + ["audio/original.m4a", "visualizer/waves.json"]
    assert sorted(api.puts[:-1]) == sorted(PREFIX + p for p in expected)
    ...
    # the source is downloaded for the original track; the video still maps only the backing track
    assert SRC_KEY in api.gets
    vis_cmd = next(c for c in media.commands if c[-1].endswith("final.mp4"))
    assert "showwaves" not in " ".join(vis_cmd)
    assert [vis_cmd[i + 1] for i, a in enumerate(vis_cmd) if a == "-map"] == ["[v]", "2:a:0"]
    assert api.objects[PREFIX + "audio/original.m4a"] == b"m4a original"
    assert media.originals == [(SRC_BYTES, 4000)]
    assert media.waves[0]["orig"] == b"RIFF original" and media.waves[0]["color"] == VIS["foreground"]
```

(`SRC_BYTES` = whatever the test module stores for the source object; check the `api` fixture for the variable holding the source content and use it.)

Add tests:

```python
def test_render_package_without_show_wave_has_no_waves_file(api, client, settings, media):
    media.source_streams = [{"index": 0, "codec_type": "audio", "codec_name": "mp3"}]
    run("render_package", package_job(visualizer=dict(VIS, show_wave=False)), client, settings)
    assert PREFIX + "visualizer/waves.json" not in api.puts
    assert PREFIX + "audio/original.m4a" in api.puts


def test_render_package_video_source_has_original_but_no_waves(api, client, settings, media):
    run("render_package", package_job(media_kind="video"), client, settings)
    assert PREFIX + "audio/original.m4a" in api.puts
    assert PREFIX + "visualizer/waves.json" not in api.puts


def test_render_package_source_without_audio_has_no_original(api, client, settings, media):
    media.source_streams = [media.source_video]
    run("render_package", package_job(media_kind="video"), client, settings)
    assert PREFIX + "audio/original.m4a" not in api.puts
```

`package_job(...)` keyword names above are illustrative: read the existing helper and pass the visualizer / media kind the way the module already does for its video-source and no-wave tests (search for `media_kind` and `show_wave` in the file). Update the separated-mode test at ~762 the same way as the synth one (expected uploads include the optional files).

- [ ] **Step 2: Run to verify failure**

Run: `cd worker && python -m pytest tests/test_render_pipeline.py -q`
Expected: FAIL — uploads lack `audio/original.m4a`.

- [ ] **Step 3: Implement** in `render.py`

Imports: `from . import original as original_audio` and `from . import waves`.

Change `_final_video` signature to take the already-downloaded `local: Path` and its `probe: dict`:

```python
def _final_video(r: _Render, source: Mapping[str, Any], local: Path, probe: Mapping[str, Any], wav: Path, cover: Path,
                 visualizer: Mapping[str, Any], duration_ms: int, out: Path, background: Path | None = None) -> None:
    timeout = r.settings.ffmpeg_timeout
    stream = video.video_stream(probe) if source["media_kind"] == "video" else None
    ... (rest unchanged)
```

In `render_package`, after `r.checkpoint(40)` and the accompaniment encode/checks:

```python
    timeout = settings.ffmpeg_timeout
    local = r.download_verified(source["key"], source["sha256"], r.ws / "source", "source")
    source_probe = ffmpeg.probe(local, timeout=timeout, cancel_event=r.cancel)
    orig_wav = None
    if original_audio.has_audio(source_probe):
        orig_wav = original_audio.decode_wav(local, r.ws / "original" / "original.wav", duration_ms=duration,
                                             timeout=timeout, cancel_event=r.cancel)
        orig_m4a = root / "audio" / "original.m4a"
        package.encode_aac(orig_wav, orig_m4a, timeout=timeout, cancel_event=r.cancel)
        video.check_audio(ffmpeg.probe(orig_m4a, timeout=timeout, cancel_event=r.cancel), duration, "aac")
```

Replace the `_final_video(...)` call with `_final_video(r, source, local, source_probe, wav, cover, visualizer, duration, root / "video" / "final.mp4", background)`. After it:

```python
    if video.video_stream(source_probe) is None and visualizer.get("show_wave"):
        waves.write_waves(wav, orig_wav, root / "visualizer" / "waves.json", duration_ms=duration,
                          color=visualizer["foreground"])
```

Note: for an `audio` source `video.video_stream(probe)` must return `None`; if it can pick cover-art streams, use `source["media_kind"] != "video" or video.video_stream(source_probe) is None` — mirror exactly the condition `_final_video` uses to choose the visualizer.

Docstring (lines 42-49): "Both package modes write the nine package files, `audio/original.m4a` when the source has audio, `visualizer/waves.json` for visualizer videos with `show_wave`, and `manifest.json` (uploaded last) …". Also update the module docstring sentence "They never fetch ... full source" — it is about previews only; leave it, but add "Packages always fetch the source for the original track."

- [ ] **Step 4: Run all worker tests**

Run: `cd worker && python -m pytest -q`
Expected: PASS. Fix any other test that asserted "source never downloaded for audio sources" by inverting the assertion (the source is now always downloaded for packages; previews still never download it).

- [ ] **Step 5: Commit**

```bash
git add worker
git commit -m "feat(worker): packages carry the original track and browser wave data"
```

---

### Task 6: API verification accepts optional files

**Files:**
- Modify: `internal/packages/verify.go:19-48`, `:281-293`, doc comment `:158-168`
- Modify: `internal/packages/service_test.go:400-445` (`renderPackage` helper uploads every file in `r.files`)
- Test: `internal/packages/verify_optional_test.go` (new)

- [ ] **Step 1: Make the test helper able to stage extra files**

In `renderPackage` and `renderSeparatedPackage`, change the upload loop from `for _, p := range paths` to every key of `r.files`, sorted, with the MIME from `packageMIME`:

```go
	uploads := make([]string, 0, len(r.files))
	for p := range r.files {
		uploads = append(uploads, p)
	}
	sort.Strings(uploads)
	for _, p := range uploads {
		mime, ok := packageMIME(p)
		if !ok {
			mime = "application/octet-stream"
		}
		e.putObject(t, prefix+p, mime, r.files[p])
	}
```

Add a mutator in `service_test.go`:

```go
// withOptionalFiles stages audio/original.m4a and visualizer/waves.json and lists them in the manifest.
func withOptionalFiles(r *rendered) {
	files := r.manifest["files"].([]any)
	for _, f := range OptionalPackageFiles {
		r.files[f.Path] = []byte("optional " + f.Path)
		files = append(files, map[string]any{"path": f.Path, "mime": f.MIME, "size_bytes": len(r.files[f.Path]), "sha256": sha(r.files[f.Path])})
	}
	r.manifest["files"] = files
}
```

- [ ] **Step 2: Write the failing tests** (`internal/packages/verify_optional_test.go`)

Model them on an existing successful-publication test in `service_test.go` (search for a test that calls `e.renderPackage(t, render.Job.ID, nil)` then `e.jobs.Complete` and checks the package): same setup, but with `withOptionalFiles`.

```go
package packages

import (
	"context"
	"testing"

	"karaoke/internal/auth"
	"karaoke/internal/jobs"
)

func TestVerifyPublishesOptionalFiles(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
	sf := e.soundfont(t, admin, sf2("optional-"+randHex(8)))
	production := e.production(t, owner, 3)
	_, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
	lease := e.lease(t, render.Job.ID)
	staged := e.renderPackage(t, render.Job.ID, withOptionalFiles)
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	for _, f := range OptionalPackageFiles {
		signed, err := e.svc.FileURL(context.Background(), owner, render.Job.ID, f.Path)
		if err != nil {
			t.Fatalf("FileURL %s: %v", f.Path, err)
		}
		if status, body := httpGet(t, signed.URL); status != 200 || string(body) != string(staged.files[f.Path]) {
			t.Fatalf("GET %s status=%d body=%q", f.Path, status, body)
		}
	}
}

func TestVerifyRejectsUnknownExtraFile(t *testing.T) {
	e := newEnv(t)
	admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
	sf := e.soundfont(t, admin, sf2("unknown-"+randHex(8)))
	production := e.production(t, owner, 3)
	_, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
	lease := e.lease(t, render.Job.ID)
	staged := e.renderPackage(t, render.Job.ID, func(r *rendered) {
		r.files["extra.bin"] = []byte("x")
		r.manifest["files"] = append(r.manifest["files"].([]any),
			map[string]any{"path": "extra.bin", "mime": "application/octet-stream", "size_bytes": 1, "sha256": sha([]byte("x"))})
	})
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err == nil {
		t.Fatal("a manifest with an unknown file was published")
	}
}
```

(If `Complete` records verification failures on the job instead of returning an error, assert the way the existing "manifest must list exactly the nine package files" test does — find it with `grep -n "nine package files" internal/packages/*_test.go`.)

- [ ] **Step 3: Run to verify failure**

Run: `go test ./internal/packages/ -run "TestVerify(Publishes|Rejects)" -count=1`
Expected: FAIL — `undefined: OptionalPackageFiles`.

- [ ] **Step 4: Implement** in `verify.go`

```go
// OptionalPackageFiles may additionally be listed (packages rendered since
// 2026-12-19): the original track and the browser-drawn wave data.
var OptionalPackageFiles = []struct{ Path, MIME string }{
	{"audio/original.m4a", "audio/mp4"},
	{"visualizer/waves.json", "application/json"},
}

// Paths of the optional files, as constants for the signers.
const (
	OriginalAudioPath = "audio/original.m4a"
	WavesPath         = "visualizer/waves.json"
)
```

`packageMIME` searches both lists. Replace the count check at 281-293:

```go
	if len(doc.Files) < len(PackageFiles) || len(doc.Files) > len(PackageFiles)+len(OptionalPackageFiles) {
		return nil, badOutput("the manifest must list the nine package files and only known optional files")
	}
	seen := map[string]bool{}
	files := make([]jobs.PackageFile, 0, len(doc.Files))
	for _, f := range doc.Files {
		mime, ok := packageMIME(f.Path)
		if !ok || seen[f.Path] || !safePath(f.Path) || f.MIME != mime {
			return nil, badOutput("the manifest must list the nine package files and only known optional files, with their MIME types")
		}
		seen[f.Path] = true
		files = append(files, ...unchanged...)
	}
	for _, f := range PackageFiles {
		if !seen[f.Path] {
			return nil, badOutput("the manifest must list the nine package files and only known optional files")
		}
	}
```

Update the `PackageFiles` and `Verify` doc comments ("exactly the nine package files" → "the nine package files plus any known optional files").

- [ ] **Step 5: Run the package tests**

Run: `go test ./internal/packages/ ./internal/contracts/ -count=1`
Expected: PASS. Existing tests asserting the "exactly the nine" message: update their expected message substring to "nine package files".

- [ ] **Step 6: Commit**

```bash
git add internal/packages
git commit -m "feat(packages): verify and publish optional original and waves files"
```

---

### Task 7: Participants get signed URLs for the optional files

**Files:**
- Modify: `internal/packages/participant.go`
- Modify: `internal/catalog/model.go:45-57`, `internal/catalog/service.go:112-118`
- Test: `internal/packages/participant_test.go`, `internal/catalog/player_test.go`

- [ ] **Step 1: Write the failing tests**

In `participant_test.go` add (setup copied from `TestParticipantMediaSignsOnlyVideoAndWords`, with `withOptionalFiles`):

```go
func TestParticipantMediaSignsOptionalFilesWhenListed(t *testing.T) {
	e := newEnv(t)
	participant := e.user(t, auth.RoleParticipant)
	admin, owner := e.user(t, auth.RoleAdmin), e.user(t, auth.RoleEditor)
	sf := e.soundfont(t, admin, sf2("participant-opt-"+randHex(8)))
	production := e.production(t, owner, 3)
	_, render := e.requestRender(t, owner, production.Revision, renderBody(sf))
	lease := e.lease(t, render.Job.ID)
	staged := e.renderPackage(t, render.Job.ID, withOptionalFiles)
	if err := e.jobs.Complete(context.Background(), render.Job.ID, jobs.CompleteInput{LeaseToken: lease, Output: staged.output}); err != nil {
		t.Fatal(err)
	}
	store := recordParticipantSigning(e)
	got, err := e.svc.ParticipantMedia(context.Background(), participant, Package{ID: render.Job.ID, ProductionID: production.ID}, 25*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.Original == nil || got.Waves == nil {
		t.Fatalf("optional media not signed: %+v", got)
	}
	for path, signed := range map[string]*SignedURL{OriginalAudioPath: got.Original, WavesPath: got.Waves} {
		if status, body := httpGet(t, signed.URL); status != http.StatusOK || string(body) != string(staged.files[path]) {
			t.Fatalf("GET %s status=%d body=%q", path, status, body)
		}
	}
	if len(store.getKeys) != 4 || store.puts != 0 {
		t.Fatalf("signing calls GET=%v PUT=%d", store.getKeys, store.puts)
	}
}
```

In `TestParticipantMediaSignsOnlyVideoAndWords` add after `got` is obtained: `if got.Original != nil || got.Waves != nil { t.Fatalf("old package signed optional media: %+v", got) }`, and extend the JSON check: `if strings.Contains(string(encoded), "original") || strings.Contains(string(encoded), "waves") { t.Fatalf(...) }` (fields are omitted when nil).

Remove `"source"` from the forbidden-words list only if the new JSON contains it (it does not: field names are `original` and `waves`).

In `internal/catalog/player_test.go`, make `recordingPlayerSigner.ParticipantMedia` return `Original` and `Waves` when a new field `withOptional bool` is set, and add a test asserting the descriptor JSON carries `"original"` and `"waves"` objects in that case and omits them otherwise (follow the existing decode helpers `decodePlayerResponse` / `assertPlayerSnapshot`).

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/packages/ ./internal/catalog/ -run "Participant|Player" -count=1`
Expected: FAIL — `got.Original undefined`.

- [ ] **Step 3: Implement**

`participant.go`:

```go
type ParticipantMedia struct {
	Video    SignedURL  `json:"video"`
	Words    SignedURL  `json:"words"`
	Original *SignedURL `json:"original,omitempty"`
	Waves    *SignedURL `json:"waves,omitempty"`
}
```

After signing video and words:

```go
	media := ParticipantMedia{
		Video: SignedURL{URL: video.URL, ExpiresAt: video.ExpiresAt},
		Words: SignedURL{URL: words.URL, ExpiresAt: words.ExpiresAt},
	}
	for _, opt := range []struct {
		path string
		dst  **SignedURL
	}{{OriginalAudioPath, &media.Original}, {WavesPath, &media.Waves}} {
		if !listed[opt.path] {
			continue
		}
		req, err := s.store.PresignGet(ctx, storage.Public, prefix+opt.path, ttl)
		if err != nil {
			return ParticipantMedia{}, err
		}
		*opt.dst = &SignedURL{URL: req.URL, ExpiresAt: req.ExpiresAt}
	}
	return media, nil
```

Update the doc comments: "signs the video, the word timing file and, when the manifest lists them, the original track and the wave data".

`catalog/model.go` `PlayerDescriptor`: add

```go
	Original          *packages.SignedURL `json:"original,omitempty"`
	Waves             *packages.SignedURL `json:"waves,omitempty"`
```

`catalog/service.go`: `Video: media.Video, Words: media.Words, Original: media.Original, Waves: media.Waves,`.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal
git commit -m "feat(catalog): participants receive the original track and wave data"
```

---

### Task 8: Web API types and paths

**Files:**
- Modify: `web/src/api/catalog.ts:26-30`, `web/src/api/packages.ts:70-71`

- [ ] **Step 1: Implement** (types only; covered by later tests and `tsc`)

`catalog.ts`:

```ts
export type PlayerDescriptor = Omit<CatalogItem, 'is_favorite' | 'published_at'> & {
  package_id: string
  video: SignedUrl
  words: SignedUrl
  /** Present for packages that publish the original track. */
  original?: SignedUrl
  /** Present for visualizer packages with browser-drawn wave data. */
  waves?: SignedUrl
}
```

`packages.ts` after `WORDS_PATH`:

```ts
export const ORIGINAL_PATH = 'audio/original.m4a'
export const WAVES_PATH = 'visualizer/waves.json'

export function getPackageWaves(id: string, signal?: AbortSignal): Promise<unknown> {
  return apiFetch<unknown>(packageFileUrl(id, WAVES_PATH), { signal })
}
```

(Place `getPackageWaves` next to `getPackageWords`; `packageFileUrl` is defined in the same file.)

- [ ] **Step 2: Typecheck**

Run: `cd web && npx tsc -b`
Expected: no errors.

- [ ] **Step 3: Commit**

```bash
git add web/src/api
git commit -m "feat(web): player descriptor carries original and waves URLs"
```

---

### Task 9: Browser-local player preferences

**Files:**
- Create: `web/src/packages/playerPrefs.ts`
- Test: `web/src/packages/playerPrefs.test.ts`

- [ ] **Step 1: Write the failing test**

```ts
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  CAPTION_SIZE_STORAGE_KEY,
  CONTRAST_STORAGE_KEY,
  readCaptionSizePreference,
  readContrastPreference,
  readTrackPreference,
  readWavePreference,
  TRACK_STORAGE_KEY,
  WAVE_STORAGE_KEY,
  writeCaptionSizePreference,
  writeContrastPreference,
  writeTrackPreference,
  writeWavePreference,
} from './playerPrefs'

afterEach(() => {
  vi.restoreAllMocks()
  window.localStorage.clear()
})

describe('player preferences', () => {
  it('defaults to a normal wave and the backing track', () => {
    expect(readWavePreference()).toBe('normal')
    expect(readTrackPreference()).toBe('accompaniment')
  })

  it('round-trips valid values in localStorage', () => {
    writeWavePreference('pale')
    writeTrackPreference('original')
    expect(window.localStorage.getItem(WAVE_STORAGE_KEY)).toBe('pale')
    expect(window.localStorage.getItem(TRACK_STORAGE_KEY)).toBe('original')
    expect(readWavePreference()).toBe('pale')
    expect(readTrackPreference()).toBe('original')
  })

  it('ignores unknown stored values', () => {
    window.localStorage.setItem(WAVE_STORAGE_KEY, 'loud')
    window.localStorage.setItem(TRACK_STORAGE_KEY, 'vocals')
    expect(readWavePreference()).toBe('normal')
    expect(readTrackPreference()).toBe('accompaniment')
  })

  it('remembers the caption size and high contrast', () => {
    expect(readCaptionSizePreference()).toBe('medium')
    expect(readContrastPreference()).toBe(false)
    writeCaptionSizePreference('xlarge')
    writeContrastPreference(true)
    expect(window.localStorage.getItem(CAPTION_SIZE_STORAGE_KEY)).toBe('xlarge')
    expect(window.localStorage.getItem(CONTRAST_STORAGE_KEY)).toBe('high')
    expect(readCaptionSizePreference()).toBe('xlarge')
    expect(readContrastPreference()).toBe(true)
    writeContrastPreference(false)
    expect(readContrastPreference()).toBe(false)
    window.localStorage.setItem(CAPTION_SIZE_STORAGE_KEY, 'huge')
    expect(readCaptionSizePreference()).toBe('medium')
  })

  it('survives unavailable storage', () => {
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(readWavePreference()).toBe('normal')
    expect(() => writeWavePreference('off')).not.toThrow()
    expect(() => writeTrackPreference('original')).not.toThrow()
  })
})
```

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/packages/playerPrefs.test.ts`
Expected: FAIL — module not found.

- [ ] **Step 3: Implement** `web/src/packages/playerPrefs.ts`

```ts
/**
 * Player choices remembered by this browser only (never in user settings on
 * the server). Storage may be unavailable; the in-memory choice still works.
 */
export type WaveMode = 'normal' | 'pale' | 'off'
export type TrackChoice = 'accompaniment' | 'original'

export const WAVE_STORAGE_KEY = 'karaoke.player.wave'
export const TRACK_STORAGE_KEY = 'karaoke.player.track'

export const WAVE_MODES: readonly (readonly [WaveMode, string])[] = [
  ['normal', 'Обычная'],
  ['pale', 'Бледная'],
  ['off', 'Выкл'],
]

function read<T extends string>(key: string, allowed: readonly T[], fallback: T): T {
  try {
    const value = window.localStorage.getItem(key)
    return allowed.includes(value as T) ? (value as T) : fallback
  } catch {
    return fallback
  }
}

function write(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // The in-memory choice remains usable when browser storage is unavailable.
  }
}

export const readWavePreference = (): WaveMode => read(WAVE_STORAGE_KEY, ['normal', 'pale', 'off'], 'normal')
export const writeWavePreference = (mode: WaveMode): void => write(WAVE_STORAGE_KEY, mode)
export const readTrackPreference = (): TrackChoice => read(TRACK_STORAGE_KEY, ['accompaniment', 'original'], 'accompaniment')
export const writeTrackPreference = (track: TrackChoice): void => write(TRACK_STORAGE_KEY, track)

export type CaptionSize = 'small' | 'medium' | 'large' | 'xlarge'
export const CAPTION_SIZE_STORAGE_KEY = 'karaoke.player.caption-size'
export const CONTRAST_STORAGE_KEY = 'karaoke.player.contrast'

export const readCaptionSizePreference = (): CaptionSize =>
  read(CAPTION_SIZE_STORAGE_KEY, ['small', 'medium', 'large', 'xlarge'], 'medium')
export const writeCaptionSizePreference = (size: CaptionSize): void => write(CAPTION_SIZE_STORAGE_KEY, size)
export const readContrastPreference = (): boolean => read(CONTRAST_STORAGE_KEY, ['high', 'normal'], 'normal') === 'high'
export const writeContrastPreference = (high: boolean): void => write(CONTRAST_STORAGE_KEY, high ? 'high' : 'normal')
```

- [ ] **Step 4: Run test**

Run: `cd web && npx vitest run src/packages/playerPrefs.test.ts`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src/packages/playerPrefs.ts web/src/packages/playerPrefs.test.ts
git commit -m "feat(player): browser-local wave, track, caption size and contrast preferences"
```

---

### Task 10: `waves.json` parsing and geometry

**Files:**
- Create: `web/src/packages/waves.ts`
- Test: `web/src/packages/waves.test.ts`

- [ ] **Step 1: Write the failing test**

```ts
import { describe, expect, it } from 'vitest'
import { frameSamples, parseWaves, waveBand } from './waves'

const b64 = (bytes: number[]) => btoa(String.fromCharCode(...bytes.map((b) => (b + 256) % 256)))
const doc = (over: Record<string, unknown> = {}) => ({
  version: 1, fps: 30, points: 2, frames: 2, color: '#F4F4F5',
  tracks: { accompaniment: b64([1, -1, 2, -2]), original: b64([10, -10, 20, -20]) },
  ...over,
})

describe('parseWaves', () => {
  it('decodes both tracks as int8', () => {
    const w = parseWaves(doc())!
    expect(w.color).toBe('#F4F4F5')
    expect(Array.from(w.tracks.accompaniment)).toEqual([1, -1, 2, -2])
    expect(Array.from(w.tracks.original!)).toEqual([10, -10, 20, -20])
  })

  it('accepts a document without the original track', () => {
    const d = doc({ tracks: { accompaniment: b64([0, 0, 0, 0]) } })
    expect(parseWaves(d)!.tracks.original).toBeUndefined()
  })

  it.each([
    ['wrong version', { version: 2 }],
    ['bad colour', { color: 'red' }],
    ['length mismatch', { frames: 3 }],
    ['missing accompaniment', { tracks: {} }],
    ['bad base64', { tracks: { accompaniment: '***' } }],
  ])('rejects %s', (_name, over) => {
    expect(parseWaves(doc(over))).toBeNull()
  })
})

describe('frameSamples', () => {
  it('returns the frame at the time, clamped to the last frame', () => {
    const w = parseWaves(doc())!
    expect(Array.from(frameSamples(w, 'accompaniment', 0))).toEqual([1, -1])
    expect(Array.from(frameSamples(w, 'accompaniment', 40))).toEqual([2, -2])
    expect(Array.from(frameSamples(w, 'original', 99_999))).toEqual([20, -20])
  })

  it('falls back to the backing track when the original is absent', () => {
    const w = parseWaves(doc({ tracks: { accompaniment: b64([1, -1, 2, -2]) } }))!
    expect(Array.from(frameSamples(w, 'original', 0))).toEqual([1, -1])
  })
})

describe('waveBand', () => {
  it('places the band like the former burned-in wave inside a letterboxed video', () => {
    // 1280x720 video shown in a 1000x1000 box: content 1000x562.5, top 218.75
    const band = waveBand({ width: 1000, height: 1000 }, { width: 1280, height: 720 })
    expect(band.x).toBe(0)
    expect(band.width).toBe(1000)
    expect(band.height).toBeCloseTo(562.5 * 200 / 720)
    expect(band.y).toBeCloseTo(218.75 + 562.5 * (720 - 60 - 200) / 720)
  })

  it('uses the full box when the video size is unknown', () => {
    expect(waveBand({ width: 1280, height: 720 }, { width: 0, height: 0 })).toEqual({ x: 0, y: 460, width: 1280, height: 200 })
  })
})
```

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/packages/waves.test.ts`
Expected: FAIL — module not found.

- [ ] **Step 3: Implement** `web/src/packages/waves.ts`

```ts
import type { TrackChoice } from './playerPrefs'

/** Parsed visualizer/waves.json: per-frame int8 waveform samples of each track. */
export type Waves = {
  fps: number
  points: number
  frames: number
  color: string
  tracks: { accompaniment: Int8Array; original?: Int8Array }
}

const COLOR = /^#[0-9A-Fa-f]{6}$/

function decode(value: unknown, length: number): Int8Array | null {
  if (typeof value !== 'string') return null
  let binary: string
  try {
    binary = atob(value)
  } catch {
    return null
  }
  if (binary.length !== length) return null
  const out = new Int8Array(length)
  for (let i = 0; i < length; i++) out[i] = (binary.charCodeAt(i) << 24) >> 24
  return out
}

/** Validates a waves.json document; null if unusable (the wave is then not drawn). */
export function parseWaves(data: unknown): Waves | null {
  if (!data || typeof data !== 'object') return null
  const d = data as Record<string, unknown>
  const { fps, points, frames, color, tracks } = d
  if (d.version !== 1 || !Number.isInteger(fps) || !Number.isInteger(points) || !Number.isInteger(frames)) return null
  if ((fps as number) <= 0 || (points as number) <= 0 || (frames as number) <= 0) return null
  if (typeof color !== 'string' || !COLOR.test(color) || !tracks || typeof tracks !== 'object') return null
  const t = tracks as Record<string, unknown>
  const length = (frames as number) * (points as number)
  const accompaniment = decode(t.accompaniment, length)
  if (!accompaniment) return null
  let original: Int8Array | undefined
  if (t.original !== undefined) {
    const decoded = decode(t.original, length)
    if (!decoded) return null
    original = decoded
  }
  return { fps: fps as number, points: points as number, frames: frames as number, color, tracks: { accompaniment, original } }
}

/** The samples of the frame playing at ms for the track (the backing track if the original is absent). */
export function frameSamples(waves: Waves, track: TrackChoice, ms: number): Int8Array {
  const data = (track === 'original' && waves.tracks.original) || waves.tracks.accompaniment
  const frame = Math.min(waves.frames - 1, Math.max(0, Math.floor((ms / 1000) * waves.fps)))
  return data.subarray(frame * waves.points, (frame + 1) * waves.points)
}

type Size = { width: number; height: number }
export type Rect = { x: number; y: number; width: number; height: number }

/** Reference geometry of the former burned-in wave in the 1280x720 visualizer frame. */
const FRAME_H = 720
const BAND_H = 200
const BAND_BOTTOM = 60

/** Where the wave band lies in a box showing the video "contain"-fitted. */
export function waveBand(box: Size, video: Size): Rect {
  let content: Rect = { x: 0, y: 0, width: box.width, height: box.height }
  if (video.width > 0 && video.height > 0) {
    const scale = Math.min(box.width / video.width, box.height / video.height)
    const width = video.width * scale
    const height = video.height * scale
    content = { x: (box.width - width) / 2, y: (box.height - height) / 2, width, height }
  }
  const k = content.height / FRAME_H
  return { x: content.x, y: content.y + (FRAME_H - BAND_BOTTOM - BAND_H) * k, width: content.width, height: BAND_H * k }
}
```

- [ ] **Step 4: Run test**

Run: `cd web && npx vitest run src/packages/waves.test.ts`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src/packages/waves.ts web/src/packages/waves.test.ts
git commit -m "feat(player): parse wave data and place the wave band"
```

---

### Task 11: Keeping the original `<audio>` in sync

**Files:**
- Create: `web/src/packages/trackSync.ts`
- Test: `web/src/packages/trackSync.test.ts`

Design: `attachTrackSync(video, audio, getTrack)` attaches listeners and returns a detach function. It never pauses or seeks the video. `applyTrack(video, audio, track, audioReady)` sets the mute flags. `driftStep(...)` is pure.

- [ ] **Step 1: Write the failing test**

```ts
import { describe, expect, it, vi } from 'vitest'
import { applyTrack, attachTrackSync, driftStep } from './trackSync'

class FakeMedia extends EventTarget {
  currentTime = 0
  playbackRate = 1
  paused = true
  muted = false
  volume = 1
  readyState = 4
  play = vi.fn(() => {
    this.paused = false
    return Promise.resolve()
  })
  pause = vi.fn(() => {
    this.paused = true
  })
  fire(type: string) {
    this.dispatchEvent(new Event(type))
  }
}
const asMedia = (m: FakeMedia) => m as unknown as HTMLMediaElement

describe('driftStep', () => {
  it('keeps the video rate when in sync', () => {
    expect(driftStep(10, 10.02, 1)).toEqual({ rate: 1 })
  })
  it('nudges the rate for small drift', () => {
    expect(driftStep(10, 10.1, 1)).toEqual({ rate: 0.97 })
    expect(driftStep(10, 9.9, 1)).toEqual({ rate: 1.03 })
  })
  it('seeks for large drift', () => {
    expect(driftStep(10, 10.5, 1.25)).toEqual({ rate: 1.25, seek: 10 })
  })
})

describe('applyTrack', () => {
  it('mutes the video only when the original is selected and ready', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    applyTrack(asMedia(v), asMedia(a), 'original', true)
    expect([v.muted, a.muted]).toEqual([true, false])
    applyTrack(asMedia(v), asMedia(a), 'original', false)
    expect([v.muted, a.muted]).toEqual([false, true])
    applyTrack(asMedia(v), asMedia(a), 'accompaniment', true)
    expect([v.muted, a.muted]).toEqual([false, true])
  })
})

describe('attachTrackSync', () => {
  it('follows play, pause, seek and drift without touching the video', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    const detach = attachTrackSync(asMedia(v), asMedia(a))
    v.currentTime = 5
    v.paused = false
    v.fire('playing')
    expect(a.currentTime).toBe(5)
    expect(a.play).toHaveBeenCalled()
    v.currentTime = 30
    v.fire('seeking')
    expect(a.currentTime).toBe(30)
    a.currentTime = 30.1
    v.fire('timeupdate')
    expect(a.playbackRate).toBe(0.97)
    v.paused = true
    v.fire('pause')
    expect(a.pause).toHaveBeenCalled()
    expect(v.play).not.toHaveBeenCalled()
    expect(v.pause).not.toHaveBeenCalled()
    detach()
    v.currentTime = 50
    v.fire('seeking')
    expect(a.currentTime).toBe(30.1)
  })

  it('mirrors the video volume', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    attachTrackSync(asMedia(v), asMedia(a))
    v.volume = 0.4
    v.fire('volumechange')
    expect(a.volume).toBe(0.4)
  })
})
```

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/packages/trackSync.test.ts`
Expected: FAIL — module not found.

- [ ] **Step 3: Implement** `web/src/packages/trackSync.ts`

```ts
import type { TrackChoice } from './playerPrefs'

/** Drift (s) below which the audio simply follows the video rate. */
export const SYNC_TOLERANCE_S = 0.04
/** Drift (s) above which the audio is re-seeked instead of nudged. */
export const SEEK_THRESHOLD_S = 0.15
const NUDGE = 0.03

/** One correction of the original-track audio against the video clock. */
export function driftStep(videoTime: number, audioTime: number, videoRate: number): { rate: number; seek?: number } {
  const drift = audioTime - videoTime
  if (Math.abs(drift) > SEEK_THRESHOLD_S) return { rate: videoRate, seek: videoTime }
  if (Math.abs(drift) > SYNC_TOLERANCE_S) return { rate: Math.round(videoRate * (drift > 0 ? 1 - NUDGE : 1 + NUDGE) * 100) / 100 }
  return { rate: videoRate }
}

/**
 * Which element is heard. Only `muted` is used (iOS ignores `volume`), so the
 * switch never interrupts playback. The original is heard only once it can play.
 */
export function applyTrack(video: HTMLMediaElement, audio: HTMLMediaElement, track: TrackChoice, audioReady: boolean): void {
  const original = track === 'original' && audioReady
  video.muted = original
  audio.muted = !original
}

/**
 * Keeps the original-track <audio> on the <video> clock. The video is the
 * master: this never plays, pauses or seeks it. Returns the detach function.
 */
export function attachTrackSync(video: HTMLMediaElement, audio: HTMLMediaElement): () => void {
  const follow = () => {
    audio.currentTime = video.currentTime
    audio.playbackRate = video.playbackRate
    if (!video.paused) void audio.play()?.catch(() => {})
  }
  const stop = () => {
    if (!audio.paused) audio.pause()
  }
  const seek = () => {
    audio.currentTime = video.currentTime
  }
  const correct = () => {
    if (video.paused) return
    const step = driftStep(video.currentTime, audio.currentTime, video.playbackRate)
    if (step.seek !== undefined) audio.currentTime = step.seek
    audio.playbackRate = step.rate
    if (audio.paused) void audio.play()?.catch(() => {})
  }
  const volume = () => {
    audio.volume = video.volume
  }
  const handlers: [string, () => void][] = [
    ['playing', follow],
    ['pause', stop],
    ['waiting', stop],
    ['ended', stop],
    ['seeking', seek],
    ['ratechange', correct],
    ['timeupdate', correct],
    ['volumechange', volume],
  ]
  for (const [type, fn] of handlers) video.addEventListener(type, fn)
  return () => {
    for (const [type, fn] of handlers) video.removeEventListener(type, fn)
    stop()
  }
}
```

Note on `volumechange`: `applyTrack` changing `video.muted` also fires `volumechange`; `volume()` copies only `volume`, never `muted`, so that is harmless.

- [ ] **Step 4: Run test**

Run: `cd web && npx vitest run src/packages/trackSync.test.ts`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src/packages/trackSync.ts web/src/packages/trackSync.test.ts
git commit -m "feat(player): keep the original track in sync with the video"
```

---

### Task 12: `WaveCanvas` component

**Files:**
- Create: `web/src/packages/WaveCanvas.tsx`
- Test: `web/src/packages/WaveCanvas.test.tsx`
- Modify: `web/src/packages/player.css`

- [ ] **Step 1: Write the failing test**

```tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { WaveCanvas } from './WaveCanvas'
import type { Waves } from './waves'

const waves: Waves = { fps: 30, points: 2, frames: 1, color: '#F4F4F5', tracks: { accompaniment: new Int8Array([1, -1]) } }

describe('WaveCanvas', () => {
  it('renders nothing when off', () => {
    const { container } = render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode="off" video={null} />)
    expect(container.querySelector('canvas')).toBeNull()
  })

  it.each([
    ['normal', '1'],
    ['pale', '0.35'],
  ] as const)('renders the %s mode with its opacity', (mode, opacity) => {
    render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode={mode} video={null} />)
    const canvas = screen.getByTestId('karaoke-wave')
    expect(canvas.getAttribute('data-mode')).toBe(mode)
    expect((canvas as HTMLCanvasElement).style.opacity).toBe(opacity)
    expect(canvas.getAttribute('aria-hidden')).toBe('true')
  })
})
```

(jsdom returns `null` from `getContext`; the component must not throw in that case.)

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/packages/WaveCanvas.test.tsx`
Expected: FAIL — module not found.

- [ ] **Step 3: Implement** `web/src/packages/WaveCanvas.tsx`

```tsx
import { useEffect, useRef, type ReactElement } from 'react'
import type { TrackChoice, WaveMode } from './playerPrefs'
import { frameSamples, waveBand, type Waves } from './waves'

const OPACITY: Record<Exclude<WaveMode, 'off'>, string> = { normal: '1', pale: '0.35' }

type Props = { waves: Waves; track: TrackChoice; ms: number; mode: WaveMode; video: HTMLVideoElement | null }

/**
 * The wave over the visualizer video, drawn where the burned-in FFmpeg
 * `showwaves` line used to be (a centred line, like its `cline` mode).
 */
export function WaveCanvas({ waves, track, ms, mode, video }: Props): ReactElement | null {
  const ref = useRef<HTMLCanvasElement>(null)

  useEffect(() => {
    const canvas = ref.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return
    const dpr = window.devicePixelRatio || 1
    const box = { width: canvas.clientWidth, height: canvas.clientHeight }
    if (canvas.width !== Math.round(box.width * dpr) || canvas.height !== Math.round(box.height * dpr)) {
      canvas.width = Math.round(box.width * dpr)
      canvas.height = Math.round(box.height * dpr)
    }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    ctx.clearRect(0, 0, box.width, box.height)
    const band = waveBand(box, { width: video?.videoWidth ?? 0, height: video?.videoHeight ?? 0 })
    const samples = frameSamples(waves, track, ms)
    const mid = band.y + band.height / 2
    const step = samples.length > 1 ? band.width / (samples.length - 1) : 0
    ctx.fillStyle = waves.color
    ctx.beginPath()
    ctx.moveTo(band.x, mid)
    samples.forEach((s, i) => ctx.lineTo(band.x + i * step, mid - (Math.abs(s) / 127) * (band.height / 2)))
    for (let i = samples.length - 1; i >= 0; i--) ctx.lineTo(band.x + i * step, mid + (Math.abs(samples[i]) / 127) * (band.height / 2))
    ctx.closePath()
    ctx.fill()
  }, [waves, track, ms, mode, video])

  if (mode === 'off') return null
  return <canvas ref={ref} className="karaoke-wave" data-testid="karaoke-wave" data-mode={mode} aria-hidden="true" style={{ opacity: OPACITY[mode] }} />
}
```

`player.css` (after `.karaoke-video`):

```css
/* Browser-drawn wave over the visualizer video (replaces the burned-in line). */
.karaoke-wave {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
}
```

Make sure captions (`Captions`) stay above it: the canvas is rendered before `Captions` in the stage, so DOM order keeps captions on top; if `Captions` has no `position`/`z-index`, give `.karaoke-wave` `z-index: 0` and leave captions as they are.

- [ ] **Step 4: Run test**

Run: `cd web && npx vitest run src/packages/WaveCanvas.test.tsx`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src/packages/WaveCanvas.tsx web/src/packages/WaveCanvas.test.tsx web/src/packages/player.css
git commit -m "feat(player): draw the wave over the video in three modes"
```

---

### Task 13: Player core — controls, original `<audio>`, wave

**Files:**
- Modify: `web/src/packages/KaraokePlayerCore.tsx` (props `:126-135`, state `:162-180`, render `:510-548`)
- Test: `web/src/packages/KaraokePlayer.test.tsx`

New optional props on `KaraokePlayerCoreProps`:

```ts
  /** Resolves a signed URL of the original track; absent: no track switch. Memoized per sourceId. */
  resolveOriginal?: (signal?: AbortSignal) => Promise<SignedUrl>
  /** Loads the (unvalidated) waves.json document; absent: no wave control. Memoized per sourceId. */
  loadWaves?: (signal?: AbortSignal) => Promise<unknown>
```

Behaviour:
- Caption size and contrast are remembered too: replace the local `type CaptionSize` (line ~138) with the one exported from `playerPrefs.ts` (keep `SIZES` for labels, typed `readonly (readonly [CaptionSize, string])[]`); initialise `useState<CaptionSize>(readCaptionSizePreference)` and `useState(readContrastPreference)`; the select's `onChange` calls `setSize(v); writeCaptionSizePreference(v)`, the checkbox calls `setContrast(c); writeContrastPreference(c)`.
- `waveMode` state initialised from `readWavePreference()`, `track` from `readTrackPreference()`; changes call the `write*` helpers (only on user change — reading never writes, so catalog tests that assert empty storage keep passing).
- `waves` state: `null` until `loadWaves` resolves and `parseWaves` succeeds. A failure or invalid document just leaves `null` (no control, no error). Reloaded on `sourceId` change.
- Original: `originalUrl` state resolved via `resolveOriginal` on `sourceId` change; on `<audio>` `error` re-resolve **once** (like the video's auto-retry), then give up: `originalFailed = true`, show `<p className="muted" role="status">Оригинальный трек недоступен — играет минусовка.</p>`. Schedule a refresh with `refreshDelay(expires - Date.now())` (import already present) that only sets the new URL while the audio is paused; when playing, keep the old URL (it stays valid for the current request) — set it on the next `pause`.
- `audioReady` state: true on the audio's `canplay`/`canplaythrough`, false on `loadstart`/`emptied`/`error`.
- Effect: `applyTrack(video, audio, track, audioReady)` whenever any of them changes; if there is no original (`!resolveOriginal || originalFailed`) call `applyTrack(video, audio, 'accompaniment', false)` or, without an audio element, set `video.muted = false`.
- Effect: `attachTrackSync(video, audio)` while the audio element exists; detach on cleanup.
- Render, inside `.karaoke-stage`, before `Captions`:
  `{waves && <WaveCanvas waves={waves} track={track} ms={ms} mode={waveMode} video={videoRef.current} />}`
  and after the `<video>`: `{originalUrl && <audio ref={audioRef} src={originalUrl} preload="auto" muted data-testid="karaoke-original" />}`.
- Controls, after the contrast checkbox:

```tsx
        {waves && (
          <div className="field">
            <label htmlFor={`${ids}-wave`}>Волна</label>
            <select id={`${ids}-wave`} value={waveMode} onChange={(e) => changeWave(e.target.value as WaveMode)}>
              {WAVE_MODES.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
          </div>
        )}
        {resolveOriginal && !originalFailed && (
          <div className="karaoke-track" role="radiogroup" aria-label="Звук">
            {(['accompaniment', 'original'] as const).map((value) => (
              <label key={value} className="karaoke-check">
                <input type="radio" name={`${ids}-track`} value={value} checked={track === value} onChange={() => changeTrack(value)} />
                {value === 'accompaniment' ? 'Минусовка' : 'Оригинал'}
              </label>
            ))}
            {track === 'original' && !audioReady && <span className="muted" role="status">Загрузка оригинала…</span>}
          </div>
        )}
```

- [ ] **Step 1: Write the failing tests** (append to `KaraokePlayer.test.tsx`; reuse the file's `HTMLMediaElement` spies, which cover `<audio>` too, and its existing render helper for `KaraokePlayerCore` — read the top of the file and follow the pattern used for `resolveVideo`/`loadWords`)

```tsx
describe('original track and wave', () => {
  const signed = (url: string) => ({ url, expires_at: new Date(Date.now() + 3_600_000).toISOString() })
  const wavesDoc = {
    version: 1, fps: 30, points: 2, frames: 1, color: '#F4F4F5',
    tracks: { accompaniment: btoa('\x01\xff'), original: btoa('\x02\xfe') },
  }

  afterEach(() => window.localStorage.clear())

  it('hides both controls for a package without the new files', async () => {
    renderCore({}) // existing helper: only resolveVideo + loadWords
    await screen.findByRole('group', { name: 'Управление плеером' })
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
  })

  it('switches to the original without pausing and remembers the choice', async () => {
    renderCore({ resolveOriginal: () => Promise.resolve(signed('https://s/original.m4a')) })
    const audio = (await screen.findByTestId('karaoke-original')) as HTMLAudioElement
    const video = screen.getByTestId('karaoke-player').querySelector('video')!
    fireEvent(audio, new Event('canplay'))
    await userEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    const pauseCalls = vi.mocked(HTMLMediaElement.prototype.pause).mock.calls.length
    await userEvent.click(screen.getByRole('radio', { name: 'Оригинал' }))
    expect(video.muted).toBe(true)
    expect(audio.muted).toBe(false)
    expect(vi.mocked(HTMLMediaElement.prototype.pause).mock.calls.length).toBe(pauseCalls)
    expect(window.localStorage.getItem('karaoke.player.track')).toBe('original')
    await userEvent.click(screen.getByRole('radio', { name: 'Минусовка' }))
    expect(video.muted).toBe(false)
    expect(audio.muted).toBe(true)
  })

  it('keeps the backing track audible until the original can play', async () => {
    window.localStorage.setItem('karaoke.player.track', 'original')
    renderCore({ resolveOriginal: () => Promise.resolve(signed('https://s/original.m4a')) })
    const audio = (await screen.findByTestId('karaoke-original')) as HTMLAudioElement
    const video = screen.getByTestId('karaoke-player').querySelector('video')!
    expect(screen.getByRole('radio', { name: 'Оригинал' })).toBeChecked()
    expect(video.muted).toBe(false)
    expect(screen.getByText('Загрузка оригинала…')).toBeInTheDocument()
    fireEvent(audio, new Event('canplay'))
    await waitFor(() => expect(video.muted).toBe(true))
  })

  it('falls back to the backing track when the original cannot load', async () => {
    const resolveOriginal = vi.fn(() => Promise.resolve(signed('https://s/original.m4a')))
    renderCore({ resolveOriginal })
    let audio = (await screen.findByTestId('karaoke-original')) as HTMLAudioElement
    fireEvent(audio, new Event('error'))
    await waitFor(() => expect(resolveOriginal).toHaveBeenCalledTimes(2))
    audio = (await screen.findByTestId('karaoke-original')) as HTMLAudioElement
    fireEvent(audio, new Event('error'))
    expect(await screen.findByText('Оригинальный трек недоступен — играет минусовка.')).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
  })

  it('offers the wave modes and remembers them', async () => {
    renderCore({ loadWaves: () => Promise.resolve(wavesDoc) })
    const select = await screen.findByLabelText('Волна')
    expect(screen.getByTestId('karaoke-wave').getAttribute('data-mode')).toBe('normal')
    await userEvent.selectOptions(select, 'pale')
    expect(screen.getByTestId('karaoke-wave').getAttribute('data-mode')).toBe('pale')
    await userEvent.selectOptions(select, 'off')
    expect(screen.queryByTestId('karaoke-wave')).toBeNull()
    expect(window.localStorage.getItem('karaoke.player.wave')).toBe('off')
  })

  it('remembers the caption size and high contrast across players', async () => {
    const first = renderCore({})
    await userEvent.selectOptions(await screen.findByLabelText('Размер субтитров'), 'large')
    await userEvent.click(screen.getByLabelText('Высокий контраст'))
    first.unmount()
    renderCore({})
    expect(await screen.findByLabelText('Размер субтитров')).toHaveValue('large')
    expect(screen.getByLabelText('Высокий контраст')).toBeChecked()
    expect(screen.getByTestId('karaoke-player').getAttribute('data-contrast')).toBe('high')
  })

  it('ignores an invalid waves document', async () => {
    renderCore({ loadWaves: () => Promise.resolve({ version: 9 }) })
    await screen.findByRole('group', { name: 'Управление плеером' })
    expect(screen.queryByLabelText('Волна')).toBeNull()
  })
})
```

`renderCore(extra)` = the file's way of rendering `<KaraokePlayerCore sourceId=… resolveVideo=… loadWords=… {...extra} />`; if the file has no such helper, add one at the top of this describe block that renders the core with the same stub `resolveVideo`/`loadWords` the existing tests use. If the existing spies make `muted` read-only, add `vi.spyOn(HTMLMediaElement.prototype, 'muted', ...)` is NOT needed — jsdom implements `muted` as a plain reflecting property.

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/packages/KaraokePlayer.test.tsx`
Expected: FAIL — controls not found.

- [ ] **Step 3: Implement** the behaviour listed above in `KaraokePlayerCore.tsx`. Imports to add:

```ts
import {
  readCaptionSizePreference,
  readContrastPreference,
  readTrackPreference,
  readWavePreference,
  WAVE_MODES,
  writeCaptionSizePreference,
  writeContrastPreference,
  writeTrackPreference,
  writeWavePreference,
  type CaptionSize,
  type TrackChoice,
  type WaveMode,
} from './playerPrefs'
import { applyTrack, attachTrackSync } from './trackSync'
import { parseWaves, type Waves } from './waves'
import { WaveCanvas } from './WaveCanvas'
```

State and effects (place after the existing lyrics effect):

```ts
  const audioRef = useRef<HTMLAudioElement>(null)
  const [waveMode, setWaveMode] = useState<WaveMode>(readWavePreference)
  const [track, setTrack] = useState<TrackChoice>(readTrackPreference)
  const [waves, setWaves] = useState<Waves | null>(null)
  const [originalUrl, setOriginalUrl] = useState<string | null>(null)
  const [originalLoad, setOriginalLoad] = useState(0)
  const [originalFailed, setOriginalFailed] = useState(false)
  const [audioReady, setAudioReady] = useState(false)
  const originalRetriedRef = useRef(false)

  const changeWave = (mode: WaveMode) => {
    setWaveMode(mode)
    writeWavePreference(mode)
  }
  const changeTrack = (next: TrackChoice) => {
    setTrack(next)
    writeTrackPreference(next)
  }

  useEffect(() => {
    setWaves(null)
    if (!loadWaves) return
    const ctrl = new AbortController()
    loadWaves(ctrl.signal).then(
      (data) => {
        if (!ctrl.signal.aborted) setWaves(parseWaves(data))
      },
      () => {},
    )
    return () => ctrl.abort()
  }, [sourceId, loadWaves])

  useEffect(() => {
    originalRetriedRef.current = false
    setOriginalFailed(false)
    setOriginalUrl(null)
  }, [sourceId])

  useEffect(() => {
    if (!resolveOriginal) return
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    resolveOriginal(ctrl.signal).then(
      (signed) => {
        if (ctrl.signal.aborted) return
        const audio = audioRef.current
        // A refresh while the original plays keeps the current (still valid) URL.
        if (!audio || audio.paused) setOriginalUrl(signed.url)
        const expires = Date.parse(signed.expires_at)
        if (Number.isFinite(expires)) timer = setTimeout(() => setOriginalLoad((n) => n + 1), refreshDelay(expires - Date.now()))
      },
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        setOriginalFailed(true)
      },
    )
    return () => {
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [sourceId, resolveOriginal, originalLoad])

  useEffect(() => {
    const audio = audioRef.current
    if (!audio) return
    const ready = () => setAudioReady(true)
    const notReady = () => setAudioReady(false)
    const onError = () => {
      setAudioReady(false)
      if (!originalRetriedRef.current) {
        originalRetriedRef.current = true
        setOriginalUrl(null)
        setOriginalLoad((n) => n + 1)
        return
      }
      setOriginalFailed(true)
    }
    for (const t of ['canplay', 'canplaythrough']) audio.addEventListener(t, ready)
    for (const t of ['loadstart', 'emptied']) audio.addEventListener(t, notReady)
    audio.addEventListener('error', onError)
    return () => {
      for (const t of ['canplay', 'canplaythrough']) audio.removeEventListener(t, ready)
      for (const t of ['loadstart', 'emptied']) audio.removeEventListener(t, notReady)
      audio.removeEventListener('error', onError)
    }
  }, [originalUrl])

  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video) return
    if (!audio || originalFailed) {
      video.muted = false
      return
    }
    applyTrack(video, audio, track, audioReady)
  }, [track, audioReady, originalUrl, originalFailed])

  useEffect(() => {
    const video = videoRef.current
    const audio = audioRef.current
    if (!video || !audio || originalFailed) return
    return attachTrackSync(video, audio)
  }, [originalUrl, originalFailed])
```

Render the `<audio>` only while `originalUrl && !originalFailed`; the failure notice when `resolveOriginal && originalFailed`.

Destructure the two new props in the component signature.

- [ ] **Step 4: Run tests**

Run: `cd web && npx vitest run src/packages/ src/catalog/`
Expected: PASS (new and existing player tests).

- [ ] **Step 5: Commit**

```bash
git add web/src/packages
git commit -m "feat(player): wave mode select and seamless original-track switch"
```

---

### Task 14: Wire the loaders in the participant and staff players

**Files:**
- Modify: `web/src/catalog/ParticipantPlayerPage.tsx`
- Modify: `web/src/packages/KaraokePlayer.tsx`
- Test: `web/src/catalog/ParticipantPlayerPage.test.tsx`, `web/src/packages/KaraokePlayer.test.tsx`

- [ ] **Step 1: Write the failing tests**

`ParticipantPlayerPage.test.tsx` (follow the file's descriptor fixture; add `original` and `waves` signed URLs to it in a new test only):

```tsx
it('offers the original track and wave modes when the descriptor has them', async () => {
  // descriptorWith(extra) = the file's descriptor fixture spread with extra fields
  mockPlayer(descriptorWith({
    original: { url: 'https://storage/original.m4a', expires_at: farFuture },
    waves: { url: 'https://storage/waves.json', expires_at: farFuture },
  }))
  mockFetchJson('https://storage/waves.json', {
    version: 1, fps: 30, points: 2, frames: 1, color: '#F4F4F5', tracks: { accompaniment: btoa('\x01\xff') },
  })
  renderPage()
  expect(await screen.findByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
  expect(await screen.findByLabelText('Волна')).toBeInTheDocument()
  expect(screen.getByTestId('karaoke-original').getAttribute('src')).toBe('https://storage/original.m4a')
})

it('shows no new controls for an old descriptor', async () => {
  mockPlayer(descriptorWith({}))
  renderPage()
  await screen.findByRole('group', { name: 'Управление плеером' })
  expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
  expect(screen.queryByLabelText('Волна')).toBeNull()
})
```

`mockPlayer`, `descriptorWith`, `mockFetchJson`, `renderPage`, `farFuture` stand for whatever this test file already uses to stub `getCatalogPlayer`, the `fetch` of `words.url` and rendering; read the file and reuse them (the words fetch stub shows how `fetch` is mocked by URL).

`KaraokePlayer.test.tsx` — staff:

```tsx
it('staff player resolves the original and waves only when the manifest lists them', async () => {
  // stub getPackageFileSignedUrl / packageFileUrl fetches the way existing staff tests do
  render(<KaraokePlayer packageId={PKG} files={['video/final.mp4', 'lyrics/words.json', 'audio/original.m4a', 'visualizer/waves.json']} />)
  expect(await screen.findByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
})
```

- [ ] **Step 2: Run to verify failure**

Run: `cd web && npx vitest run src/catalog/ParticipantPlayerPage.test.tsx src/packages/KaraokePlayer.test.tsx`
Expected: FAIL.

- [ ] **Step 3: Implement**

`ParticipantPlayerPage.tsx`:
- Add refs `initialOriginalRef = useRef<SignedUrl | null>(null)` and `wavesRef = useRef<SignedUrl | null>(null)`; in `adopt` set `initialOriginalRef.current = descriptor.original ?? null` and `wavesRef.current = descriptor.waves ?? null`; in `refreshCurrent` also `wavesRef.current = next.waves ?? null`.
- Loaders:

```tsx
  const resolveOriginal = useCallback(
    async (signal?: AbortSignal): Promise<SignedUrl> => {
      const initial = initialOriginalRef.current
      if (initial) {
        await Promise.resolve()
        if (signal?.aborted) throw abortError()
        initialOriginalRef.current = null
        return initial
      }
      const next = await refreshCurrent(signal)
      if (!next.original) throw new Error('original_unavailable')
      return next.original
    },
    [refreshCurrent],
  )

  const loadWaves = useCallback(
    async (signal?: AbortSignal): Promise<unknown> => {
      let waves = wavesRef.current
      if (!waves) throw new Error('waves_unavailable')
      const expires = Date.parse(waves.expires_at)
      if (Number.isFinite(expires) && Date.now() >= expires - URL_EXPIRY_MARGIN_MS) {
        waves = (await refreshCurrent(signal)).waves ?? null
        if (!waves) throw new Error('waves_unavailable')
      }
      const response = await fetch(waves.url, { credentials: 'omit', signal })
      if (!response.ok) throw new Error('waves_unavailable')
      return response.json()
    },
    [refreshCurrent],
  )
```

- Pass them only when the descriptor has the files:

```tsx
          <KaraokePlayerCore
            sourceId={sourceId}
            resolveVideo={resolveVideo}
            loadWords={loadWords}
            resolveOriginal={descriptor.original ? resolveOriginal : undefined}
            loadWaves={descriptor.waves ? loadWaves : undefined}
            onSuperseded={onSuperseded}
          />
```

- Update the page doc comment: "Only the descriptor's signed files are used…".

`KaraokePlayer.tsx`:

```tsx
export function KaraokePlayer({ packageId, files }: { packageId: string; files?: readonly string[] }) {
  const resolveVideo = useCallback((signal?: AbortSignal) => getPackageFileSignedUrl(packageId, VIDEO_PATH, signal), [packageId])
  const loadWords = useCallback((signal?: AbortSignal) => getPackageWords(packageId, signal), [packageId])
  const resolveOriginal = useCallback((signal?: AbortSignal) => getPackageFileSignedUrl(packageId, ORIGINAL_PATH, signal), [packageId])
  const loadWaves = useCallback((signal?: AbortSignal) => getPackageWaves(packageId, signal), [packageId])
  return (
    <KaraokePlayerCore
      sourceId={packageId}
      resolveVideo={resolveVideo}
      loadWords={loadWords}
      resolveOriginal={files?.includes(ORIGINAL_PATH) ? resolveOriginal : undefined}
      loadWaves={files?.includes(WAVES_PATH) ? loadWaves : undefined}
    />
  )
}
```

In `PackagePlayerPage`: `<KaraokePlayer packageId={state.pkg.id} files={manifest?.files.map((f) => f.path)} />`.

- [ ] **Step 4: Run tests and typecheck**

Run: `cd web && npx vitest run && npx tsc -b`
Expected: PASS, no type errors. In particular `CatalogPage.test.tsx` storage-empty assertions still pass (preferences are written only on user change).

- [ ] **Step 5: Commit**

```bash
git add web/src
git commit -m "feat(player): participant and staff players offer wave modes and the original track"
```

---

### Task 15: Docs and final verification

**Files:**
- Modify: `docs/operations.md` (package file table around the "nine files" text near line 1091 and the participant player section)
- Modify: comments mentioning that source audio is never published: `grep -rn "never mapped\|never published\|source audio" worker internal web/src docs/operations.md`

- [ ] **Step 1: Update docs**

In `docs/operations.md`:
- Package files: list `audio/original.m4a` (the source audio, AAC, for packages rendered since 2026-12-19, when the source has audio) and `visualizer/waves.json` (visualizer packages with `show_wave`), both optional; older packages have only the nine files, keep their burned-in wave and show neither control.
- Participant player: wave modes (Обычная / Бледная / Выкл) and the Минусовка / Оригинал switch; these choices plus caption size and high contrast are stored in the browser's `localStorage` (`karaoke.player.wave`, `karaoke.player.track`, `karaoke.player.caption-size`, `karaoke.player.contrast`), never on the server; to give an old song these features, re-render and republish it.
- State plainly that the original track is now published and downloadable by every participant who can open the song (it is signed like the video).

- [ ] **Step 2: Full verification**

Run:
```bash
cd worker && python -m pytest -q
cd .. && go vet ./... && go test ./... -count=1
cd web && npx tsc -b && npx vitest run && npx playwright test
```
Expected: all PASS. Pre-existing WebKit e2e failures listed in work-state (`editor-to-player.spec.ts` 403 scenario, `real-player.spec.ts` race) are known and unrelated — report them as such if they appear, do not "fix" them here.

- [ ] **Step 3: Commit**

```bash
git add docs worker internal web
git commit -m "docs: original track and browser-drawn wave in packages and the player"
```

---

## Self-review notes

- Spec §1 (package) → Tasks 1–7; §2 (audio switching) → Tasks 11, 13; §3 (wave) → Tasks 2, 10, 12, 13; §4 (controls, persistence) → Tasks 9, 13; old packages → controls hidden (Tasks 13, 14); §5 tests → each task; docs → Task 15.
- Names used across tasks: `OPTIONAL_PACKAGE_FILES` / `package_file_entries` (Py), `OptionalPackageFiles` / `OriginalAudioPath` / `WavesPath` (Go), `ParticipantMedia.Original|Waves`, `PlayerDescriptor.original|waves`, `ORIGINAL_PATH` / `WAVES_PATH` / `getPackageWaves`, `readWavePreference` / `writeWavePreference` / `readTrackPreference` / `writeTrackPreference` / `WAVE_MODES`, `parseWaves` / `frameSamples` / `waveBand`, `driftStep` / `applyTrack` / `attachTrackSync`, `WaveCanvas`.
- Caption size and high contrast persistence (added by the user during planning) → Tasks 9, 13.
