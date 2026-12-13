"""Strict separated-stem snapshots and the canonical no-vocals PCM mix.

The input parser accepts only the server-produced snapshot for the exact
accompaniment stems: drums, bass and other (plus piano and guitar from six-stem
models). The mixer never opens a vocals or full-source input; its
complete filter graph is versioned by :data:`MIX_VERSION`. That version names
the algorithm (unity-weight sum of every non-vocal stem, then the limiter); the
graph itself is built per stem set, with three or five inputs.
"""

from __future__ import annotations

import re
import threading
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Mapping

from .adapters import demucs, ffmpeg
from .adapters.base import StageError, run_bounded
from .package import frames_for

BASE_STEMS = ("drums", "bass", "other")
EXTRA_STEMS = ("piano", "guitar")
STEM_NAMES = BASE_STEMS  # the stems every separation has
STEM_SETS = (BASE_STEMS, BASE_STEMS + EXTRA_STEMS)
MIX_VERSION = "demucs-no-vocals-f32sum-alimiter-1db-v1"
LIMITER_CEILING = 0.8912509381337456

_HEX64 = re.compile(r"^[0-9a-f]{64}$")
_DESCRIPTOR_FIELDS = {"kind", "storage_key", "mime", "size_bytes", "sha256"}


def stem_set(names) -> tuple[str, ...] | None:
    """The canonical stem order for exactly these names, or None."""
    wanted = set(names)
    return next((s for s in STEM_SETS if set(s) == wanted), None)


@dataclass(frozen=True)
class StemDescriptor:
    name: str
    storage_key: str
    sha256: str
    size_bytes: int


@dataclass(frozen=True)
class SeparatedSpec:
    source_sha256: str
    demucs_model: str
    mix_version: str
    stems: tuple[StemDescriptor, ...]


def _invalid(message: str) -> StageError:
    return StageError("invalid_input", message, False)


def _hex64(value: Any) -> bool:
    return isinstance(value, str) and _HEX64.fullmatch(value) is not None


def accompaniment_mode(job_input: Mapping[str, Any]) -> str:
    mode = job_input.get("accompaniment_mode", "synth")
    if mode not in ("synth", "demucs_no_vocals"):
        raise StageError("invalid_input", "Unknown accompaniment mode", False)
    return mode


def parse_separated_input(job_input: Mapping[str, Any], *, production_id: str) -> SeparatedSpec:
    """Validate and copy an exact server snapshot in canonical stem order."""
    if accompaniment_mode(job_input) != "demucs_no_vocals":
        raise _invalid("The separated mixer requires demucs_no_vocals accompaniment")
    if any(isinstance(key, str) and key.casefold() in ("soundfont", "vocals") for key in job_input):
        raise _invalid("Separated accompaniment must not contain a SoundFont or vocals")
    source_sha256 = job_input.get("source_sha256")
    demucs_model = job_input.get("demucs_model")
    if not _hex64(source_sha256):
        raise _invalid("Separated accompaniment needs a lowercase SHA-256 source identity")
    if "source" in job_input:
        source = job_input["source"]
        if not isinstance(source, Mapping) or not _hex64(source.get("sha256")) or source["sha256"] != source_sha256:
            raise _invalid("The package source identity does not match the separated accompaniment")
    if not isinstance(demucs_model, str) or not demucs_model:
        raise _invalid("Separated accompaniment needs a nonempty Demucs model")
    if job_input.get("mix_version") != MIX_VERSION:
        raise _invalid("Separated accompaniment has an unsupported mix version")
    stems = job_input.get("stems")
    order = stem_set(stems) if isinstance(stems, Mapping) else None
    if order is None:
        raise _invalid(
            "Separated accompaniment needs exactly drums, bass and other, optionally with both piano and guitar"
        )
    if len(order) != len(demucs.stems_for(demucs_model)) - 1:  # every model stem but vocals
        raise _invalid("The separated stems do not match the stems the Demucs model produces")

    descriptors = []
    separation_input_hash = None
    for name in order:
        value = stems[name]
        if not isinstance(value, Mapping) or len(value) != len(_DESCRIPTOR_FIELDS) or set(value) != _DESCRIPTOR_FIELDS:
            raise _invalid(f"The {name} stem descriptor has missing or unexpected fields")
        expected_key = f"productions/{production_id}/working/separate/"
        storage_key = value.get("storage_key")
        if not isinstance(storage_key, str):
            raise _invalid(f"The {name} stem has no immutable storage key")
        key_parts = storage_key.split("/")
        valid_key = (
            storage_key.startswith(expected_key)
            and len(key_parts) == 6
            and _hex64(key_parts[4])
            and key_parts[5] == f"{name}.wav"
        )
        if valid_key:
            if separation_input_hash is None:
                separation_input_hash = key_parts[4]
            valid_key = key_parts[4] == separation_input_hash
        if (
            not valid_key
            or value.get("kind") != f"stem_{name}"
            or value.get("mime") != "audio/wav"
            or type(value.get("size_bytes")) is not int
            or value["size_bytes"] <= 0
            or not _hex64(value.get("sha256"))
        ):
            raise _invalid(f"The {name} stem descriptor does not match its server snapshot")
        descriptors.append(StemDescriptor(
            name=name,
            storage_key=storage_key,
            sha256=value["sha256"],
            size_bytes=value["size_bytes"],
        ))
    return SeparatedSpec(
        source_sha256=source_sha256,
        demucs_model=demucs_model,
        mix_version=MIX_VERSION,
        stems=tuple(descriptors),
    )


def mix_no_vocals(
    stems: Mapping[str, Path],
    workdir: Path,
    *,
    start_ms: int,
    duration_ms: int,
    timeout: float,
    cancel_event: threading.Event | None,
) -> Path:
    """Mix only drums, bass and other (plus piano and guitar from six-stem models) to an exact-length 44.1 kHz stereo WAV."""
    workdir = Path(workdir)
    workdir.mkdir(parents=True, exist_ok=True)
    start_frames = frames_for(start_ms)
    frames = frames_for(duration_ms)
    names = stem_set(n for n in stems if n in BASE_STEMS + EXTRA_STEMS)  # vocals and others are never mixed
    if names is None:
        raise _invalid("The mix needs drums, bass and other, optionally with both piano and guitar")
    command = ["ffmpeg", "-nostdin", "-y"]
    for name in names:
        command.extend(["-i", str(stems[name])])

    chains = [
        f"[{i}:a]aresample=44100,aformat=sample_fmts=flt:channel_layouts=stereo,"
        f"atrim=start_sample={start_frames},asetpts=PTS-STARTPTS[{name}]"
        for i, name in enumerate(names)
    ]
    labels = "".join(f"[{name}]" for name in names)
    weights = " ".join("1" for _ in names)
    chains.append(
        f"{labels}amix=inputs={len(names)}:duration=longest:dropout_transition=0:normalize=0:weights={weights},"
        f"alimiter=limit={LIMITER_CEILING}:level=false:attack=5:release=50:latency=true,"
        "aresample=44100,aformat=sample_fmts=s16:channel_layouts=stereo,"
        f"apad=whole_len={frames},atrim=end_sample={frames}[accompaniment]"
    )
    out = workdir / "accompaniment.wav"
    command.extend([
        "-filter_complex", ";".join(chains),
        "-map", "[accompaniment]",
        "-c:a", "pcm_s16le",
        str(out),
    ])
    try:
        run_bounded(command, timeout, cancel_event, failure_code="mix_failed")
        body = ffmpeg.probe(out, timeout=timeout, cancel_event=cancel_event)
    except StageError as exc:
        if exc.code not in ("mix_failed", "unsupported_media", "invalid_probe"):
            raise
        raise StageError("invalid_output", "FFmpeg could not produce a valid mixed accompaniment", False) from None
    if ffmpeg.decoded_pcm_frames(body) != frames:
        raise StageError("invalid_output", "The mixed accompaniment has an unexpected PCM sample count", False)
    return out
