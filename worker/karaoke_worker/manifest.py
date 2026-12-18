"""Package manifests (contracts ``manifest`` v1 and ``manifest_v2`` v2).

A package is ``manifest.json`` plus the nine required files of
:data:`PACKAGE_FILES` and any of :data:`OPTIONAL_PACKAGE_FILES` under
``packages/{production}/{package_id}/``. The manifest lists every file except itself (no self-referential hash) with its
relative path, MIME type, size and lowercase SHA-256, so the API can re-verify
every object independently of the worker. V1 records SoundFont synthesis
provenance; v2 records only public Demucs no-vocals accompaniment provenance.
"""

from __future__ import annotations

import hashlib
import math
import re
from pathlib import Path
from typing import Any, Mapping

from .adapters.base import StageError
from .contracts import contract_json_dumps, validate_contract
from .separated import stem_set

FORMAT_VERSION = 1
MANIFEST_NAME = "manifest.json"

# Every non-manifest package file, in manifest order, with its MIME type.
PACKAGE_FILES: dict[str, str] = {
    "cover.jpg": "image/jpeg",
    "audio/accompaniment.flac": "audio/flac",
    "audio/accompaniment.m4a": "audio/mp4",
    "video/final.mp4": "video/mp4",
    "score/score.mid": "audio/midi",
    "score/score.musicxml": "application/vnd.recordare.musicxml+xml",
    "lyrics/cues.vtt": "text/vtt",
    "lyrics/words.json": "application/json",
    "visualizer.json": "application/json",
}

# Files a package may additionally carry (packages rendered since 2026-12-19).
OPTIONAL_PACKAGE_FILES: dict[str, str] = {
    "audio/original.m4a": "audio/mp4",
    "visualizer/waves.json": "application/json",
}
ALL_PACKAGE_FILES: dict[str, str] = {**PACKAGE_FILES, **OPTIONAL_PACKAGE_FILES}

_SEGMENT = re.compile(r"^[^/\\\x00-\x1f]+$")


def _invalid(message: str) -> StageError:
    return StageError("invalid_package", message, False)


def is_safe_path(path: Any) -> bool:
    """A relative ``/``-separated path without empty, ``.`` or ``..`` segments or backslashes."""
    if not isinstance(path, str) or not path or len(path) > 255:
        return False
    return all(_SEGMENT.match(seg) and seg not in (".", "..") for seg in path.split("/"))


def file_digest(path: Path) -> tuple[str, int]:
    digest, size = hashlib.sha256(), 0
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            digest.update(chunk)
            size += len(chunk)
    return digest.hexdigest(), size


def _local(root: Path, path: str) -> Path:
    if not is_safe_path(path):
        raise _invalid(f"unsafe package path {path!r}")
    return Path(root).joinpath(*path.split("/"))


def file_entry(root: Path, path: str) -> dict:
    local = _local(root, path)
    if not local.is_file():
        raise _invalid(f"package file {path} is missing")
    sha, size = file_digest(local)
    return {"path": path, "mime": ALL_PACKAGE_FILES[path], "size_bytes": size, "sha256": sha}


def package_file_entries(root: Path) -> list[dict]:
    """Entries of the nine required files, then of each optional file present under ``root``."""
    entries = [file_entry(root, path) for path in PACKAGE_FILES]
    entries += [file_entry(root, path) for path in OPTIONAL_PACKAGE_FILES if _local(root, path).is_file()]
    return entries


def validate_manifest(manifest: Mapping[str, Any]) -> None:
    """Dispatch to the exact versioned schema, then enforce the shared file set."""
    version = manifest.get("format_version")
    if (isinstance(version, bool) or not isinstance(version, (int, float))
            or (isinstance(version, float) and not math.isfinite(version)) or version not in (1, 2)):
        raise _invalid("manifest format_version must be exactly 1 or 2")
    contract = "manifest" if version == 1 else "manifest_v2"
    try:
        validate_contract(contract, dict(manifest))
    except ValueError as exc:
        raise _invalid(str(exc)) from None
    paths = [f["path"] for f in manifest["files"]]
    if len(set(paths)) != len(paths) or not set(PACKAGE_FILES) <= set(paths) or not set(paths) <= set(ALL_PACKAGE_FILES):
        raise _invalid("manifest files must list the nine package files and only known optional files")
    for f in manifest["files"]:
        if not is_safe_path(f["path"]) or f["mime"] != ALL_PACKAGE_FILES[f["path"]]:
            raise _invalid(f"package file {f['path']} has an unexpected path or MIME type")


def build_manifest(*, package_id: str, revision_id: str, title: str, artist: str, language: str, duration_ms: int,
                   soundfont: Mapping[str, str], renderer_versions: Mapping[str, str], root: Path) -> dict:
    manifest = {
        "format_version": FORMAT_VERSION,
        "package_id": package_id,
        "revision_id": revision_id,
        "title": title,
        "artist": artist,
        "language": language,
        "duration_ms": duration_ms,
        "soundfont": {"id": soundfont["id"], "version": soundfont["version"], "sha256": soundfont["sha256"]},
        "renderer_versions": dict(renderer_versions),
        "files": package_file_entries(root),
    }
    validate_manifest(manifest)
    return manifest


def build_manifest_v2(*, package_id: str, revision_id: str, title: str, artist: str,
                      language: str, duration_ms: int, demucs_model: str, mix_version: str,
                      stems: Mapping[str, Mapping[str, Any]], renderer_versions: Mapping[str, str],
                      root: Path) -> dict:
    """Build a v2 manifest without exposing private stem storage descriptors."""
    names = stem_set(stems)
    if names is None:
        raise StageError("invalid_input", "The manifest needs drums, bass and other, optionally with both piano and guitar", False)
    public_stems = {
        name: {"sha256": stems[name]["sha256"], "size_bytes": stems[name]["size_bytes"]}
        for name in names
    }
    body = {
        "format_version": 2,
        "package_id": package_id,
        "revision_id": revision_id,
        "title": title,
        "artist": artist,
        "language": language,
        "duration_ms": duration_ms,
        "accompaniment": {
            "mode": "demucs_no_vocals",
            "demucs_model": demucs_model,
            "mix_version": mix_version,
            "stems": public_stems,
        },
        "renderer_versions": dict(renderer_versions),
        "files": package_file_entries(root),
    }
    validate_manifest(body)
    return body


def verify_files(manifest: Mapping[str, Any], root: Path) -> None:
    """Every listed file exists locally with exactly the recorded size and SHA-256."""
    validate_manifest(manifest)
    for f in manifest["files"]:
        local = _local(root, f["path"])
        if not local.is_file():
            raise _invalid(f"package file {f['path']} is missing")
        if file_digest(local) != (f["sha256"], f["size_bytes"]):
            raise _invalid(f"package file {f['path']} does not match its recorded size and SHA-256")


def write_manifest(manifest: Mapping[str, Any], path: Path) -> Path:
    """UTF-8 JSON without NaN/Infinity (ValueError)."""
    path = Path(path)
    path.write_bytes(contract_json_dumps(manifest).encode("utf-8"))
    return path
