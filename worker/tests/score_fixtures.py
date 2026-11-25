"""Small canonical score documents shared by the score export tests."""

import copy
import uuid

NS = uuid.UUID("3f1d1c56-6c55-4a43-8c8a-0d1b2a9e6f10")


def uid(name: str) -> str:
    return str(uuid.uuid5(NS, name))


def note(name, pitch, start_ms, duration_ms, velocity=90):
    return {"id": uid(name), "pitch": pitch, "start_ms": start_ms, "duration_ms": duration_ms, "velocity": velocity}


def track(name, notes, *, kind="pitched", channel=0, program=0, volume=100, pan=64, muted=False):
    return {"id": uid("track-" + name), "name": name, "kind": kind, "channel": channel, "program": program,
            "volume": volume, "pan": pan, "muted": muted, "notes": notes}


def sample_score():
    """Bass, piano, drums (channel 9) and a muted vocal reference; two tempos."""
    return copy.deepcopy({
        "schema_version": 1,
        "duration_ms": 4000,
        "ppq": 480,
        "tempos": [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 2000, "bpm": 60.0}],
        "tracks": [
            track("Bass", [note("b1", 40, 0, 500, 100), note("b2", 43, 500, 500, 80), note("b3", 45, 2000, 1000, 70)],
                  channel=0, program=33, volume=110, pan=40),
            # b4 ends exactly where b5 starts with the same pitch: note-off must come first.
            track("Keys", [note("k1", 60, 0, 250, 64), note("k2", 60, 250, 250, 65), note("k3", 64, 0, 1000, 50),
                           note("k4", 67, 2500, 500, 1)],
                  channel=1, program=0, volume=90, pan=90),
            track("Drums", [note("d1", 36, 0, 80, 127), note("d2", 38, 500, 80, 100)],
                  kind="drums", channel=9, program=0, volume=120, pan=64),
            track("Vocals reference", [note("v1", 72, 0, 1000, 90), note("v2", 74, 1000, 1000, 90)],
                  channel=2, program=53, muted=True),
        ],
    })
