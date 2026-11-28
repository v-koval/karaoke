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
        pytest.fail("KARAOKE_EVAL_SOUNDFONT and KARAOKE_EVAL_MODEL_CACHE are required")
    fixture = evaluation_fixtures.write_fixture("overlapping_ranges", tmp_path / "fixture")
    wav = evaluation_fixtures.render_mix(fixture.reference_midi, soundfont, tmp_path / "working.wav")
    result = mr_mt3.transcribe(wav, tmp_path / "out", Path(cache), timeout=7200)
    mid = mido.MidiFile(result.midi)
    programs = {m.program for track in mid.tracks for m in track if m.type == "program_change"}
    channels = {m.channel for track in mid.tracks for m in track if m.type == "note_on"}
    assert 0 in programs and 33 in programs and 9 in channels
    assert result.metadata["device"] == "cpu" and result.metadata["elapsed_ms"] > 0
    assert result.metadata["checkpoint_sha256"] == mr_mt3.CHECKPOINT_SHA256
