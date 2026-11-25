import copy
import hashlib
import json
from pathlib import Path

import pytest
from jsonschema import Draft202012Validator
from jsonschema.validators import validator_for

from karaoke_worker import manifest as mf
from karaoke_worker.adapters.base import StageError
from karaoke_worker.contracts import validate_contract

ROOT = Path(__file__).resolve().parents[2] / "contracts"
PKG = "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d"
REV = "8b2c7048-23ef-45aa-9767-efabf17fbf55"
SF = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
SHA = "ab" * 32


def sample_files(root: Path) -> None:
    for i, path in enumerate(mf.PACKAGE_FILES):
        target = root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(f"{path}:{i}".encode())


def build(root: Path, **over) -> dict:
    kw = dict(package_id=PKG, revision_id=REV, title="Песня", artist="", language="ru", duration_ms=5000,
              soundfont={"id": SF, "version": "3.1", "sha256": SHA},
              renderer_versions={"fluidsynth": "2.3.1", "ffmpeg": "6.1", "worker_format": "1"}, root=root)
    kw.update(over)
    return mf.build_manifest(**kw)


def test_schema_is_draft_2020_12():
    schema = json.loads((ROOT / "manifest.schema.json").read_text(encoding="utf-8"))
    Draft202012Validator.check_schema(schema)
    assert schema["$schema"] == "https://json-schema.org/draft/2020-12/schema"
    assert validator_for(schema, default=None) is Draft202012Validator


def test_build_manifest_lists_exactly_the_nine_files_with_hashes(tmp_path):
    sample_files(tmp_path)
    m = build(tmp_path)
    validate_contract("manifest", m)
    assert [f["path"] for f in m["files"]] == list(mf.PACKAGE_FILES)
    assert len(m["files"]) == 9 and "manifest.json" not in {f["path"] for f in m["files"]}
    for f in m["files"]:
        data = (tmp_path / f["path"]).read_bytes()
        assert f["size_bytes"] == len(data)
        assert f["sha256"] == hashlib.sha256(data).hexdigest()
        assert f["mime"] == mf.PACKAGE_FILES[f["path"]]
        assert set(f) == {"path", "mime", "size_bytes", "sha256"}
    assert set(m) == {"format_version", "package_id", "revision_id", "title", "artist", "language", "duration_ms",
                      "soundfont", "renderer_versions", "files"}
    assert m["format_version"] == 1


def test_missing_file_is_rejected(tmp_path):
    sample_files(tmp_path)
    (tmp_path / "video" / "final.mp4").unlink()
    with pytest.raises(StageError) as err:
        build(tmp_path)
    assert err.value.code == "invalid_package" and not err.value.retryable


@pytest.mark.parametrize("path", ["../cover.jpg", "audio/../x", "/abs.jpg", "audio\\x.flac", "audio//x", "", "./cover.jpg",
                                  "audio/", "a/./b"])
def test_unsafe_paths_are_rejected(path):
    assert not mf.is_safe_path(path)
    m = valid_manifest()
    m["files"][0]["path"] = path
    with pytest.raises(ValueError):
        validate_contract("manifest", m)


@pytest.mark.parametrize("path", ["cover.jpg", "audio/accompaniment.flac", "a/.hidden", "a/..b"])
def test_safe_paths_are_accepted(path):
    assert mf.is_safe_path(path)


def valid_manifest() -> dict:
    return {"format_version": 1, "package_id": PKG, "revision_id": REV, "title": "T", "artist": "", "language": "en",
            "duration_ms": 1, "soundfont": {"id": SF, "version": "1", "sha256": SHA},
            "renderer_versions": {"fluidsynth": "2", "ffmpeg": "6", "worker_format": "1"},
            "files": [{"path": p, "mime": m, "size_bytes": 0, "sha256": SHA} for p, m in mf.PACKAGE_FILES.items()]}


@pytest.mark.parametrize("mutate", [
    lambda m: m.update(extra=1),
    lambda m: m.update(format_version=2),
    lambda m: m.update(package_id=PKG.upper()),
    lambda m: m.update(language="de"),
    lambda m: m.update(duration_ms=0),
    lambda m: m["soundfont"].update(sha256="AB" * 32),
    lambda m: m["soundfont"].update(extra="x"),
    lambda m: m["soundfont"].update(version=""),
    lambda m: m["renderer_versions"].update(ffmpeg=6),
    lambda m: m["renderer_versions"].pop("fluidsynth"),
    lambda m: m["files"][0].update(sha256="AB" * 32),
    lambda m: m["files"][0].update(size_bytes=-1),
    lambda m: m["files"][0].update(extra=1),
    lambda m: m["files"].pop(),
    lambda m: m.update(title=""),
])
def test_schema_rejects_invalid_manifests(mutate):
    m = valid_manifest()
    validate_contract("manifest", m)
    mutate(m)
    with pytest.raises(ValueError, match="manifest contract"):
        validate_contract("manifest", m)


def test_validate_rejects_wrong_file_set_and_duplicates():
    m = valid_manifest()
    m["files"][1]["path"] = "cover.jpg"
    with pytest.raises(StageError, match="exactly"):
        mf.validate_manifest(m)
    m = valid_manifest()
    m["files"][0]["path"] = "manifest.json"
    with pytest.raises(StageError):
        mf.validate_manifest(m)


def test_verify_files_detects_hash_and_size_mismatch(tmp_path):
    sample_files(tmp_path)
    m = build(tmp_path)
    mf.verify_files(m, tmp_path)
    bad = copy.deepcopy(m)
    (tmp_path / "lyrics" / "cues.vtt").write_bytes(b"changed")
    with pytest.raises(StageError, match="lyrics/cues.vtt"):
        mf.verify_files(bad, tmp_path)


def test_manifest_json_is_utf8_without_nan(tmp_path):
    sample_files(tmp_path)
    m = build(tmp_path)
    out = mf.write_manifest(m, tmp_path / "manifest.json")
    text = out.read_bytes().decode("utf-8")
    assert "Песня" in text and json.loads(text) == m
    bad = dict(m, duration_ms=float("nan"))
    with pytest.raises(ValueError):
        mf.write_manifest(bad, tmp_path / "bad.json")
