# MR-MT3 Score Transcription Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Добавить воспроизводимый CPU-only MR-MT3 candidate с multi-instrument score, локальным A/B против Basic Pitch и включением по умолчанию только после измеримых quality gates.

**Architecture:** Полный `working.wav` проходит через bounded Python subprocess с pinned `mt3-infer`; program-preserving decoder сохраняет GM program до записи raw MIDI. `model_draft` преобразует raw MIDI в существующий canonical score, а Basic Pitch продолжает создавать muted Vocal reference. Один локальный evaluation runner использует те же adapters для синтетических fixtures и пользовательских песен без PostgreSQL, публикации и внешних inference API.

**Tech Stack:** Python 3.11, pinned `mt3-infer`/PyTorch CPU, mido, pretty_midi, librosa, Demucs, Basic Pitch, FluidSynth, pytest, Go 1.26, PostgreSQL job parameters, Docker Compose.

**Спецификация:** `docs/superpowers/specs/2026-11-27-mr-mt3-score-transcription-design.md`.

Во всех commit steps сообщение заканчивается отдельным аргументом `-m "Co-Authored-By: Claude Code <noreply@anthropic.com>"`.

**Обязательный gate:** задачи 3–14 нельзя начинать, если задача 2 не доказала на Linux CPU загрузку именно `mt3.pth`, program-preserving decode, читаемый raw MIDI и совместимость одного locked Python 3.11 environment с Basic Pitch. При провале остановить execution, сохранить фактический результат в ignored `.data/score-evaluation/` и пересмотреть spec/plan; не подменять модель и не включать автоматический fallback.

## Карта файлов

- `worker/karaoke_worker/score/evaluation_fixtures.py` — известные партитуры и FluidSynth-синтез входных миксов.
- `worker/karaoke_worker/score/evaluation.py` — note matching, family metrics, aggregation и automatic part of default gate.
- `worker/karaoke_worker/score/model_midi.py` — чистые функции program-preserving decode и deterministic raw MIDI.
- `worker/karaoke_worker/adapters/mr_mt3_inference.py` — subprocess entry point; единственный модуль, импортирующий внутренний API `mt3-infer`.
- `worker/karaoke_worker/adapters/mr_mt3.py` — pinned checkpoint cache, bounded subprocess, provenance и structured errors.
- `worker/karaoke_worker/score/model_draft.py` — raw MIDI → canonical multi-instrument score, Vocal reference и warnings.
- `worker/karaoke_worker/pipeline.py` — выбор transcriber, stage reuse, raw artifact и resource output.
- `internal/config`, `internal/productions`, `cmd/api/main.go` — фиксация выбора в parameters новых jobs.
- `scripts/evaluate_score_models.py` — локальный baseline/candidate runner и JSON/Markdown reports.
- `deploy/worker.Dockerfile`, `deploy/docker-compose.yml`, `docs/operations.md`, `docs/model-licenses.md` — воспроизводимый запуск и эксплуатация.

Инварианты: `contracts/` и package format не меняются; checkpoint и media не коммитятся; `.data/` остаётся ignored; default до прохождения всех gates — `basic_pitch`.

### Task 1: Синтетические ground-truth fixtures

**Files:**

- Create: `worker/karaoke_worker/score/evaluation_fixtures.py`
- Test: `worker/tests/test_evaluation_fixtures.py`

- [ ] **Step 1: Написать failing tests для эталонного содержимого и deterministic export**

```python
import json

import pytest

from karaoke_worker.domain import validate_score
from karaoke_worker.score import evaluation_fixtures as fixtures
from karaoke_worker.score.midi import midi_bytes_to_score


@pytest.mark.parametrize("name", fixtures.FIXTURE_NAMES)
def test_fixture_has_known_instruments_and_valid_notes(name):
    score = fixtures.fixture_score(name)
    validate_score(score)
    assert score["duration_ms"] == 8000
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    families = {fixtures.family_name(t) for t in score["tracks"]}
    assert {"Bass", "Drums", "Guitar", "Keyboard"} <= families
    assert sum(len(t["notes"]) for t in score["tracks"]) >= 20
    assert any(t["kind"] == "drums" and {n["pitch"] for n in t["notes"]} >= {36, 38, 42}
               for t in score["tracks"])


def test_overlapping_ranges_include_other_and_repeated_attacks():
    score = fixtures.fixture_score("overlapping_ranges")
    assert "Other" in {fixtures.family_name(t) for t in score["tracks"]}
    bass = next(t for t in score["tracks"] if t["program"] == 33)
    assert len([n for n in bass["notes"] if n["pitch"] == 40 and n["start_ms"] < 1500]) >= 2


def test_fixture_midi_round_trip_is_deterministic(tmp_path):
    first = fixtures.write_fixture("pop_backbeat", tmp_path / "one")
    second = fixtures.write_fixture("pop_backbeat", tmp_path / "two")
    assert first.reference_midi.read_bytes() == second.reference_midi.read_bytes()
    assert json.loads(first.reference_score.read_text())["tracks"]
    back = midi_bytes_to_score(first.reference_midi.read_bytes(), duration_ms=8000)
    assert sum(len(t["notes"]) for t in back["tracks"]) == sum(
        len(t["notes"]) for t in fixtures.fixture_score("pop_backbeat")["tracks"])
```

- [ ] **Step 2: Запустить tests и подтвердить причину FAIL**

Run: `uv run --locked --directory worker pytest tests/test_evaluation_fixtures.py -q`
Expected: FAIL с `ModuleNotFoundError: karaoke_worker.score.evaluation_fixtures`.

- [ ] **Step 3: Реализовать две явные партитуры и запись MIDI**

```python
"""Project-generated multi-instrument scores for local transcription evaluation."""
from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path

from . import builder
from .midi import score_to_midi_bytes

FIXTURE_NAMES = ("pop_backbeat", "overlapping_ranges")


def family_name(track):
    if track["channel"] == 9:
        return "Drums"
    program = track["program"]
    if 32 <= program <= 39:
        return "Bass"
    if 24 <= program <= 31:
        return "Guitar"
    if 0 <= program <= 7:
        return "Keyboard"
    return "Other"


def _notes(track, values):
    return [{"id": builder.note_id(track, str(i), i), "pitch": p, "start_ms": start,
             "duration_ms": duration, "velocity": velocity}
            for i, (p, start, duration, velocity) in enumerate(values)]


def _track(fixture, name, channel, program, values):
    kind = "drums" if channel == 9 else "pitched"
    return {"id": builder.track_id(fixture, name), "name": name, "kind": kind, "channel": channel,
            "program": program, "volume": 100, "pan": 64, "muted": False,
            "notes": _notes(f"{fixture}:{name}", values)}


def fixture_score(name):
    if name not in FIXTURE_NAMES:
        raise ValueError(f"unknown evaluation fixture: {name}")
    bass = [(40, 0, 400, 100), (40, 500, 400, 96), (43, 875, 250, 92),
            (40, 1250, 250, 100), (45, 1500, 500, 94), (40, 2000, 400, 100),
            (43, 2500, 400, 96), (40, 3000, 900, 100), (40, 4000, 400, 100),
            (40, 4500, 400, 96), (45, 5000, 900, 94), (40, 6000, 1800, 100)]
    drums = [(36, 0, 80, 120), (42, 250, 60, 70), (38, 500, 100, 110),
             (42, 750, 60, 72), (36, 1000, 80, 120), (38, 1500, 100, 110),
             (36, 2000, 80, 120), (42, 2250, 60, 70), (38, 2500, 100, 110),
             (42, 2750, 60, 72), (36, 3000, 80, 120), (38, 3500, 100, 110)]
    drums += [(p, start + 4000, duration, velocity) for p, start, duration, velocity in drums]
    guitar = [(52, 0, 900, 72), (56, 0, 900, 70), (59, 0, 900, 68),
              (55, 1000, 375, 74), (59, 1000, 375, 70), (62, 1000, 375, 68),
              (52, 1500, 400, 72), (56, 1500, 400, 70), (59, 1500, 400, 68),
              (52, 2000, 900, 72), (56, 2000, 900, 70), (59, 2000, 900, 68),
              (52, 3000, 375, 72), (56, 3000, 375, 70), (59, 3000, 375, 68)]
    keys = [(60, 1000, 900, 64), (64, 1000, 900, 62), (67, 1000, 900, 60),
            (60, 2000, 250, 64), (64, 2000, 250, 62), (67, 2000, 250, 60),
            (60, 2375, 250, 64), (64, 2375, 250, 62), (67, 2375, 250, 60),
            (60, 2750, 250, 64), (64, 2750, 250, 62), (67, 2750, 250, 60)]
    tracks = [_track(name, "Bass", 0, 33, bass), _track(name, "Guitar", 1, 25, guitar),
              _track(name, "Keyboard", 2, 0, keys), _track(name, "Drums", 9, 0, drums)]
    if name == "overlapping_ranges":
        tracks.append(_track(name, "Strings", 3, 48,
                             [(40, 0, 1900, 45), (47, 0, 1900, 45), (52, 2000, 1900, 45),
                              (40, 4000, 1900, 45), (47, 4000, 1900, 45), (52, 6000, 1900, 45)]))
    score = {"schema_version": 1, "duration_ms": 8000, "ppq": 480,
             "tempos": [{"time_ms": 0, "bpm": 120.0}], "tracks": tracks}
    from karaoke_worker.domain import validate_score
    validate_score(score)
    return score


@dataclass(frozen=True)
class WrittenFixture:
    reference_score: Path
    reference_midi: Path


def write_fixture(name, directory):
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    score = fixture_score(name)
    score_path = directory / "reference.score.json"
    midi_path = directory / "reference.mid"
    from karaoke_worker.contracts import contract_json_dumps
    score_path.write_bytes(contract_json_dumps(score).encode("utf-8"))
    midi_path.write_bytes(score_to_midi_bytes(score))
    return WrittenFixture(score_path, midi_path)
```

- [ ] **Step 4: Добавить real FluidSynth smoke и запустить fast tests**

Добавить в test file:

```python
@pytest.mark.slow
def test_fluidsynth_renders_reference_mix(tmp_path):
    import os
    import soundfile as sf
    soundfont = os.environ.get("KARAOKE_EVAL_SOUNDFONT")
    if not soundfont:
        pytest.skip("KARAOKE_EVAL_SOUNDFONT is not set")
    written = fixtures.write_fixture("pop_backbeat", tmp_path)
    wav = fixtures.render_mix(written.reference_midi, soundfont, tmp_path / "working.wav")
    samples, rate = sf.read(wav)
    assert rate == 44100 and len(samples) > 44100 * 7
    assert max(abs(samples)) > 0.01
```

Добавить в implementation:

```python
def render_mix(reference_midi, soundfont, output):
    from karaoke_worker.adapters import fluidsynth
    return fluidsynth.render(Path(reference_midi), Path(soundfont), Path(output),
                             timeout=1800.0, cancel_event=None)
```

Run: `uv run --locked --directory worker pytest tests/test_evaluation_fixtures.py -m 'not slow' -q`
Expected: все tests PASS.

- [ ] **Step 5: Запустить real smoke и commit**

Run with `KARAOKE_EVAL_SOUNDFONT` already exported: `uv run --locked --directory worker pytest tests/test_evaluation_fixtures.py -q`
Expected: fast и slow tests PASS, WAV содержит 8 секунд ненулевого звука.

```bash
git add worker/karaoke_worker/score/evaluation_fixtures.py worker/tests/test_evaluation_fixtures.py
git commit -m "test: add synthetic score evaluation fixtures"
```

### Task 2: Compatibility, checkpoint и license gate

**Files:**

- Modify: `worker/pyproject.toml:13-43`
- Modify: `worker/uv.lock`
- Create: `worker/karaoke_worker/adapters/mr_mt3.py`
- Modify: `docs/model-licenses.md:12-23`
- Create locally, never commit: `.data/score-evaluation/spike/`

- [ ] **Step 1: Зафиксировать проверяемые upstream identities в test**

Создать `worker/tests/test_mr_mt3_contract.py`:

```python
from karaoke_worker.adapters import mr_mt3


def test_candidate_identity_is_fully_pinned():
    p = mr_mt3.provenance()
    assert p["model_id"] == "mr_mt3"
    assert p["mt3_infer_commit"] == "2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"
    assert p["mr_mt3_commit"] == "826ea84a933f93cd707d11e91af711f1d19c8d79"
    assert p["checkpoint_revision"] == "7bd24c3e1dc26468a6a9354c0a4f174405c9bad8"
    assert p["checkpoint_sha256"] == "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
    assert p["device"] == "cpu"
```

Run: `uv run --locked --directory worker pytest tests/test_mr_mt3_contract.py -q`
Expected: FAIL, потому что adapter ещё не существует.

- [ ] **Step 2: Выполнить Linux CPU spike на fixture из Task 1**

Создать отдельный `.data/score-evaluation/spike/env`, не используя project `.venv`. Установить `mt3-infer` по full commit, CPU torch/torchaudio/torchvision из `https://download.pytorch.org/whl/cpu`, затем запустить следующий script из отдельной `.data/score-evaluation/spike-scripts/check.py`:

```python
from pathlib import Path
import hashlib
import librosa
import mido
from mt3_infer.adapters.mr_mt3 import MRMT3Adapter
from mt3_infer.adapters import vocab_utils

root = Path(".data/score-evaluation/spike")
checkpoint = root / "mt3.pth"
assert hashlib.sha256(checkpoint.read_bytes()).hexdigest() == "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
audio, sr = librosa.load(root / "working.wav", sr=16000, mono=True)
model = MRMT3Adapter()
model.load_model(str(checkpoint), device="cpu")
features = model.preprocess(audio, sr=16000)
outputs = model.forward(features)
predictions = []
for tokens, frame_times in zip(outputs["tokens"], outputs["frame_times"]):
    valid = tokens[tokens >= 0]
    if len(valid):
        predictions.append({"est_tokens": valid, "start_time": float(frame_times[0])})
sequence, invalid, dropped = vocab_utils.decode_and_combine_predictions(predictions, model.codec)
assert sequence.notes
assert any(n.program != 0 for n in sequence.notes), "program identities were not decoded"
assert any(n.is_drum for n in sequence.notes), "drum identities were not decoded"
mid = mido.MidiFile()
track = mido.MidiTrack()
mid.tracks.append(track)
for note in sequence.notes:
    track.append(mido.Message("note_on", channel=9 if note.is_drum else 0,
                              note=note.pitch, velocity=max(1, note.velocity), time=0))
mid.save(root / "spike.mid")
assert mido.MidiFile(root / "spike.mid").tracks
print({"notes": len(sequence.notes), "programs": sorted({n.program for n in sequence.notes}),
       "drums": sum(n.is_drum for n in sequence.notes), "invalid": invalid, "dropped": dropped})
```

Перед запуском скачать только `https://huggingface.co/gudgud1014/MR-MT3/resolve/7bd24c3e1dc26468a6a9354c0a4f174405c9bad8/mt3.pth` в новый checkpoint directory и независимо вычислить SHA-256. Синтезировать `working.wav` из Task 1. Expected: checkpoint hash совпадает, model load/inference завершаются на CPU, decoder возвращает ноты с program и drum identity. Отсутствие notes на чистом fixture является failed gate, а не поводом ослабить test.

- [ ] **Step 3: Добавить candidate в общий media lock и minimal provenance API**

В `media` добавить Linux-only `"mt3-infer @ git+https://github.com/openmirlab/mt3-infer.git@2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"`. В результате реального compatibility spike 2026-11-27 подтверждено: свободно разрешённый `transformers 5.24.1` падает в `MRMT3Adapter.forward` (`T5Stack.get_extended_attention_mask` отсутствует), а upstream-tested набор успешно декодирует 79 нот с programs `[0, 24, 33]` и 40 drums. Поэтому в `media` обязательно зафиксировать `"transformers==5.13.1; sys_platform == 'linux'"`, `"tokenizers==0.22.2; sys_platform == 'linux'"` и `"huggingface-hub==1.23.0; sys_platform == 'linux'"`. Не обновлять эти constraints без повторного real CPU gate. Переместить существующий `pretty-midi>=0.2,<1` из `media` в base `dependencies`, потому что pure mapper и его fast tests используют GM names без media extra. В `[tool.uv.sources]` добавить:

```toml
torchaudio = [{ index = "pytorch-cpu", marker = "sys_platform == 'linux'" }]
torchvision = [{ index = "pytorch-cpu", marker = "sys_platform == 'linux'" }]
```

Создать `worker/karaoke_worker/adapters/mr_mt3.py` с полными pinned constants и функцией:

```python
from importlib import metadata

MODEL_ID = "mr_mt3"
MT3_INFER_COMMIT = "2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"
MR_MT3_COMMIT = "826ea84a933f93cd707d11e91af711f1d19c8d79"
CHECKPOINT_REVISION = "7bd24c3e1dc26468a6a9354c0a4f174405c9bad8"
CHECKPOINT_SHA256 = "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"


def provenance():
    try:
        version = metadata.version("mt3-infer")
    except metadata.PackageNotFoundError:
        version = None
    return {"model_id": MODEL_ID, "mt3_infer_commit": MT3_INFER_COMMIT,
            "mr_mt3_commit": MR_MT3_COMMIT, "checkpoint_revision": CHECKPOINT_REVISION,
            "checkpoint_sha256": CHECKPOINT_SHA256, "mt3_infer": version, "device": "cpu"}
```

Run: `uv lock --project worker && uv sync --locked --project worker --extra media --extra dev && uv run --locked --directory worker pytest tests/test_mr_mt3_contract.py -q`
Expected: resolver сохраняет Python 3.11, NumPy `<2`, Basic Pitch и CPU-only torch stack; contract test PASS. В одном заново созданном из этого lock Linux environment (без composed `sys.path` или монтирования второго site-packages) `python -c "import basic_pitch.inference; from mt3_infer.adapters.mr_mt3 import MRMT3Adapter"` завершается с exit 0, а unchanged CPU gate повторно проходит все assertions. Любой dependency conflict требует остановки gate и пересмотра плана на separate locked venv.

- [ ] **Step 4: Записать фактические лицензии и provenance**

Добавить в `docs/model-licenses.md` отдельные строки: `mt3-infer` commit `2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4`, MIT, copyright 2025 MT3-Infer Contributors; MR-MT3 commit `826ea84a933f93cd707d11e91af711f1d19c8d79`, MIT, с Apache-2.0 notices в extracted `contrib`/vocabulary code; checkpoint `gudgud1014/MR-MT3/mt3.pth`, revision `7bd24c3e1dc26468a6a9354c0a4f174405c9bad8`, SHA-256 из test, model card `license: mit`. Явно записать, что MIT model-card label является единственным найденным weights grant, что `mt3-infer` registry называет этот base checkpoint `mr_mt3`, а memory-retaining `exp_segmem` checkpoints не используются.

- [ ] **Step 5: Commit результаты успешного gate**

```bash
git add worker/pyproject.toml worker/uv.lock worker/karaoke_worker/adapters/mr_mt3.py worker/tests/test_mr_mt3_contract.py docs/model-licenses.md
git commit -m "build: pin MR-MT3 CPU inference dependencies"
```

Test PASS подтверждает только pinned identity; real CPU smoke остаётся обязательным gate.

### Task 3: Program-preserving decode и raw MIDI

**Files:**

- Create: `worker/karaoke_worker/score/model_midi.py`
- Create: `worker/karaoke_worker/adapters/mr_mt3_inference.py`
- Test: `worker/tests/test_model_midi.py`

- [ ] **Step 1: Написать failing tests для decode и instrument identity**

```python
from types import SimpleNamespace
import mido
import numpy as np
import pytest

from karaoke_worker.score import model_midi


def test_decode_keeps_programs_and_drum_flags():
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=40, start_time=0.0, end_time=0.4,
                                                     velocity=100, program=33, is_drum=False)])
    captured = {}
    def decode(predictions, codec):
        captured["predictions"] = predictions
        assert len(predictions) == 1 and predictions[0]["start_time"] == 0.25
        assert np.array_equal(predictions[0]["est_tokens"], np.array([1, 2]))
        assert codec == "codec"
        return sequence, 2, 3
    outputs = {"tokens": np.array([[1, 2, -1]]), "frame_times": np.array([[0.25, 0.35]])}
    decoded, invalid, dropped = model_midi.decode_note_sequence(outputs, "codec", decode)
    assert decoded is sequence and (invalid, dropped) == (2, 3)


def test_raw_midi_has_separate_program_tracks_and_real_durations():
    sequence = SimpleNamespace(notes=[
        SimpleNamespace(pitch=60, start_time=0.0, end_time=0.5, velocity=80, program=0, is_drum=False),
        SimpleNamespace(pitch=40, start_time=0.25, end_time=0.75, velocity=90, program=33, is_drum=False),
        SimpleNamespace(pitch=38, start_time=0.5, end_time=0.51, velocity=110, program=0, is_drum=True),
    ])
    raw = model_midi.note_sequence_to_midi_bytes(sequence)
    mid = mido.MidiFile(file=__import__("io").BytesIO(raw))
    pitched = []
    drums = []
    for track in mid.tracks:
        absolute = 0
        programs = {m.program for m in track if m.type == "program_change"}
        channels = {m.channel for m in track if hasattr(m, "channel")}
        onsets = []
        for message in track:
            absolute += message.time
            if message.type == "note_on" and message.velocity:
                onsets.append((absolute, message.note))
        if channels == {9}:
            drums.extend(onsets)
        elif onsets:
            pitched.append((programs, onsets))
    assert len(pitched) == 2 and {next(iter(p)) for p, _ in pitched} == {0, 33}
    assert drums == [(220, 38)]  # 0.5 s * 220 PPQ at 120 BPM
    assert mid.ticks_per_beat == 220


def test_invalid_notes_are_counted_not_written():
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=200, start_time=0.0, end_time=1.0,
                                                     velocity=80, program=0, is_drum=False)])
    with pytest.raises(ValueError, match="invalid decoded note"):
        model_midi.note_sequence_to_midi_bytes(sequence)
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_model_midi.py -q`
Expected: FAIL с missing `model_midi`.

- [ ] **Step 3: Реализовать чистый decoder helper и MIDI emitter**

```python
"""Application-owned boundary between mt3-infer internals and raw MIDI."""
from __future__ import annotations

import io
import math
from collections import defaultdict

import mido

PPQ = 220
TEMPO = 500000
AUDIBLE_CHANNELS = tuple(list(range(9)) + list(range(10, 16)))


def decode_note_sequence(outputs, codec, decode_fn):
    predictions = []
    for tokens, frame_times in zip(outputs["tokens"], outputs["frame_times"]):
        valid = tokens[tokens >= 0]
        if len(valid):
            predictions.append({"est_tokens": valid, "start_time": float(frame_times[0])})
    return decode_fn(predictions, codec)


def _events_to_track(events, end_tick):
    track = mido.MidiTrack()
    now = 0
    for tick, priority, pitch, message in sorted(events, key=lambda event: event[:3]):
        track.append(message.copy(time=tick - now))
        now = tick
    track.append(mido.MetaMessage("end_of_track", time=max(0, end_tick - now)))
    return track


def note_sequence_to_midi_bytes(sequence):
    groups = defaultdict(list)
    for note in sequence.notes:
        values = (note.pitch, note.start_time, note.end_time, note.velocity, note.program)
        if (not isinstance(note.pitch, int) or isinstance(note.pitch, bool) or not 0 <= note.pitch <= 127
                or not all(math.isfinite(float(v)) for v in values[1:4])
                or note.start_time < 0 or note.end_time < note.start_time
                or not isinstance(note.program, int) or isinstance(note.program, bool) or not 0 <= note.program <= 127):
            raise ValueError("invalid decoded note")
        groups[(bool(note.is_drum), note.program)].append(note)
    mid = mido.MidiFile(type=1, ticks_per_beat=PPQ)
    header = mido.MidiTrack()
    header.append(mido.MetaMessage("set_tempo", tempo=TEMPO, time=0))
    header.append(mido.MetaMessage("end_of_track", time=0))
    mid.tracks.append(header)
    pitched_index = 0
    for is_drum, program in sorted(groups, key=lambda item: (item[0], item[1])):
        channel = 9 if is_drum else AUDIBLE_CHANNELS[pitched_index % len(AUDIBLE_CHANNELS)]
        pitched_index += not is_drum
        name = "Drums" if is_drum else f"GM {program}"
        events = [(0, -2, 0, mido.MetaMessage("track_name", name=name)),
                  (0, -1, 0, mido.Message("program_change", channel=channel, program=program))]
        end_tick = 0
        for note in groups[(is_drum, program)]:
            start = round(note.start_time * 2 * PPQ)
            end = max(start + 1, round(note.end_time * 2 * PPQ))
            velocity = min(127, max(1, int(note.velocity)))
            events.append((start, 1, note.pitch, mido.Message("note_on", channel=channel,
                                                               note=note.pitch, velocity=velocity)))
            events.append((end, 0, note.pitch, mido.Message("note_off", channel=channel,
                                                             note=note.pitch, velocity=0)))
            end_tick = max(end_tick, end)
        mid.tracks.append(_events_to_track(events, end_tick))
    output = io.BytesIO()
    mid.save(file=output)
    return output.getvalue()
```

- [ ] **Step 4: Реализовать subprocess entry point с atomic output и RSS**

```python
"""Isolated real-model process; never import this module from fast unit tests."""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("audio", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("checkpoint", type=Path)
    parser.add_argument("metadata", type=Path)
    args = parser.parse_args(argv)
    import librosa
    import mido
    from mt3_infer.adapters import vocab_utils
    from mt3_infer.adapters.mr_mt3 import MRMT3Adapter
    from karaoke_worker.score import model_midi

    class ProgramPreservingMRMT3(MRMT3Adapter):
        def decode(self, outputs):
            sequence, invalid, dropped = model_midi.decode_note_sequence(
                outputs, self.codec, vocab_utils.decode_and_combine_predictions)
            self.decode_stats = (invalid, dropped)
            import io
            return mido.MidiFile(file=io.BytesIO(model_midi.note_sequence_to_midi_bytes(sequence)))

    audio, sr = librosa.load(args.audio, sr=16000, mono=True)
    model = ProgramPreservingMRMT3()
    model.load_model(str(args.checkpoint), device="cpu")
    midi = model.transcribe(audio, sr=16000)
    partial = args.output.with_suffix(".partial.mid")
    midi.save(partial)
    mido.MidiFile(partial)
    os.replace(partial, args.output)
    invalid, dropped = getattr(model, "decode_stats", (0, 0))
    try:
        import resource
        peak = max(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,
                   resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss) * 1024
    except (ImportError, AttributeError):
        peak = None
    args.metadata.write_text(json.dumps({"invalid_events": invalid, "dropped_events": dropped,
                                         "peak_rss_bytes": peak}, allow_nan=False), encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
```

Run: `uv run --locked --directory worker pytest tests/test_model_midi.py -q`
Expected: все tests PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/score/model_midi.py worker/karaoke_worker/adapters/mr_mt3_inference.py worker/tests/test_model_midi.py
git commit -m "feat: preserve MR-MT3 programs in raw MIDI"
```

### Task 4: Content-derived checkpoint cache и integrity errors

**Files:**

- Modify: `worker/karaoke_worker/adapters/mr_mt3.py`
- Test: `worker/tests/test_mr_mt3.py`

- [ ] **Step 1: Написать failing cache tests**

```python
import hashlib
import threading
from pathlib import Path

import httpx
import pytest

from karaoke_worker.adapters import mr_mt3
from karaoke_worker.adapters.base import StageError


def test_existing_checkpoint_is_rehashed_and_reused(tmp_path):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"weights")
    monkeypatch_hash = hashlib.sha256(b"weights").hexdigest()
    original = mr_mt3.CHECKPOINT_SHA256
    mr_mt3.CHECKPOINT_SHA256 = monkeypatch_hash
    try:
        assert mr_mt3.ensure_checkpoint(tmp_path) == path
    finally:
        mr_mt3.CHECKPOINT_SHA256 = original


def test_corrupt_cache_is_deleted_and_never_used(tmp_path):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"corrupt")
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_integrity", False)
    assert not path.exists()


def test_download_is_atomic_and_hash_checked(tmp_path, monkeypatch):
    payload = b"verified-weights"
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(payload).hexdigest())
    def stream(*args, **kwargs):
        class Response:
            def raise_for_status(self):
                return None
            def iter_bytes(self):
                yield payload[:4]
                yield payload[4:]
        class Stream:
            def __enter__(self):
                return Response()
            def __exit__(self, *args):
                return False
        return Stream()
    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    path = mr_mt3.ensure_checkpoint(tmp_path)
    assert path.read_bytes() == payload
    assert list(path.parent.glob("*.tmp")) == []


def test_network_failure_is_retryable_and_leaves_no_partial_file(tmp_path, monkeypatch):
    def stream(*args, **kwargs):
        raise httpx.ConnectError("offline")
    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_download_failed", True)
    assert not mr_mt3.checkpoint_path(tmp_path).exists()


def test_download_honours_cancellation(tmp_path, monkeypatch):
    cancelled = threading.Event()
    cancelled.set()
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_mr_mt3.py -q`
Expected: FAIL на отсутствующих `ensure_checkpoint`/`checkpoint_path`.

- [ ] **Step 3: Реализовать fixed source, hash verification и cleanup**

Заменить minimal adapter из Task 2 следующей полной реализацией; не принимать URL, revision или hash из job parameters:

```python
"""Pinned MR-MT3 checkpoint cache and bounded CPU inference."""
from __future__ import annotations

import hashlib
import json
import os
import sys
import threading
import time
from dataclasses import dataclass
from importlib import metadata as package_metadata
from pathlib import Path
from typing import Any

import httpx

from .base import StageError, run_bounded

MODEL_ID = "mr_mt3"
MT3_INFER_COMMIT = "2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"
MR_MT3_COMMIT = "826ea84a933f93cd707d11e91af711f1d19c8d79"
CHECKPOINT_REVISION = "7bd24c3e1dc26468a6a9354c0a4f174405c9bad8"
CHECKPOINT_SHA256 = "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
CHECKPOINT_URL = ("https://huggingface.co/gudgud1014/MR-MT3/resolve/"
                  f"{CHECKPOINT_REVISION}/mt3.pth")
MODEL_DRAFT_VERSION = 1


def version():
    try:
        return package_metadata.version("mt3-infer")
    except package_metadata.PackageNotFoundError:
        return None


def provenance():
    return {"model_id": MODEL_ID, "mt3_infer_commit": MT3_INFER_COMMIT,
            "mr_mt3_commit": MR_MT3_COMMIT, "checkpoint_revision": CHECKPOINT_REVISION,
            "checkpoint_sha256": CHECKPOINT_SHA256, "mt3_infer": version(), "device": "cpu",
            "num_beams": 1, "max_length": 1024, "model_draft": MODEL_DRAFT_VERSION}


def checkpoint_path(cache_dir):
    return Path(cache_dir) / CHECKPOINT_SHA256 / "mt3.pth"


def _sha256(path):
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def ensure_checkpoint(cache_dir, *, timeout=300.0, cancel_event=None):
    path = checkpoint_path(cache_dir)
    if path.exists() or path.is_symlink():
        try:
            valid = path.is_file() and not path.is_symlink() and _sha256(path) == CHECKPOINT_SHA256
        except OSError:
            valid = False
        if valid:
            return path
        try:
            path.unlink()
        except OSError:
            pass
        raise StageError("model_integrity", "The cached MR-MT3 checkpoint failed SHA-256 verification", False)
    if cancel_event is not None and cancel_event.is_set():
        raise StageError("process_cancelled", "MR-MT3 checkpoint download was cancelled", True)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
    except OSError:
        raise StageError("model_unavailable", "The MR-MT3 model cache is not writable", False) from None
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    partial.unlink(missing_ok=True)
    deadline = time.monotonic() + timeout
    try:
        with httpx.stream("GET", CHECKPOINT_URL, follow_redirects=True, timeout=30.0) as response:
            response.raise_for_status()
            with partial.open("xb") as handle:
                for chunk in response.iter_bytes(1 << 20):
                    if cancel_event is not None and cancel_event.is_set():
                        raise StageError("process_cancelled", "MR-MT3 checkpoint download was cancelled", True)
                    if time.monotonic() >= deadline:
                        raise StageError("process_timeout", "MR-MT3 checkpoint download exceeded its time limit", True)
                    handle.write(chunk)
        if _sha256(partial) != CHECKPOINT_SHA256:
            raise StageError("model_integrity", "The downloaded MR-MT3 checkpoint failed SHA-256 verification", False)
        os.replace(partial, path)
        return path
    except StageError:
        partial.unlink(missing_ok=True)
        raise
    except (httpx.HTTPError, OSError):
        partial.unlink(missing_ok=True)
        raise StageError("model_download_failed", "The pinned MR-MT3 checkpoint could not be downloaded", True) from None
```

- [ ] **Step 4: Запустить cache и pinned contract tests**

Run: `uv run --locked --directory worker pytest tests/test_mr_mt3.py tests/test_mr_mt3_contract.py -q`
Expected: все tests PASS; network tests используют mock и не скачивают веса.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/adapters/mr_mt3.py worker/tests/test_mr_mt3.py worker/tests/test_mr_mt3_contract.py
git commit -m "feat: verify and cache the MR-MT3 checkpoint"
```

### Task 5: Bounded CPU adapter и model provenance

**Files:**

- Modify: `worker/karaoke_worker/adapters/mr_mt3.py`
- Modify: `deploy/worker.Dockerfile:20-56`
- Test: `worker/tests/test_mr_mt3.py`
- Create: `worker/tests/test_mr_mt3_real.py`

- [ ] **Step 1: Написать failing subprocess/output tests**

```python
import json
import subprocess


@pytest.fixture(autouse=True)
def candidate_installed(monkeypatch):
    monkeypatch.setattr(mr_mt3, "version", lambda: "0.1.0")


def test_inference_command_is_bounded_cpu_and_has_no_shell(tmp_path, monkeypatch):
    checkpoint = tmp_path / "cache" / mr_mt3.CHECKPOINT_SHA256 / "mt3.pth"
    checkpoint.parent.mkdir(parents=True)
    checkpoint.write_bytes(b"weights")
    monkeypatch.setattr(mr_mt3, "_sha256", lambda path: mr_mt3.CHECKPOINT_SHA256)
    calls = []
    def run(command, timeout, cancel_event, **kwargs):
        calls.append((command, timeout, cancel_event, kwargs))
        Path(command[4]).write_bytes(b"MThd")
        Path(command[6]).write_text(json.dumps({"invalid_events": 1, "dropped_events": 2,
                                                "peak_rss_bytes": 1234}))
        return subprocess.CompletedProcess(command, 0, b"", b"")
    monkeypatch.setattr(mr_mt3, "run_bounded", run)
    result = mr_mt3.transcribe(tmp_path / "working.wav", tmp_path / "out", tmp_path / "cache",
                               timeout=77, cancel_event=None)
    command, timeout, _, kwargs = calls[0]
    assert command[:3] == [mr_mt3.sys.executable, "-m", "karaoke_worker.adapters.mr_mt3_inference"]
    assert command[3:] == [str((tmp_path / "working.wav").resolve()), str((tmp_path / "out" / "mr_mt3.mid").resolve()),
                           str(checkpoint.resolve()), str((tmp_path / "out" / "inference.json").resolve())]
    assert timeout == 77 and kwargs["env"]["CUDA_VISIBLE_DEVICES"] == "-1"
    assert result.metadata["invalid_events"] == 1 and result.metadata["peak_rss_bytes"] == 1234
    assert result.metadata["checkpoint_sha256"] == mr_mt3.CHECKPOINT_SHA256


def test_missing_or_invalid_output_is_not_accepted(tmp_path, monkeypatch):
    monkeypatch.setattr(mr_mt3, "ensure_checkpoint", lambda *args, **kwargs: tmp_path / "weights")
    monkeypatch.setattr(mr_mt3, "run_bounded", lambda *args, **kwargs: None)
    with pytest.raises(StageError) as error:
        mr_mt3.transcribe(tmp_path / "working.wav", tmp_path / "out", tmp_path / "cache")
    assert error.value.code == "invalid_output"


def test_process_failure_does_not_fallback_to_basic_pitch(tmp_path, monkeypatch):
    monkeypatch.setattr(mr_mt3, "ensure_checkpoint", lambda *args, **kwargs: tmp_path / "weights")
    def fail(*args, **kwargs):
        raise StageError("transcription_failed", "MR-MT3 failed", False)
    monkeypatch.setattr(mr_mt3, "run_bounded", fail)
    with pytest.raises(StageError) as error:
        mr_mt3.transcribe(tmp_path / "working.wav", tmp_path / "out", tmp_path / "cache")
    assert error.value.code == "transcription_failed" and not error.value.retryable
```

Импортировать `subprocess` и `Path` в test file; `json`, `StageError` уже используются.

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_mr_mt3.py -q`
Expected: FAIL на отсутствующем `transcribe`.

- [ ] **Step 3: Реализовать adapter return type, validation и metadata**

```python
@dataclass(frozen=True)
class TranscriptionResult:
    midi: Path
    metadata: dict[str, Any]


def transcribe(working, out_dir, cache_dir, *, timeout=7200.0, download_timeout=300.0, cancel_event=None):
    working = Path(working).resolve()
    if version() is None:
        raise StageError("model_unavailable", "The pinned mt3-infer package is not installed", False)
    out_dir = Path(out_dir).resolve()
    if out_dir.exists() and any(out_dir.iterdir()):
        raise StageError("invalid_input", "MR-MT3 output directory must be empty", False)
    out_dir.mkdir(parents=True, exist_ok=True)
    checkpoint = ensure_checkpoint(cache_dir, timeout=download_timeout, cancel_event=cancel_event)
    output, metadata_path = out_dir / "mr_mt3.mid", out_dir / "inference.json"
    command = [sys.executable, "-m", "karaoke_worker.adapters.mr_mt3_inference", str(working),
               str(output), str(checkpoint.resolve()), str(metadata_path)]
    env = dict(os.environ, CUDA_VISIBLE_DEVICES="-1", TF_CPP_MIN_LOG_LEVEL="2")
    started = time.monotonic()
    run_bounded(command, timeout, cancel_event, env=env, failure_code="transcription_failed")
    if not output.is_file() or output.is_symlink() or output.stat().st_size == 0:
        raise StageError("invalid_output", "MR-MT3 did not produce a regular MIDI file", False)
    try:
        raw = json.loads(metadata_path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, ValueError):
        raise StageError("invalid_output", "MR-MT3 did not produce valid inference metadata", False) from None
    if (set(raw) != {"invalid_events", "dropped_events", "peak_rss_bytes"}
            or any(not isinstance(raw[k], int) or isinstance(raw[k], bool) or raw[k] < 0
                   for k in ("invalid_events", "dropped_events"))
            or (raw["peak_rss_bytes"] is not None and
                (not isinstance(raw["peak_rss_bytes"], int) or raw["peak_rss_bytes"] < 0))):
        raise StageError("invalid_output", "MR-MT3 inference metadata has invalid counters", False)
    metadata = {**provenance(), **raw, "elapsed_ms": round((time.monotonic() - started) * 1000)}
    return TranscriptionResult(output, metadata)
```

- [ ] **Step 4: Добавить Linux real smoke и Docker import assertion**

`worker/tests/test_mr_mt3_real.py`:

```python
import os
import sys
from pathlib import Path

import mido
import pytest

from karaoke_worker.adapters import mr_mt3
from karaoke_worker.score import evaluation_fixtures

pytestmark = pytest.mark.slow


@pytest.mark.skipif(sys.platform != "linux", reason="MR-MT3 media dependencies are pinned for the Linux worker")
def test_real_mr_mt3_cpu_preserves_programs_and_drums(tmp_path):
    soundfont = os.environ.get("KARAOKE_EVAL_SOUNDFONT")
    cache = os.environ.get("KARAOKE_EVAL_MODEL_CACHE")
    if not soundfont or not cache:
        pytest.skip("KARAOKE_EVAL_SOUNDFONT and KARAOKE_EVAL_MODEL_CACHE are required")
    fixture = evaluation_fixtures.write_fixture("overlapping_ranges", tmp_path / "fixture")
    wav = evaluation_fixtures.render_mix(fixture.reference_midi, soundfont, tmp_path / "working.wav")
    result = mr_mt3.transcribe(wav, tmp_path / "out", Path(cache), timeout=7200)
    mid = mido.MidiFile(result.midi)
    programs = {m.program for track in mid.tracks for m in track if m.type == "program_change"}
    channels = {m.channel for track in mid.tracks for m in track if m.type == "note_on"}
    assert 0 in programs and 33 in programs and 9 in channels
    assert result.metadata["device"] == "cpu" and result.metadata["elapsed_ms"] > 0
    assert result.metadata["checkpoint_sha256"] == mr_mt3.CHECKPOINT_SHA256
```

В Docker build assertion добавить `import karaoke_worker.adapters.mr_mt3_inference` и `from mt3_infer.adapters.mr_mt3 import MRMT3Adapter`; сохранить существующий `torch.__version__.endswith('+cpu')`. Добавить `mkdir -p /models/mr-mt3` в существующий cache setup.

Run fast: `uv run --locked --directory worker pytest tests/test_mr_mt3.py tests/test_mr_mt3_contract.py -q`
Expected: все tests PASS.

- [ ] **Step 5: Запустить real smoke и commit**

Run on Linux with `KARAOKE_EVAL_SOUNDFONT` and `KARAOKE_EVAL_MODEL_CACHE` already exported: `uv run --locked --directory worker pytest tests/test_mr_mt3_real.py -m slow -q -s`
Expected: 1 PASS; programs 0/33 и channel 9 действительно присутствуют. Затем `docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .` должен завершиться exit 0.

```bash
git add worker/karaoke_worker/adapters/mr_mt3.py deploy/worker.Dockerfile worker/tests/test_mr_mt3.py worker/tests/test_mr_mt3_real.py
git commit -m "feat: run pinned MR-MT3 inference on CPU"
```

### Task 6: Exact-pitch, onset+offset и octave matching

**Files:**

- Create: `worker/karaoke_worker/score/evaluation.py`
- Test: `worker/tests/test_score_evaluation.py`

- [ ] **Step 1: Написать boundary и one-to-one failing tests**

```python
import pytest

from karaoke_worker.score import evaluation


def n(identifier, pitch, start, duration=100, family="Bass"):
    return evaluation.EvalNote(identifier, pitch, start, duration, family)


def test_onset_50ms_boundary_is_inclusive_and_one_to_one():
    report = evaluation.match_onset([n("r1", 40, 1000)], [n("p1", 40, 1050), n("p2", 40, 1000)])
    assert (report["tp"], report["fp"], report["fn"], report["octave_errors"]) == (1, 1, 0, 0)
    assert report["f1"] == pytest.approx(2 / 3)


def test_octave_errors_are_not_true_positives():
    report = evaluation.match_onset([n("r", 40, 1000)], [n("p", 52, 1020)])
    assert (report["tp"], report["fp"], report["fn"], report["octave_errors"]) == (0, 1, 1, 1)
    assert report["f1"] == 0


def test_exact_matches_are_removed_before_octave_diagnostics():
    report = evaluation.match_onset([n("r1", 40, 1000), n("r2", 40, 2000)],
                                    [n("p1", 40, 1000), n("p2", 52, 2000)])
    assert (report["tp"], report["fp"], report["fn"], report["octave_errors"]) == (1, 1, 1, 1)


def test_onset_offset_uses_reference_duration_tolerance():
    reference = [n("r", 40, 1000, 1000)]
    accepted = evaluation.match_onset_offset(reference, [n("p", 40, 1050, 800)])
    rejected = evaluation.match_onset_offset(reference, [n("p", 40, 1050, 700)])
    assert accepted["tp"] == 1 and rejected["tp"] == 0


def test_duplicate_candidates_cannot_inflate_recall():
    report = evaluation.match_onset([n("r", 40, 1000)],
                                    [n(f"p{i}", 40, 1000 + i) for i in range(5)])
    assert (report["tp"], report["fp"], report["fn"]) == (1, 4, 0)
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_score_evaluation.py -q`
Expected: FAIL с missing `evaluation`.

- [ ] **Step 3: Реализовать deterministic greedy matching**

```python
"""Deterministic note metrics; octave diagnostics never become exact-pitch TP."""
from __future__ import annotations

from dataclasses import dataclass

ONSET_TOLERANCE_MS = 50


@dataclass(frozen=True)
class EvalNote:
    stable_id: str
    pitch: int
    start_ms: int
    duration_ms: int
    family: str

    @property
    def end_ms(self):
        return self.start_ms + self.duration_ms


def metrics(tp, fp, fn, octave_errors=0):
    precision = tp / (tp + fp) if tp + fp else None
    recall = tp / (tp + fn) if tp + fn else None
    f1 = (2 * precision * recall / (precision + recall)
          if precision is not None and recall is not None and precision + recall else
          0.0 if precision is not None and recall is not None else None)
    return {"tp": tp, "fp": fp, "fn": fn, "octave_errors": octave_errors,
            "precision": precision, "recall": recall, "f1": f1}


def _pair_key(pair):
    reference, predicted = pair
    return (abs(reference.start_ms - predicted.start_ms), reference.pitch, predicted.pitch,
            reference.start_ms, predicted.start_ms, reference.duration_ms, predicted.duration_ms,
            reference.stable_id, predicted.stable_id)


def _greedy(pairs):
    used_reference, used_predicted, matched = set(), set(), []
    for reference, predicted in sorted(pairs, key=_pair_key):
        if reference.stable_id not in used_reference and predicted.stable_id not in used_predicted:
            used_reference.add(reference.stable_id)
            used_predicted.add(predicted.stable_id)
            matched.append((reference, predicted))
    return matched


def _pairs(reference, predicted, *, exact, offsets, octave=False):
    pairs = []
    for r in reference:
        for p in predicted:
            if abs(r.start_ms - p.start_ms) > ONSET_TOLERANCE_MS:
                continue
            pitch_ok = r.pitch == p.pitch if exact else (r.pitch != p.pitch and (r.pitch - p.pitch) % 12 == 0)
            if octave and not pitch_ok:
                continue
            if exact and not octave and r.pitch != p.pitch:
                continue
            if offsets and abs(r.end_ms - p.end_ms) > max(100, 0.2 * r.duration_ms):
                continue
            pairs.append((r, p))
    return pairs


def match_onset(reference, predicted):
    exact = _greedy(_pairs(reference, predicted, exact=True, offsets=False))
    matched_r = {r.stable_id for r, _ in exact}
    matched_p = {p.stable_id for _, p in exact}
    remaining_r = [r for r in reference if r.stable_id not in matched_r]
    remaining_p = [p for p in predicted if p.stable_id not in matched_p]
    octave = _greedy(_pairs(remaining_r, remaining_p, exact=False, offsets=False, octave=True))
    return metrics(len(exact), len(predicted) - len(exact), len(reference) - len(exact), len(octave))


def match_onset_offset(reference, predicted):
    matched = _greedy(_pairs(reference, predicted, exact=True, offsets=True))
    return metrics(len(matched), len(predicted) - len(matched), len(reference) - len(matched))


def family_for_track(track):
    if track["channel"] == 9:
        return "Drums"
    program = track["program"]
    if 32 <= program <= 39:
        return "Bass"
    if 24 <= program <= 31:
        return "Guitar"
    if 0 <= program <= 7:
        return "Keyboard"
    return "Other"


def notes_from_score(score):
    return [EvalNote(f"{track['id']}:{note['id']}", note["pitch"], note["start_ms"],
                     note["duration_ms"], family_for_track(track))
            for track in score["tracks"] if not track["muted"] for note in track["notes"]]


def evaluate_scores(reference, predicted):
    reference_notes, predicted_notes = notes_from_score(reference), notes_from_score(predicted)
    result = {"global": {"onset": match_onset(reference_notes, predicted_notes),
                         "onset_offset": match_onset_offset(reference_notes, predicted_notes)},
              "families": {}}
    for family in ("Bass", "Drums", "Guitar", "Keyboard", "Other"):
        r = [note for note in reference_notes if note.family == family]
        p = [note for note in predicted_notes if note.family == family]
        result["families"][family] = {"onset": match_onset(r, p), "onset_offset": match_onset_offset(r, p)}
    return result
```

- [ ] **Step 4: Запустить tests и проверить exact expected values**

Run: `uv run --locked --directory worker pytest tests/test_score_evaluation.py -q`
Expected: все tests PASS, включая inclusive 50 ms и offset 200 ms boundary.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/score/evaluation.py worker/tests/test_score_evaluation.py
git commit -m "test: add deterministic transcription note metrics"
```

### Task 7: Micro/macro aggregation и automatic default gate

**Files:**

- Modify: `worker/karaoke_worker/score/evaluation.py`
- Test: `worker/tests/test_score_evaluation.py`

- [ ] **Step 1: Написать failing aggregation/gate tests**

```python
def report(tp, fp, fn):
    return {"global": {"onset": evaluation.metrics(tp, fp, fn),
                       "onset_offset": evaluation.metrics(tp, fp, fn)},
            "families": {family: {"onset": evaluation.metrics(tp if family == "Bass" else 0,
                                                                 fp if family == "Bass" else 0,
                                                                 fn if family == "Bass" else 0),
                                  "onset_offset": evaluation.metrics(tp if family == "Bass" else 0,
                                                                         fp if family == "Bass" else 0,
                                                                         fn if family == "Bass" else 0)}
                         for family in ("Bass", "Drums", "Guitar", "Keyboard", "Other")}}


def test_aggregate_micro_and_macro_ignore_only_undefined_family_recall():
    aggregate = evaluation.aggregate_reports([report(8, 2, 2), report(6, 4, 4)])
    assert aggregate["micro"]["global"]["onset"]["tp"] == 14
    assert aggregate["micro"]["global"]["onset"]["fp"] == 6
    assert aggregate["macro"]["global"]["onset"]["f1"] == pytest.approx((8 / 10 + 6 / 10) / 2)
    assert aggregate["macro"]["families"]["Drums"]["onset"]["f1"] is None


def test_default_gate_requires_five_points_and_limits_family_regression():
    baseline = report(50, 25, 25)   # F1 = 0.5
    candidate = report(70, 20, 10)  # F1 > 0.5
    gate = evaluation.automatic_default_gate([baseline], [candidate])
    assert gate["metrics_pass"] is True
    assert gate["micro_f1_delta_points"] > 5


def test_default_gate_fails_on_small_global_gain_or_family_loss():
    assert evaluation.automatic_default_gate([report(50, 25, 25)], [report(52, 24, 24)])["metrics_pass"] is False
    candidate = report(70, 20, 10)
    candidate["families"]["Bass"]["onset"] = evaluation.metrics(30, 20, 50)
    assert evaluation.automatic_default_gate([report(50, 25, 25)], [candidate])["metrics_pass"] is False


def test_candidate_only_family_false_positives_stay_in_report():
    evaluated = evaluation.evaluate_scores(
        {"tracks": []},
        {"tracks": [{"id": "t", "muted": False, "kind": "pitched", "channel": 1, "program": 48,
                     "notes": [{"id": "n", "pitch": 60, "start_ms": 0, "duration_ms": 100, "velocity": 80}]}]})
    assert evaluated["families"]["Other"]["onset"]["fp"] == 1
    assert evaluated["families"]["Other"]["onset"]["f1"] is None
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_score_evaluation.py -q`
Expected: FAIL на отсутствующих aggregation functions.

- [ ] **Step 3: Реализовать aggregation и explicit metric gate**

```python
from math import isclose

FAMILIES = ("Bass", "Drums", "Guitar", "Keyboard", "Other")


def _sum_metric(items):
    keys = ("tp", "fp", "fn", "octave_errors")
    return metrics(*[sum(item[key] for item in items) for key in keys[:3]],
                   sum(item["octave_errors"] for item in items))


def _macro(items):
    return {key: (sum(values) / len(values) if (values := [item[key] for item in items if item[key] is not None]) else None)
            for key in ("precision", "recall", "f1")}


def _aggregate_scope(items):
    result = {}
    for mode in ("onset", "onset_offset"):
        selected = [item[mode] for item in items]
        result[mode] = {**_sum_metric(selected), "macro": _macro(selected)}
    return result


def aggregate_reports(reports):
    micro = {"global": _aggregate_scope([report["global"] for report in reports]), "families": {}}
    macro = {"global": {}, "families": {}}
    for mode in ("onset", "onset_offset"):
        macro["global"][mode] = _macro([report["global"][mode] for report in reports])
    for family in FAMILIES:
        items = [report["families"][family] for report in reports]
        micro["families"][family] = _aggregate_scope(items)
        macro["families"][family] = {}
        for mode in ("onset", "onset_offset"):
            macro["families"][family][mode] = _macro([item[mode] for item in items])
    return {"micro": micro, "macro": macro}


def automatic_default_gate(baseline_reports, candidate_reports):
    baseline = aggregate_reports(baseline_reports)["micro"]
    candidate = aggregate_reports(candidate_reports)["micro"]
    base_f1 = baseline["global"]["onset"]["f1"]
    candidate_f1 = candidate["global"]["onset"]["f1"]
    delta = None if base_f1 is None or candidate_f1 is None else 100 * (candidate_f1 - base_f1)
    family_deltas = {}
    reasons = []
    if delta is None or delta < 5:
        reasons.append("micro_onset_f1_gain_below_5_points")
    for family in FAMILIES:
        reference_count = sum(report["families"][family]["onset"]["tp"] + report["families"][family]["onset"]["fn"]
                              for report in baseline_reports)
        if reference_count == 0:
            continue
        old = baseline["families"][family]["onset"]["f1"]
        new = candidate["families"][family]["onset"]["f1"]
        change = None if old is None or new is None else 100 * (new - old)
        family_deltas[family] = change
        improved_coverage = old is None and new is not None and new > 0
        if not improved_coverage and (
            change is None or (change < -2 and not isclose(change, -2, rel_tol=0.0, abs_tol=1e-12))
        ):
            reasons.append(f"{family.lower()}_onset_f1_loss_above_2_points")
    return {"metrics_pass": not reasons, "micro_f1_delta_points": delta,
            "family_f1_delta_points": family_deltas, "reasons": reasons,
            "manual_ab_confirmed": False, "licenses_confirmed": False,
            "reproducible_linux_build_confirmed": False, "slow_regressions_confirmed": False}
```

Family gate трактует неопределённые значения строго: семейства с нулём эталонных нот пропускаются; `old is None` и положительная `new` означают newly covered improvement (`improved_coverage`) с delta `None`; любое другое неопределённое сравнение в применимом семействе закрывает gate. `None` никогда не заменяется нулём. Потеря ровно 2 процентных пунктов остаётся допустимой, включая численный tolerance `1e-12`; только значение меньше -2 без учёта этого tolerance является регрессией.

В `evaluate_scores` заменить локальный family tuple на `FAMILIES`. Boolean manual fields намеренно false: CLI не может подтвердить человеческий A/B, licenses, build и regressions.

- [ ] **Step 4: Запустить tests и сохранить baseline report до candidate integration**

Run: `uv run --locked --directory worker pytest tests/test_score_evaluation.py -q`
Expected: все tests PASS; candidate-only Other FP сохраняется, хотя per-family F1 не определён.

До Task 10 создать ignored `.data/score-evaluation/baseline-scripts/run.py` и выполнить реальный baseline на Linux CPU:

```python
import json
import os
import time
from pathlib import Path

from karaoke_worker.adapters import basic_pitch, demucs, rhythm
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker.pipeline import Settings
from karaoke_worker.score import builder, evaluation, evaluation_fixtures

output = Path(__file__).resolve().parents[1] / "baseline"
output.mkdir(parents=True, exist_ok=False)
settings = Settings()
soundfont = Path(os.environ["KARAOKE_EVAL_SOUNDFONT"])
reports = []
for name in evaluation_fixtures.FIXTURE_NAMES:
    case_dir = output / name
    written = evaluation_fixtures.write_fixture(name, case_dir)
    reference = evaluation_fixtures.fixture_score(name)
    working = evaluation_fixtures.render_mix(written.reference_midi, soundfont, case_dir / "working.wav")
    started = time.monotonic()
    stems = demucs.separate(working, case_dir / "stems", model=settings.demucs_model,
                            timeout=settings.demucs_timeout, cancel_event=None)
    tempo, _ = rhythm.estimate_tempo(working)
    notes = {}
    for stem in ("bass", "other", "vocals"):
        notes[stem], _ = basic_pitch.transcribe_notes(
            stems[stem], case_dir / "basic-pitch" / stem, duration_ms=reference["duration_ms"],
            timeout=settings.basic_pitch_timeout, cancel_event=None)
    notes["drums"] = rhythm.drum_notes(stems["drums"], duration_ms=reference["duration_ms"])
    score, _ = builder.build_score(seed=name, duration_ms=reference["duration_ms"], tempo_bpm=tempo,
                                   stem_notes=notes, other_program=settings.other_program)
    builder.write_exports(score, case_dir / "exports")
    reports.append({"id": name, "evaluation": evaluation.evaluate_scores(reference, score),
                    "wall_ms": round((time.monotonic() - started) * 1000), "peak_rss_bytes": None})
report = {"model": "basic_pitch", "fixtures": reports,
          "aggregate": evaluation.aggregate_reports([item["evaluation"] for item in reports])}
(output / "report.json").write_bytes(contract_json_dumps(report).encode("utf-8"))
print(json.dumps(report["aggregate"], allow_nan=False, sort_keys=True))
```

Перед запуском экспортировать `KARAOKE_EVAL_SOUNDFONT`; script читает его из environment, а у `Settings` намеренно нет SoundFont field.

Run: `uv run --locked --directory worker python ../.data/score-evaluation/baseline-scripts/run.py`
Expected: exit 0; ignored `baseline/report.json` содержит обе fixtures, per-family onset/onset+offset и micro/macro. Это baseline evidence до full-stack candidate integration; report не коммитить.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/score/evaluation.py worker/tests/test_score_evaluation.py
git commit -m "feat: aggregate score metrics and default gates"
```

### Task 8: Raw MIDI parsing и instrument grouping

**Files:**

- Create: `worker/karaoke_worker/score/model_draft.py`
- Test: `worker/tests/test_model_draft.py`

- [ ] **Step 1: Написать failing tests для sorting, GM names и overflow**

В tests создать helper `source(channel, program, index, notes)`, где notes — canonical dicts. Добавить:

```python
import pytest

from karaoke_worker.adapters.base import StageError
from karaoke_worker.score import model_draft


def note(pitch=40, start=0, duration=100, velocity=80):
    return {"pitch": pitch, "start_ms": start, "duration_ms": duration, "velocity": velocity}


def source(channel, program, index, notes=None):
    return model_draft.SourceInstrument(channel=channel, program=program, original_index=index,
                                        notes=list(note() if notes is None else notes))


def test_sources_are_sorted_and_drums_merge_without_note_loss():
    sources = [source(9, 0, 2, [note(38)]), source(4, 33, 1), source(9, 20, 0, [note(36)]),
               source(1, 25, 3, [note(52)])]
    groups, warnings = model_draft.group_sources(sources)
    assert [g.role for g in groups] == ["source:3:1:25", "source:1:4:33", "drums"]
    assert len(groups[-1].notes) == 2 and warnings == []


def test_sixteen_sources_collapse_by_gm_family_and_warn():
    sources = [source(channel, 32 if index % 2 else 25, index) for index, channel in enumerate(
        [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0])]
    groups, warnings = model_draft.group_sources(sources)
    assert [g.name for g in groups if g.role != "drums"] == ["Guitar", "Bass"]
    assert sum(len(g.notes) for g in groups) == 16  # all pitched notes plus the always-present empty Drums group
    assert [w["code"] for w in warnings] == ["instrument_tracks_merged"]


def test_all_sixteen_families_overflow_to_other_without_losing_notes():
    sources = [source(channel, program, index)
               for index, (channel, program) in enumerate(zip(
                   [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0],
                   [0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120]))]
    groups, warnings = model_draft.group_sources(sources)
    pitched = [g for g in groups if g.role != "drums"]
    assert len(pitched) == 15 and pitched[-1].name == "Other" and pitched[-1].program == 0
    assert sum(len(g.notes) for g in pitched) == 16
    assert [w["code"] for w in warnings] == ["instrument_tracks_merged"]


def test_raw_midi_requires_one_channel_and_program_per_track(tmp_path):
    path = tmp_path / "mixed.mid"
    import mido
    mid = mido.MidiFile(ticks_per_beat=220)
    track = mido.MidiTrack()
    track.append(mido.Message("note_on", channel=0, note=60, velocity=80, time=0))
    track.append(mido.Message("note_off", channel=1, note=60, velocity=0, time=220))
    mid.tracks.append(track)
    mid.save(path)
    with pytest.raises(StageError) as error:
        model_draft.read_model_midi(path, duration_ms=2000)
    assert error.value.code == "invalid_output"
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_model_draft.py -q`
Expected: FAIL с missing `model_draft`.

- [ ] **Step 3: Реализовать source model и deterministic grouping**

```python
"""Map the application-owned raw MR-MT3 MIDI into canonical score tracks."""
from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path

from . import builder
from .model_midi import AUDIBLE_CHANNELS, PPQ, TEMPO

GM_FAMILIES = ("Piano", "Chromatic Percussion", "Organ", "Guitar", "Bass", "Strings", "Ensemble",
               "Brass", "Reed", "Pipe", "Synth Lead", "Synth Pad", "Synth Effects", "Ethnic",
               "Percussive", "Sound Effects")


@dataclass(frozen=True)
class SourceInstrument:
    channel: int
    program: int
    original_index: int
    notes: list[dict]


@dataclass(frozen=True)
class TrackGroup:
    role: str
    name: str
    program: int
    channel: int
    kind: str
    notes: list[dict]


def _sorted_notes(groups):
    return sorted((dict(note) for group in groups for note in group.notes),
                  key=lambda n: (n["start_ms"], n["pitch"], n["duration_ms"], n["velocity"]))


def group_sources(sources):
    ordered = sorted(sources, key=lambda s: (s.channel, s.program, s.original_index))
    pitched = [source for source in ordered if source.channel != 9]
    drums = [source for source in ordered if source.channel == 9]
    merged = len(pitched) > 15
    if not merged:
        selected = [[source] for source in pitched]
    else:
        families = {}
        for source in pitched:
            families.setdefault(source.program // 8, []).append(source)
        selected = list(families.values())
        if len(selected) > 15:
            selected = selected[:14] + [[source for group in selected[14:] for source in group]]
    groups = []
    for index, members in enumerate(selected):
        first = members[0]
        if len(members) > 1 and not merged:
            raise ValueError("unmerged source groups must contain one instrument")
        if merged:
            families = {source.program // 8 for source in members}
            is_overflow = len(selected) == 15 and index == 14 and len(pitched) > 15 and len(families) > 1
            if is_overflow:
                role, name, program = "other-overflow", "Other", 0
            else:
                family = first.program // 8
                role, name, program = f"family:{family}", GM_FAMILIES[family], first.program
        else:
            import pretty_midi
            role = f"source:{first.original_index}:{first.channel}:{first.program}"
            name, program = pretty_midi.program_to_instrument_name(first.program), first.program
        groups.append(TrackGroup(role, name, program, AUDIBLE_CHANNELS[index], "pitched", _sorted_notes(members)))
    groups.append(TrackGroup("drums", "Drums", 0, 9, "drums", _sorted_notes(drums)))
    groups.sort(key=lambda group: group.channel)
    warnings = [{"code": "instrument_tracks_merged",
                 "message": "MR-MT3 instrument tracks were merged by GM family; no notes were removed"}] if merged else []
    return groups, warnings
```

`pretty_midi.program_to_instrument_name` supplies standard GM names; overflow `Other` остаётся явным исключением.

- [ ] **Step 4: Реализовать strict raw MIDI reader с shared note boundaries**

Добавить:

```python
def read_model_midi(path, *, duration_ms):
    import mido
    from karaoke_worker.adapters.basic_pitch import notes_from_midi_notes
    try:
        mid = mido.MidiFile(Path(path))
    except Exception:
        raise StageError("invalid_output", "MR-MT3 raw MIDI cannot be read", False) from None
    if mid.ticks_per_beat != PPQ or any(message.type == "set_tempo" and message.tempo != TEMPO
                                        for track in mid.tracks for message in track):
        raise StageError("invalid_output", "MR-MT3 raw MIDI has an unexpected timing format", False)
    sources, warnings = [], []
    for original_index, track in enumerate(mid.tracks):
        channel = None
        program = 0
        absolute = 0
        open_notes = {}
        raw_notes = []
        rejected = 0
        for message in track:
            absolute += message.time
            if message.type == "program_change":
                if channel is not None and message.channel != channel:
                    raise StageError("invalid_output", "MR-MT3 raw MIDI track mixes channels", False)
                channel = message.channel
                program = message.program
            if not hasattr(message, "channel"):
                continue
            if channel is None:
                channel = message.channel
            if message.channel != channel:
                raise StageError("invalid_output", "MR-MT3 raw MIDI track mixes channels", False)
            key = (message.channel, getattr(message, "note", None))
            if message.type == "note_on" and message.velocity > 0:
                open_notes.setdefault(key, []).append((absolute, message.velocity))
            elif message.type in ("note_on", "note_off") and open_notes.get(key):
                start, velocity = open_notes[key].pop(0)
                import mido as timing
                raw_notes.append(type("RawNote", (), {
                    "pitch": message.note, "start": timing.tick2second(start, PPQ, TEMPO),
                    "end": timing.tick2second(absolute, PPQ, TEMPO), "velocity": velocity})())
        rejected += sum(len(items) for items in open_notes.values())
        if channel is None:
            continue
        notes, note_warnings = notes_from_midi_notes(raw_notes, duration_ms=duration_ms)
        warnings.extend(note_warnings)
        if rejected:
            warnings.append({"code": "notes_rejected", "message": f"{rejected} unterminated raw MIDI note(s) were dropped"})
        sources.append(SourceInstrument(channel, program, original_index, notes))
    return sources, warnings
```

Run: `uv run --locked --directory worker pytest tests/test_model_draft.py -q`
Expected: все tests PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/score/model_draft.py worker/tests/test_model_draft.py
git commit -m "feat: map MR-MT3 instruments into GM groups"
```

### Task 9: Canonical score assembly, IDs, channels и Vocal reference

**Files:**

- Modify: `worker/karaoke_worker/score/model_draft.py`
- Modify: `worker/karaoke_worker/pipeline.py:66-70` только константа `SCORE_BUILDER_VERSION = 2`
- Modify: `worker/tests/test_pipeline.py:727-729` — expected builder version 2
- Test: `worker/tests/test_model_draft.py`

- [ ] **Step 1: Написать failing assembly tests**

```python
def test_model_score_has_stable_model_scoped_ids_and_muted_vocal(tmp_path):
    from karaoke_worker.domain import validate_score
    from karaoke_worker.score.model_midi import note_sequence_to_midi_bytes
    from types import SimpleNamespace
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=40, start_time=0.0, end_time=0.5,
                                                     velocity=90, program=33, is_drum=False)])
    raw = tmp_path / "raw.mid"
    raw.write_bytes(note_sequence_to_midi_bytes(sequence))
    kwargs = dict(seed="ab" * 32, duration_ms=1000, tempo_bpm=120.0, raw_midi=raw,
                  vocal_notes=[note(72)], model_id="mr_mt3", checkpoint_sha256="c" * 64)
    first, warnings = model_draft.build_model_score(**kwargs)
    second, _ = model_draft.build_model_score(**kwargs)
    assert first == second
    validate_score(first)
    vocal = next(t for t in first["tracks"] if t["name"] == "Vocal melody (reference)")
    assert vocal["muted"] is True and vocal["channel"] == 2 and vocal["program"] == 53
    assert all(t["channel"] != 9 for t in first["tracks"] if t["kind"] == "pitched")
    changed, _ = model_draft.build_model_score(**{**kwargs, "checkpoint_sha256": "d" * 64})
    assert {t["id"] for t in first["tracks"]}.isdisjoint(t["id"] for t in changed["tracks"])


def test_empty_model_keeps_drums_and_vocal_with_visible_warnings(tmp_path):
    from karaoke_worker.score.model_midi import note_sequence_to_midi_bytes
    raw = tmp_path / "empty.mid"
    raw.write_bytes(note_sequence_to_midi_bytes(SimpleNamespace(notes=[])))
    score, warnings = model_draft.build_model_score(seed="ab" * 32, duration_ms=1000, tempo_bpm=120,
                                                   raw_midi=raw, vocal_notes=[], model_id="mr_mt3",
                                                   checkpoint_sha256="c" * 64)
    assert [t["name"] for t in score["tracks"]] == ["Drums", "Vocal melody (reference)"]
    assert [w["code"] for w in warnings] == ["notes_empty", "notes_empty"]
```

Импортировать `SimpleNamespace` наверху test file, а не полагаться на локальный import другого test.

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_model_draft.py -q`
Expected: FAIL на отсутствующем `build_model_score`.

- [ ] **Step 3: Реализовать canonical assembly через существующие ID/export rules**

```python
def build_model_score(*, seed, duration_ms, tempo_bpm, raw_midi, vocal_notes, model_id, checkpoint_sha256):
    sources, warnings = read_model_midi(raw_midi, duration_ms=duration_ms)
    groups, grouping_warnings = group_sources(sources)
    warnings.extend(grouping_warnings)
    identity = f"{seed}:{model_id}:{checkpoint_sha256}"
    tracks = []
    for group in groups:
        notes = [{"id": builder.note_id(identity, group.role, index), "pitch": note["pitch"],
                  "start_ms": note["start_ms"], "duration_ms": note["duration_ms"],
                  "velocity": note["velocity"]} for index, note in enumerate(group.notes)]
        if not notes:
            warnings.append({"code": "notes_empty", "message": f"No notes were detected for the {group.name} track"})
        tracks.append({"id": builder.track_id(identity, group.role), "name": group.name, "kind": group.kind,
                       "channel": group.channel, "program": group.program, "volume": builder.DEFAULT_VOLUME,
                       "pan": builder.DEFAULT_PAN, "muted": False, "notes": notes})
    vocal = sorted(vocal_notes, key=lambda n: (n["start_ms"], n["pitch"], n["duration_ms"], n["velocity"]))
    vocal_track = {"id": builder.track_id(identity, "vocals"), "name": "Vocal melody (reference)",
                   "kind": "pitched", "channel": 2, "program": 53, "volume": builder.DEFAULT_VOLUME,
                   "pan": builder.DEFAULT_PAN, "muted": True,
                   "notes": [{"id": builder.note_id(identity, "vocals", index), **note}
                             for index, note in enumerate(vocal)]}
    if not vocal:
        warnings.append({"code": "notes_empty", "message": "No notes were detected for the Vocal melody (reference) track"})
    tracks.append(vocal_track)
    score = {"schema_version": builder.SCHEMA_VERSION, "duration_ms": duration_ms, "ppq": builder.PPQ,
             "tempos": [{"time_ms": 0, "bpm": tempo_bpm}], "tracks": tracks}
    from karaoke_worker.domain import validate_score
    validate_score(score)
    return score, warnings
```

Muted Vocal reference может иметь channel 2 в canonical JSON, но не экспортируется; audible model tracks используют только `0..8,10..15`.

- [ ] **Step 4: Запустить mapping и export regressions**

Run: `uv run --locked --directory worker pytest tests/test_model_draft.py tests/test_score_builder.py tests/test_midi.py tests/test_musicxml.py tests/test_pipeline.py -q`
Expected: все tests PASS после обновления одного baseline expectation `score_builder` с 1 на 2; MIDI/MusicXML exports содержат model tracks и не содержат muted Vocal.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/score/model_draft.py worker/karaoke_worker/pipeline.py worker/tests/test_model_draft.py worker/tests/test_pipeline.py
git commit -m "feat: build canonical multi-instrument MR-MT3 scores"
```

### Task 10: Worker model selection, raw artifact и stage reuse

**Files:**

- Modify: `worker/karaoke_worker/pipeline.py:81-137,398-500`
- Test: `worker/tests/test_pipeline.py:637-863`

- [ ] **Step 1: Написать failing selection/reuse tests**

Добавить fake candidate; импортировать `from karaoke_worker.adapters import mr_mt3` на уровне test module:

```python
class FakeMRMT3:
    def __init__(self):
        self.calls = []

    def transcribe(self, working, out_dir, cache_dir, **kwargs):
        from types import SimpleNamespace
        self.calls.append((Path(working).read_bytes(), Path(out_dir), Path(cache_dir), kwargs))
        Path(out_dir).mkdir(parents=True, exist_ok=True)
        midi = Path(out_dir) / "mr_mt3.mid"
        sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=40, start_time=0.0, end_time=0.5,
                                                         velocity=90, program=33, is_drum=False)])
        from karaoke_worker.score.model_midi import note_sequence_to_midi_bytes
        midi.write_bytes(note_sequence_to_midi_bytes(sequence))
        return mr_mt3.TranscriptionResult(midi, {**mr_mt3.provenance(), "invalid_events": 0,
                                                "dropped_events": 0, "peak_rss_bytes": 1024, "elapsed_ms": 100})
```

Добавить tests:

```python
def test_mr_mt3_uses_full_mix_only_vocal_basic_pitch_and_uploads_raw_midi(
        client, storage, settings, separated, fake_bp, fake_rhythm, monkeypatch):
    from karaoke_worker.adapters import mr_mt3
    fake = FakeMRMT3()
    monkeypatch.setattr(mr_mt3, "transcribe", fake.transcribe)
    monkeypatch.setattr(mr_mt3, "version", lambda: "0.1.0")
    job = score_job(separated, parameters={"score_transcriber": "mr_mt3"})
    _, result = run("transcribe_score", client, settings, job)
    assert [c["bytes"] for c in fake_bp.calls] == [b"RIFF vocals"]
    assert fake_rhythm.drum_calls == [] and fake.calls[0][0] == b"RIFF normalized"
    assert result.output["score_transcriber"] == "mr_mt3"
    assert result.output["model"]["checkpoint_sha256"] == mr_mt3.CHECKPOINT_SHA256
    assert result.output["model_midi"]["kind"] == "transcriber_midi"
    assert result.output["resources"]["peak_rss_bytes"] == 1024
    score = json.loads(storage.objects[result.output["score"]["storage_key"]])
    assert any(t["program"] == 33 for t in score["tracks"])


def test_legacy_job_without_transcriber_remains_basic_pitch(client, storage, settings, separated, fake_bp, fake_rhythm):
    _, result = run("transcribe_score", client, settings, score_job(separated))
    assert result.output["score_transcriber"] == "basic_pitch"
    assert len(fake_bp.calls) == 3


def test_score_reuse_separates_model_and_checkpoint(client, storage, settings, separated, fake_bp, fake_rhythm, monkeypatch):
    from karaoke_worker.adapters import mr_mt3
    fake = FakeMRMT3()
    monkeypatch.setattr(mr_mt3, "transcribe", fake.transcribe)
    monkeypatch.setattr(mr_mt3, "version", lambda: "0.1.0")
    job = score_job(separated, parameters={"score_transcriber": "mr_mt3"})
    run("transcribe_score", client, settings, job)
    run("transcribe_score", client, settings, job)
    assert len(fake.calls) == 1
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", "e" * 64)
    run("transcribe_score", client, settings, job)
    assert len(fake.calls) == 2


def test_score_transcriber_settings_and_timeouts_are_validated(tmp_path):
    configured = Settings.from_env({"SCORE_TRANSCRIBER": "mr_mt3", "KARAOKE_MR_MT3_TIMEOUT_S": "90",
                                    "KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S": "20",
                                    "KARAOKE_MR_MT3_CACHE_DIR": str(tmp_path)})
    assert configured.score_transcriber == "mr_mt3" and configured.mr_mt3_timeout == 90
    assert configured.mr_mt3_download_timeout == 20 and configured.mr_mt3_cache_dir == tmp_path
    for env in ({"SCORE_TRANSCRIBER": "auto"}, {"KARAOKE_MR_MT3_TIMEOUT_S": "0"},
                {"KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S": "-1"}):
        with pytest.raises(SystemExit):
            Settings.from_env(env)
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_pipeline.py -q`
Expected: новые tests FAIL на отсутствующем `score_transcriber`/candidate branch; существующие baseline tests остаются ориентиром для совместимости.

- [ ] **Step 3: Добавить settings, resolution и expected model identity**

Импортировать `time` и `mr_mt3`; добавить в `Settings`:

```python
score_transcriber: str = "basic_pitch"
mr_mt3_timeout: float = 7200.0
mr_mt3_download_timeout: float = 300.0
mr_mt3_cache_dir: Path = Path("/models/mr-mt3")
```

В `from_env` читать `SCORE_TRANSCRIBER`, `KARAOKE_MR_MT3_TIMEOUT_S`, `KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S`, `KARAOKE_MR_MT3_CACHE_DIR`; принимать только `basic_pitch`/`mr_mt3`. Добавить:

```python
def _score_transcriber(job, settings):
    # Jobs created before this feature are permanently Basic Pitch jobs.
    value = job.parameters.get("score_transcriber")
    if value is None or value == "":
        return "basic_pitch"
    if value not in ("basic_pitch", "mr_mt3"):
        raise StageError("invalid_parameter", "score_transcriber must be basic_pitch or mr_mt3", False)
    return value


def _score_model(settings, transcriber):
    common = {"basic_pitch": basic_pitch.version(), "librosa": rhythm_version(),
              "other_program": settings.other_program, "score_builder": SCORE_BUILDER_VERSION}
    if transcriber == "mr_mt3":
        common.update(mr_mt3.provenance())
    return common
```

Обновить существующие вызовы `_score_model` на новый signature. `_score_expect` возвращает `{"score_transcriber": selected, "model": model}` и возвращает `None`, если Basic Pitch отсутствует или для candidate `mt3_infer is None`. Model selection по job, не по изменившемуся worker default, сохраняет retry semantics.

- [ ] **Step 4: Разделить baseline и candidate execution**

Добавить `from .score import builder, model_draft`. Заменить `_transcribe_score` и `_score_expect` следующей полной реализацией, сохранив уже существующие input/integrity checks:

```python
def _transcribe_score(stage: _Stage) -> HandlerResult:
    job, settings = stage.job, stage.settings
    ingest_out, separate_out = job.input.get("ingest"), job.input.get("separate")
    if not (isinstance(ingest_out, Mapping) and isinstance(separate_out, Mapping)):
        raise StageError("invalid_input", "transcribe_score input needs ingest and separate outputs", False)
    duration_ms = ingest_out.get("duration_ms")
    if isinstance(duration_ms, bool) or not isinstance(duration_ms, int) or duration_ms <= 0:
        raise StageError("invalid_input", "transcribe_score input has no positive ingest duration_ms", False)
    inputs = {"working": ingest_out.get("working_wav"), **{name: separate_out.get(name) for name in demucs.STEMS}}
    for name, artifact in inputs.items():
        if not (_is_artifact(artifact) and _safe_working_key(artifact["storage_key"], job.production_id)):
            raise StageError("invalid_input", f"transcribe_score input has no valid {name} artifact", False)
    transcriber = _score_transcriber(job, settings)
    model = _score_model(settings, transcriber)
    local = {name: _verified(stage, artifact, f"{name}.wav", "working audio" if name == "working" else f"{name} stem")
             for name, artifact in inputs.items()}
    stage.checkpoint(10)
    started = time.monotonic()
    warnings = []
    tempo_bpm, tempo_warnings = rhythm.estimate_tempo(local["working"])
    warnings += tempo_warnings
    stage.checkpoint(20)
    raw_asset = None
    resources = {"peak_rss_bytes": None}
    if transcriber == "mr_mt3":
        candidate = mr_mt3.transcribe(
            local["working"], stage.ws / "mr_mt3", settings.mr_mt3_cache_dir,
            timeout=settings.mr_mt3_timeout, download_timeout=settings.mr_mt3_download_timeout,
            cancel_event=stage.ctx.lease_lost)
        stage.ctx.check()
        vocal_notes, vocal_warnings = basic_pitch.transcribe_notes(
            local["vocals"], stage.ws / "basic_pitch" / "vocals", duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout, cancel_event=stage.ctx.lease_lost)
        stage.ctx.check()
        warnings += [{"code": w["code"], "message": f"vocals stem: {w['message']}"} for w in vocal_warnings]
        if candidate.metadata["invalid_events"] + candidate.metadata["dropped_events"]:
            warnings.append({"code": "model_events_rejected",
                             "message": "MR-MT3 decoder rejected invalid or dropped events"})
        try:
            score, score_warnings = model_draft.build_model_score(
                seed=job.input_hash, duration_ms=duration_ms, tempo_bpm=tempo_bpm, raw_midi=candidate.midi,
                vocal_notes=vocal_notes, model_id=mr_mt3.MODEL_ID,
                checkpoint_sha256=candidate.metadata["checkpoint_sha256"])
            paths = builder.write_exports(score, stage.ws / "exports")
        except ValueError:
            raise StageError("invalid_output", "The MR-MT3 score does not satisfy the score contract", False) from None
        warnings += score_warnings
        raw_asset = stage.upload("mr_mt3.mid", candidate.midi, "audio/midi", "transcriber_midi")
        resources = {"elapsed_ms": candidate.metadata["elapsed_ms"],
                     "peak_rss_bytes": candidate.metadata["peak_rss_bytes"]}
        stage.checkpoint(75, [raw_asset])
    else:
        stem_notes = {}
        for i, name in enumerate(SCORE_STEMS):
            notes, stem_warnings = basic_pitch.transcribe_notes(
                local[name], stage.ws / "basic_pitch" / name, duration_ms=duration_ms,
                timeout=settings.basic_pitch_timeout, cancel_event=stage.ctx.lease_lost)
            stage.ctx.check()
            stem_notes[name] = notes
            warnings += [{"code": w["code"], "message": f"{name} stem: {w['message']}"} for w in stem_warnings]
            stage.checkpoint(30 + 15 * i)
        stem_notes["drums"] = rhythm.drum_notes(local["drums"], duration_ms=duration_ms)
        stage.ctx.check()
        try:
            score, score_warnings = builder.build_score(
                seed=job.input_hash, duration_ms=duration_ms, tempo_bpm=tempo_bpm,
                stem_notes=stem_notes, other_program=settings.other_program)
            paths = builder.write_exports(score, stage.ws / "exports")
        except ValueError:
            raise StageError("invalid_output", "The transcribed score does not satisfy the score contract", False) from None
        warnings += score_warnings
    artifacts = [stage.upload(builder.EXPORT_NAMES[kind], paths[kind], SCORE_MIMES[kind], kind)
                 for kind in ("score", "midi", "musicxml")]
    if raw_asset is not None:
        artifacts.insert(0, raw_asset)
    stage.checkpoint(90, artifacts)
    resources["elapsed_ms"] = resources.get("elapsed_ms", round((time.monotonic() - started) * 1000))
    by_kind = {artifact["kind"]: artifact for artifact in artifacts}
    output = {"score": by_kind["score"], "midi": by_kind["midi"], "musicxml": by_kind["musicxml"],
              "tempo_bpm": tempo_bpm,
              "track_count": len(score["tracks"]), "note_count": sum(len(t["notes"]) for t in score["tracks"]),
              "score_transcriber": transcriber, "model": model, "resources": resources, "warnings": warnings}
    if raw_asset is not None:
        output["model_midi"] = raw_asset
    return stage.finish(output, artifacts, warnings)


def _score_expect(job: Any, settings: Settings) -> dict[str, Any] | None:
    selected = _score_transcriber(job, settings)
    model = _score_model(settings, selected)
    if model["basic_pitch"] is None or (selected == "mr_mt3" and model["mt3_infer"] is None):
        return None
    return {"score_transcriber": selected, "model": model}
```

Baseline loop сохраняет прежние note semantics. Candidate не вызывает `rhythm.drum_notes`, не ловит `StageError` для fallback и использует существующие lease checks/workspace cleanup. `resources.elapsed_ms` candidate — именно inference wall time, baseline — score stage wall time; это различие фиксируется в docs.

Run: `uv run --locked --directory worker pytest tests/test_pipeline.py -q`
Expected: старые assertions обновлены только на новые обязательные `score_transcriber`/`resources`; все baseline и candidate tests PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/pipeline.py worker/tests/test_pipeline.py
git commit -m "feat: select MR-MT3 per pipeline job"
```

### Task 11: Go config и immutable ingest job parameters

**Files:**

- Modify: `internal/config/config.go:22-58,121-205`
- Modify: `internal/config/config_test.go:11-35,110-144`
- Modify: `internal/productions/service.go:42-67,326-330`
- Modify: `internal/productions/repository.go:191-196,233-246`
- Modify: `internal/productions/service_test.go:324-371`
- Modify: `cmd/api/main.go:113-116`
- Modify: `deploy/docker-compose.yml:99-106,132-139`

- [ ] **Step 1: Написать failing config и job propagation tests**

В `setValidEnv` добавить `t.Setenv("SCORE_TRANSCRIBER", "")`. В config tests:

```go
func TestLoadScoreTranscriber(t *testing.T) {
  setValidEnv(t)
  cfg, err := Load()
  if err != nil || cfg.ScoreTranscriber != "basic_pitch" {
    t.Fatalf("default %q %v", cfg.ScoreTranscriber, err)
  }
  t.Setenv("SCORE_TRANSCRIBER", "mr_mt3")
  if cfg, err = Load(); err != nil || cfg.ScoreTranscriber != "mr_mt3" {
    t.Fatalf("candidate %q %v", cfg.ScoreTranscriber, err)
  }
  for _, bad := range []string{"MT3", "auto", "../mr_mt3"} {
    t.Setenv("SCORE_TRANSCRIBER", bad)
    if _, err := Load(); err == nil {
      t.Fatalf("SCORE_TRANSCRIBER %q accepted", bad)
    }
  }
}
```

В `TestCompleteUploadUsesConfiguredModelDefaults` передать `ScoreTranscriber: "mr_mt3"` в `Options` и проверить `res.Job.Parameters["score_transcriber"] == "mr_mt3"`, `len(res.Job.Parameters) == 4`; такое же значение прочитать прямо из `jobs.parameters`. В default language test проверить `basic_pitch`.

- [ ] **Step 2: Подтвердить FAIL**

Run: `go test ./internal/config ./internal/productions`
Expected: compile FAIL на отсутствующем `ScoreTranscriber`.

- [ ] **Step 3: Добавить validated config и propagation по существующему пути**

В `Config` и `productions.Options` добавить `ScoreTranscriber string`. В `Load`:

```go
c.ScoreTranscriber = withDefault("SCORE_TRANSCRIBER", "basic_pitch")
if c.ScoreTranscriber != "basic_pitch" && c.ScoreTranscriber != "mr_mt3" {
  return Config{}, fmt.Errorf("SCORE_TRANSCRIBER must be basic_pitch or mr_mt3")
}
```

В `NewService` пустое значение превращать в `basic_pitch`; в `attachment` добавить поле и в `CompleteUpload` передать `ScoreTranscriber: s.opts.ScoreTranscriber`. `ingestParameters` должен вернуть:

```go
return map[string]string{"whisper_model": a.WhisperModel, "demucs_model": a.DemucsModel,
  "score_transcriber": a.ScoreTranscriber, "language": language}
```

В `cmd/api/main.go` добавить `ScoreTranscriber: cfg.ScoreTranscriber` в существующий `productions.Options`. Retry code не менять: существующий retry использует тот же stored job parameters.

- [ ] **Step 4: Добавить Compose variables и запустить Go tests**

API environment:

```yaml
SCORE_TRANSCRIBER: ${KARAOKE_SCORE_TRANSCRIBER:-basic_pitch}
```

Worker environment:

```yaml
SCORE_TRANSCRIBER: ${KARAOKE_SCORE_TRANSCRIBER:-basic_pitch}
KARAOKE_MR_MT3_TIMEOUT_S: ${KARAOKE_MR_MT3_TIMEOUT_S:-7200}
KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S: ${KARAOKE_MR_MT3_DOWNLOAD_TIMEOUT_S:-300}
KARAOKE_MR_MT3_CACHE_DIR: /models/mr-mt3
```

Run: `gofmt -w internal/config/config.go internal/config/config_test.go internal/productions/service.go internal/productions/repository.go internal/productions/service_test.go cmd/api/main.go && go test ./...`
Expected: все Go tests PASS. `docker compose -f deploy/docker-compose.yml config --quiet` PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config internal/productions cmd/api/main.go deploy/docker-compose.yml
git commit -m "feat: pin score transcriber in new job parameters"
```

### Task 12: Локальный baseline/candidate evaluation CLI

**Files:**

- Create: `scripts/evaluate_score_models.py`
- Modify: `worker/karaoke_worker/score/evaluation.py`
- Test: `worker/tests/test_evaluate_score_models.py`
- Test: `worker/tests/test_score_evaluation.py`

- [ ] **Step 1: Написать failing tests для privacy/output boundary и Markdown**

`worker/tests/test_evaluate_score_models.py` импортирует script через `importlib.util.spec_from_file_location`, не запуская модели:

```python
import importlib.util
from pathlib import Path

import pytest


def load_runner():
    path = Path(__file__).resolve().parents[2] / "scripts" / "evaluate_score_models.py"
    spec = importlib.util.spec_from_file_location("evaluate_score_models", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_output_must_stay_in_ignored_evaluation_directory(tmp_path):
    runner = load_runner()
    root = (tmp_path / "repo").resolve()
    root.mkdir()
    assert runner.output_root(root, None).is_relative_to(root / ".data" / "score-evaluation")
    with pytest.raises(ValueError, match="inside .data/score-evaluation"):
        runner.output_root(root, tmp_path / "outside")


def test_user_songs_use_opaque_ids_not_titles():
    runner = load_runner()
    assert [runner.case_id("song", index) for index in range(2)] == ["song-01", "song-02"]


def test_markdown_contains_primary_secondary_family_and_resources():
    from karaoke_worker.score import evaluation
    report = evaluation.evaluate_scores(
        {"tracks": []}, {"tracks": []})
    text = load_runner().markdown_report({"fixtures": [{"id": "fixture", "models": {"basic_pitch": {
        "evaluation": report, "wall_ms": 10, "peak_rss_bytes": None}}}],
                                          "aggregate": {"basic_pitch": evaluation.aggregate_reports([report])},
                                          "default_gate": {"metrics_pass": False, "reasons": ["micro_onset_f1_gain_below_5_points"]}})
    assert "Onset F1" in text and "Onset+offset F1" in text and "Peak RSS" in text
    assert "micro_onset_f1_gain_below_5_points" in text
```

Добавить в evaluation test:

```python
def test_notes_from_score_excludes_muted_vocal_reference():
    score = {"tracks": [{"id": "v", "muted": True, "kind": "pitched", "channel": 2, "program": 53,
                         "notes": [{"id": "n", "pitch": 72, "start_ms": 0, "duration_ms": 100, "velocity": 80}]}]}
    assert evaluation.notes_from_score(score) == []
```

- [ ] **Step 2: Подтвердить FAIL**

Run: `uv run --locked --directory worker pytest tests/test_evaluate_score_models.py tests/test_score_evaluation.py -q`
Expected: FAIL на отсутствующем runner script.

- [ ] **Step 3: Реализовать shared preprocessing и обе модели без API**

Создать script с функциями `output_root`, `case_id`, `transcribe_baseline`, `transcribe_candidate`, `run_case`, `markdown_report`, `main`. Использовать следующие точные реализации вызовов, чтобы evaluation и production не расходились:

```python
#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
import time
from datetime import datetime, timezone
from pathlib import Path

from karaoke_worker.adapters import basic_pitch, demucs, ffmpeg, mr_mt3, rhythm
from karaoke_worker.contracts import contract_json_dumps
from karaoke_worker.pipeline import Settings
from karaoke_worker.score import builder, evaluation, evaluation_fixtures, model_draft


def output_root(root, requested):
    allowed = (Path(root) / ".data" / "score-evaluation").resolve()
    target = (allowed / datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")).resolve() if requested is None else Path(requested).resolve()
    try:
        target.relative_to(allowed)
    except ValueError:
        raise ValueError("evaluation output must stay inside .data/score-evaluation") from None
    target.mkdir(parents=True, exist_ok=False)
    return target


def case_id(prefix, index):
    return f"{prefix}-{index + 1:02d}"


def transcribe_baseline(working, stems, duration_ms, out_dir, seed, settings):
    started = time.monotonic()
    tempo, warnings = rhythm.estimate_tempo(working)
    stem_notes = {}
    for name in ("bass", "other", "vocals"):
        notes, note_warnings = basic_pitch.transcribe_notes(
            stems[name], out_dir / "basic-pitch" / name, duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout, cancel_event=None)
        stem_notes[name] = notes
        warnings.extend({"code": w["code"], "message": f"{name} stem: {w['message']}"} for w in note_warnings)
    stem_notes["drums"] = rhythm.drum_notes(stems["drums"], duration_ms=duration_ms)
    score, score_warnings = builder.build_score(seed=seed, duration_ms=duration_ms, tempo_bpm=tempo,
                                                stem_notes=stem_notes, other_program=settings.other_program)
    paths = builder.write_exports(score, out_dir / "exports")
    return score, paths, {"warnings": warnings + score_warnings,
                          "wall_ms": round((time.monotonic() - started) * 1000), "peak_rss_bytes": None,
                          "vocal_notes": stem_notes["vocals"], "tempo_bpm": tempo}


def transcribe_candidate(working, vocal_notes, tempo_bpm, duration_ms, out_dir, seed, settings):
    result = mr_mt3.transcribe(working, out_dir / "mr-mt3", settings.mr_mt3_cache_dir,
                               timeout=settings.mr_mt3_timeout,
                               download_timeout=settings.mr_mt3_download_timeout, cancel_event=None)
    score, warnings = model_draft.build_model_score(seed=seed, duration_ms=duration_ms, tempo_bpm=tempo_bpm,
                                                   raw_midi=result.midi, vocal_notes=vocal_notes,
                                                   model_id=mr_mt3.MODEL_ID,
                                                   checkpoint_sha256=result.metadata["checkpoint_sha256"])
    if result.metadata["invalid_events"] + result.metadata["dropped_events"]:
        warnings.append({"code": "model_events_rejected", "message": "MR-MT3 decoder rejected invalid or dropped events"})
    paths = builder.write_exports(score, out_dir / "exports")
    raw_path = out_dir / "mr_mt3.mid"
    raw_path.write_bytes(result.midi.read_bytes())
    return score, paths, {"warnings": warnings, "wall_ms": result.metadata["elapsed_ms"],
                          "peak_rss_bytes": result.metadata["peak_rss_bytes"], "provenance": result.metadata,
                          "raw_midi": raw_path}
```

Добавить полный `run_case`; он один раз вызывает Demucs, использует общие stems/vocal notes и не возвращает Paths в JSON metadata:

```python
def run_case(identifier, working, duration_ms, out_dir, seed, settings, models, reference=None):
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    stems = demucs.separate(Path(working), out_dir / "stems", model=settings.demucs_model,
                            timeout=settings.demucs_timeout, cancel_event=None)
    case = {"id": identifier, "models": {}}
    baseline = None
    if "basic_pitch" in models:
        score, _, metadata = transcribe_baseline(Path(working), stems, duration_ms,
                                                out_dir / "basic-pitch", seed, settings)
        baseline = (score, metadata)
    if baseline is not None:
        vocal_notes = baseline[1]["vocal_notes"]
        tempo_bpm = baseline[1]["tempo_bpm"]
        shared_warnings = []
    else:
        tempo_bpm, shared_warnings = rhythm.estimate_tempo(Path(working))
        vocal_notes, vocal_warnings = basic_pitch.transcribe_notes(
            stems["vocals"], out_dir / "shared-vocal", duration_ms=duration_ms,
            timeout=settings.basic_pitch_timeout, cancel_event=None)
        shared_warnings += [{"code": w["code"], "message": f"vocals stem: {w['message']}"}
                            for w in vocal_warnings]
    if baseline is not None:
        score, metadata = baseline
        metadata = dict(metadata)
        metadata.pop("vocal_notes")
        metadata.pop("tempo_bpm")
        if reference is not None:
            metadata["evaluation"] = evaluation.evaluate_scores(reference, score)
        case["models"]["basic_pitch"] = metadata
    if "mr_mt3" in models:
        score, _, metadata = transcribe_candidate(Path(working), vocal_notes, tempo_bpm, duration_ms,
                                                 out_dir / "mr-mt3", seed, settings)
        metadata = dict(metadata)
        metadata.pop("raw_midi")
        metadata["warnings"] = shared_warnings + metadata["warnings"]
        if reference is not None:
            metadata["evaluation"] = evaluation.evaluate_scores(reference, score)
        case["models"]["mr_mt3"] = metadata
    return case
```

Candidate получает тот же `working.wav`; baseline получает тот же набор stems. Synthetic reference не содержит Vocal reference, а `evaluation.notes_from_score` дополнительно исключает любые muted tracks. `reference.mid`, `reference.score.json`, `working.wav`, stems и outputs остаются внутри соответствующего ignored case directory.

- [ ] **Step 4: Реализовать CLI, JSON/Markdown и user-song mode**

Аргументы: обязательный `--soundfont Path`, повторяемый `--song Path`, `--out Path`, `--models nargs='+' choices=('basic_pitch','mr_mt3')` с default both. Каждый `--song` проходит `ffmpeg.ingest` и тот же `run_case` без ground-truth metrics. Пользовательские cases называются только `song-01`, `song-02`; source filename/title не попадают в JSON/Markdown. Runner не вызывает API/package/render functions.

Добавить полные report и entry point:

```python
def markdown_report(report):
    lines = ["# Score model evaluation", "", "| Case | Model | Onset F1 | Onset+offset F1 | TP | FP | FN | Octave errors | Wall ms | Peak RSS |",
             "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for case in report["fixtures"]:
        for model, outcome in case["models"].items():
            metric = outcome["evaluation"]["global"]
            lines.append(f"| {case['id']} | {model} | {metric['onset']['f1']} | {metric['onset_offset']['f1']} | "
                         f"{metric['onset']['tp']} | {metric['onset']['fp']} | {metric['onset']['fn']} | "
                         f"{metric['onset']['octave_errors']} | {outcome['wall_ms']} | {outcome['peak_rss_bytes']} |")
    for model, aggregate in report.get("aggregate", {}).items():
        lines.extend(["", f"## Family onset metrics: {model}", "", "| Family | TP | FP | FN | F1 |", "|---|---:|---:|---:|---:|"])
        for family, modes in aggregate["micro"]["families"].items():
            metric = modes["onset"]
            lines.append(f"| {family} | {metric['tp']} | {metric['fp']} | {metric['fn']} | {metric['f1']} |")
    lines.extend(["", "Families without reference notes have undefined F1 but retain FP.", "",
                  "## Default gate", "", json.dumps(report.get("default_gate"), ensure_ascii=False, sort_keys=True)])
    return "\n".join(lines) + "\n"


def _source_seed(path):
    import hashlib
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--soundfont", type=Path, required=True)
    parser.add_argument("--song", type=Path, action="append", default=[])
    parser.add_argument("--out", type=Path)
    parser.add_argument("--models", nargs="+", choices=("basic_pitch", "mr_mt3"),
                        default=["basic_pitch", "mr_mt3"])
    args = parser.parse_args(argv)
    root = Path(__file__).resolve().parents[1]
    try:
        output = output_root(root, args.out)
    except (OSError, ValueError) as error:
        parser.error(str(error))
    settings = Settings.from_env()
    cases = []
    for name in evaluation_fixtures.FIXTURE_NAMES:
        case_dir = output / name
        written = evaluation_fixtures.write_fixture(name, case_dir)
        working = evaluation_fixtures.render_mix(written.reference_midi, args.soundfont, case_dir / "working.wav")
        reference = evaluation_fixtures.fixture_score(name)
        cases.append(run_case(name, working, reference["duration_ms"], case_dir,
                              _source_seed(written.reference_midi), settings, args.models, reference))
    for index, song in enumerate(args.song):
        identifier = case_id("song", index)
        case_dir = output / identifier
        ingested = ffmpeg.ingest(song, case_dir / "ingest",
                                 max_duration_ms=settings.max_duration_ms,
                                 max_source_bytes=settings.max_source_bytes,
                                 timeout=settings.ffmpeg_timeout, cancel_event=None)
        cases.append(run_case(identifier, ingested.path, ingested.duration_ms, case_dir,
                              _source_seed(song), settings, args.models))
    fixtures = cases[:len(evaluation_fixtures.FIXTURE_NAMES)]
    report = {"cases": cases, "fixtures": fixtures, "user_song_count": len(args.song)}
    if args.models and fixtures:
        report["aggregate"] = {model: evaluation.aggregate_reports([
            case["models"][model]["evaluation"] for case in fixtures]) for model in dict.fromkeys(args.models)}
    if "basic_pitch" in args.models and "mr_mt3" in args.models:
        report["default_gate"] = evaluation.automatic_default_gate(
            [case["models"]["basic_pitch"]["evaluation"] for case in fixtures],
            [case["models"]["mr_mt3"]["evaluation"] for case in fixtures])
    (output / "report.json").write_bytes(contract_json_dumps(report).encode("utf-8"))
    (output / "report.md").write_text(markdown_report(report), encoding="utf-8")
    print(output)
    print(json.dumps(report.get("aggregate", {}), allow_nan=False, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
```

`aggregate` содержит micro/macro; `default_gate` создаётся только при наличии обеих моделей. `report.json` использует `contract_json_dumps`, поэтому NaN не может попасть в отчёт. `report.md` содержит per-fixture global и aggregate per-family metrics, включая FP при undefined F1. Печатаются только output directory и aggregate metrics.

Run: `uv run --locked --directory worker pytest tests/test_evaluate_score_models.py tests/test_score_evaluation.py -q`
Expected: все fast tests PASS. Реальная model command в Task 14 обязательна; fast tests её не заменяют.

- [ ] **Step 5: Commit**

```bash
git add scripts/evaluate_score_models.py worker/karaoke_worker/score/evaluation.py worker/tests/test_evaluate_score_models.py worker/tests/test_score_evaluation.py
git commit -m "feat: add local score model evaluation runner"
```

### Task 13: Real candidate pipeline и package regression

**Files:**

- Modify: `worker/tests/test_real_pipeline.py:263-279`
- Modify: `.github/workflows/acceptance.yml:10-14,47-63,97-103`
- Modify: `docs/operations.md:266-300`

- [ ] **Step 1: Добавить failing model-specific assertions к существующему real test**

После получения `by_kind` добавить:

```python
expected_transcriber = os.environ.get("KARAOKE_ACCEPT_SCORE_TRANSCRIBER", "basic_pitch")
score_output = by_kind["transcribe_score"]["output"]
assert score_output["score_transcriber"] == expected_transcriber
if expected_transcriber == "mr_mt3":
    assert score_output["model"]["model_id"] == "mr_mt3"
    assert score_output["model"]["device"] == "cpu"
    assert len(score_output["model"]["checkpoint_sha256"]) == 64
    assert score_output["model_midi"]["kind"] == "transcriber_midi"
    assert score_output["model_midi"]["storage_key"].startswith(f"productions/{pid}/working/transcribe_score/")
else:
    assert "model_midi" not in score_output
```

Заменить текст assertion про отсутствие нот на нейтральный `Score transcription found no audible pitched note`. Обновить `edited_track`, чтобы candidate не выбирал для program-edit уже использующий целевой program:

```python
def edited_track(score: dict) -> dict:
    pitched = [t for t in score["tracks"]
               if t["kind"] == "pitched" and not t["muted"] and t["program"] != NEW_PROGRAM]
    assert pitched, "No audible pitched track can demonstrate a GM program edit"
    return next((t for t in pitched if t["name"] == "Other"), None) or max(pitched, key=lambda t: len(t["notes"]))
``` Не ослаблять `detected >= 1`, package hashes, MIDI edits, preview audio и `final.mp4` source-audio separation.

- [ ] **Step 2: Подтвердить, что текущий baseline ломает новый contract assertion**

Run against the rebuilt baseline stack with its existing admin/SoundFont environment: `KARAOKE_ACCEPT_URL=http://127.0.0.1:18080 KARAOKE_ACCEPT_SCORE_TRANSCRIBER=basic_pitch uv run --locked --directory worker pytest tests/test_real_pipeline.py -m slow -q -s`
Expected: FAIL на отсутствующем `score_transcriber`, если stack ещё не пересобран; после rebuild из Task 10 baseline PASS. Не запускать candidate до явной настройки isolated stack.

- [ ] **Step 3: Добавить manual workflow input, не меняя scheduled default**

```yaml
workflow_dispatch:
  inputs:
    score_transcriber:
      description: Score model for this isolated acceptance run
      type: choice
      options: [basic_pitch, mr_mt3]
      default: basic_pitch
```

В generated `accept.env` добавить `KARAOKE_SCORE_TRANSCRIBER=${{ inputs.score_transcriber || 'basic_pitch' }}`; в real CPU test env добавить `KARAOKE_ACCEPT_SCORE_TRANSCRIBER` с тем же expression. Scheduled runs остаются baseline до default gate.

- [ ] **Step 4: Запустить baseline и candidate на isolated stacks**

Baseline: существующие `test_recovery_real.py`, `test_real_pipeline.py` и browser `npm run test:e2e:real`. Candidate: новый isolated Compose project, `KARAOKE_SCORE_TRANSCRIBER=mr_mt3`, тот же SoundFont и `KARAOKE_ACCEPT_SCORE_TRANSCRIBER=mr_mt3`; выполнить как минимум полный `test_real_cpu_pipeline_to_published_package[ru-audio.wav]` от upload до preview/publication/playback. Для browser candidate после смены default запустить все 7 tests.

Expected candidate: `needs_editing`; score/MusicXML валидны; raw MIDI есть только среди working assets; после чтения manifest выполняется `assert "mr_mt3.mid" not in {Path(f["path"]).name for f in manifest["files"]}`; manifest содержит ровно прежние 9 package paths; hashes/sizes совпадают; `final.mp4` содержит H.264+AAC и не коррелирует с оригинальной аудиодорожкой; preview и publication PASS. Recovery/package Go integration tests также PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/tests/test_real_pipeline.py .github/workflows/acceptance.yml docs/operations.md
git commit -m "test: cover the real MR-MT3 candidate pipeline"
```

### Task 14: Synthetic A/B, пользовательские песни, default decision и полный regression

**Files:**

- Modify: `docs/operations.md:123-140,197-213,426-439`
- Create: `docs/score-evaluation.md`
- Modify only if every gate passes: `internal/config/config.go`, `internal/config/config_test.go`, `deploy/docker-compose.yml`
- Outputs only locally: `.data/score-evaluation/`

- [ ] **Step 1: Воспроизвести synthetic baseline/candidate report**

Run on Linux CPU:

```bash
uv run --locked --directory worker python ../scripts/evaluate_score_models.py \
  --soundfont "$KARAOKE_EVAL_SOUNDFONT" \
  --models basic_pitch mr_mt3
```

Expected: обе модели обрабатывают обе fixtures; `report.json` содержит per-fixture/global/family onset и onset+offset metrics, micro/macro, missing/extra/octave counts, wall time и candidate peak RSS; `report.md` читается без внешних assets. Exit nonzero и failed gate при model/network/integrity/output error; никакого hidden Basic Pitch fallback.

- [ ] **Step 2: Провести локальный A/B на песнях пользователя**

Пользователь передаёт локальные пути во время execution; например, с уже заданным `KARAOKE_EVAL_SONG` runner вызывается с `--song "$KARAOKE_EVAL_SONG"`; дополнительные песни передаются повторными `--song`. Не копировать песни в tracked tree и не называть их в committed docs. На одинаковых фрагментах проверить missing/extra notes, bass octaves, kick/snare/hi-hat, instrument assignment и FluidSynth preview. Записать checklist и observations только в output directory текущего run. Публичные packages не создавать.

Если пользовательские песни не предоставлены, `manual_ab_confirmed` остаётся false и default обязан остаться `basic_pitch`; это задокументированный незавершённый gate, а не failed implementation.

- [ ] **Step 3: Записать эксплуатацию и решение без пользовательских данных**

`docs/operations.md`: добавить `KARAOKE_SCORE_TRANSCRIBER` (`basic_pitch` default, `mr_mt3` experimental), `KARAOKE_MR_MT3_TIMEOUT_S` 7200, checkpoint `/models/mr-mt3/<sha256>/mt3.pth`, prefetch через:

```sh
docker compose -f deploy/docker-compose.yml run --rm worker python -c \
  "from pathlib import Path; from karaoke_worker.adapters.mr_mt3 import ensure_checkpoint; print(ensure_checkpoint(Path('/models/mr-mt3')))"
```

Описать first-download network requirement, retryable `model_download_failed`, deterministic `model_integrity`, удаление повреждённого cache entry адаптером, отсутствие automatic fallback, new upload для смены модели и rollback через `KARAOKE_SCORE_TRANSCRIBER=basic_pitch` для новых pipelines.

`docs/score-evaluation.md` должен содержать точную команду, metric definitions, gates и текст: текущий default меняется только если synthetic micro gain ≥5 points, каждое reference family теряет ≤2 points, ручной A/B подтверждён, licenses/build/slow regressions подтверждены. Ссылаться на локальный ignored report по относительному `.data/score-evaluation/` пути, не копировать пользовательские названия/наблюдения. Зафиксировать фактическое решение: `basic_pitch`, пока хотя бы один gate не подтверждён.

- [ ] **Step 4: Запустить полный regression и изменить default только при доказанном gate**

```bash
go test ./...
go test ./... -tags=integration -count=1
uv run --locked --directory worker pytest -m 'not slow' --strict-markers
(cd web && npm test && npm run build)
docker compose -f deploy/docker-compose.yml config --quiet
docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .
```

Затем real recovery/package suites и candidate acceptance из Task 13. Все команды должны иметь exit 0. Если все шесть spec conditions подтверждены, изменить только defaults `SCORE_TRANSCRIBER`/`KARAOKE_SCORE_TRANSCRIBER` на `mr_mt3`, обновить config tests и повторить полный Go + browser suite с candidate. Иначе не менять defaults и зафиксировать конкретные failed/unconfirmed gates в `docs/score-evaluation.md`.

- [ ] **Step 5: Финальный diff/spec review и commit**

Проверить line-by-line против spec: full-mix candidate, vocals-only Basic Pitch, raw artifact, all GM mapping/overflow rules, deterministic model-scoped IDs, model/checkpoint reuse, immutable retry, ignored user songs/reports, no external inference API, unchanged package format. Запустить `git diff --check` и `git status --short`; media/models/.env не должны появиться в diff.

```bash
git add docs/operations.md docs/model-licenses.md docs/score-evaluation.md internal/config deploy/docker-compose.yml
git commit -m "docs: record MR-MT3 evaluation and rollout decision"
```

Если defaults не менялись, `git add internal/config deploy/docker-compose.yml` просто не добавит новых изменений; не создавать пустой commit. Если вся работа уже закоммичена, последний commit не требуется.

## Final acceptance checklist

- [ ] `SCORE_TRANSCRIBER` принимает ровно два значения; новые ingest jobs хранят выбор, retry не меняет его.
- [ ] MR-MT3 использует full mix и принудительный CPU; нет silent fallback.
- [ ] Program-preserving raw MIDI сохраняет pitched programs и channel-9 drums; raw artifact immutable.
- [ ] Mapping покрывает ≤15 sources, family collapse и 16-family overflow без потери нот; warning виден в UI через существующий job output.
- [ ] Vocal reference muted и отсутствует в MIDI render; canonical IDs включают model/checkpoint identity.
- [ ] Synthetic exact-pitch/onset+offset/octave/family/micro/macro reports воспроизводятся одной командой.
- [ ] Пользовательские песни и их отчёты остаются в ignored `.data/score-evaluation/`; нет публикации или внешних API.
- [ ] Real candidate pipeline, recovery, package hashes и source-audio exclusion проверены.
- [ ] Default остаётся Basic Pitch, пока все шесть условий spec одновременно не доказаны.
