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
    with pytest.raises(StageError, match="nine package files"):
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


V2_STEMS = {
    name: {
        "kind": f"stem_{name}",
        "storage_key": f"productions/{PKG}/working/separate/{'12' * 32}/{name}.wav",
        "mime": "audio/wav",
        "size_bytes": 100 + index,
        "sha256": hashlib.sha256(name.encode()).hexdigest(),
    }
    for index, name in enumerate(("drums", "bass", "other"))
}


def valid_manifest_v2() -> dict:
    return {
        "format_version": 2,
        "package_id": PKG,
        "revision_id": REV,
        "title": "T",
        "artist": "",
        "language": "en",
        "duration_ms": 1,
        "accompaniment": {
            "mode": "demucs_no_vocals",
            "demucs_model": "htdemucs",
            "mix_version": "demucs-no-vocals-f32sum-alimiter-1db-v1",
            "stems": {
                name: {"sha256": descriptor["sha256"], "size_bytes": descriptor["size_bytes"]}
                for name, descriptor in V2_STEMS.items()
            },
        },
        "renderer_versions": {"ffmpeg": "6", "worker_format": "2", "mix": "mix-v1"},
        "files": [{"path": path, "mime": mime, "size_bytes": 0, "sha256": SHA}
                  for path, mime in mf.PACKAGE_FILES.items()],
    }


def build_v2(root: Path, **over) -> dict:
    kw = {
        "package_id": PKG,
        "revision_id": REV,
        "title": "Песня",
        "artist": "",
        "language": "ru",
        "duration_ms": 5000,
        "demucs_model": "htdemucs",
        "mix_version": "demucs-no-vocals-f32sum-alimiter-1db-v1",
        "stems": copy.deepcopy(V2_STEMS),
        "renderer_versions": {"ffmpeg": "6.1", "worker_format": "2", "mix": "mix-v1", "worker": "1.2.3"},
        "root": root,
    }
    kw.update(over)
    return mf.build_manifest_v2(**kw)


def test_manifest_v2_schema_is_registered_and_draft_2020_12():
    schema = json.loads((ROOT / "manifest_v2.schema.json").read_text(encoding="utf-8"))
    Draft202012Validator.check_schema(schema)
    assert schema["$schema"] == "https://json-schema.org/draft/2020-12/schema"
    assert validator_for(schema, default=None) is Draft202012Validator
    validate_contract("manifest_v2", valid_manifest_v2())


def test_build_manifest_v2_lists_exact_files_and_whitelists_public_stems(tmp_path):
    sample_files(tmp_path)
    m = build_v2(tmp_path)

    validate_contract("manifest_v2", m)
    mf.validate_manifest(m)
    mf.verify_files(m, tmp_path)
    assert set(m) == {
        "format_version", "package_id", "revision_id", "title", "artist", "language", "duration_ms",
        "accompaniment", "renderer_versions", "files",
    }
    assert m["format_version"] == 2
    assert [entry["path"] for entry in m["files"]] == list(mf.PACKAGE_FILES)
    assert len(m["files"]) == 9 and "manifest.json" not in {entry["path"] for entry in m["files"]}
    assert m["accompaniment"]["mode"] == "demucs_no_vocals"
    assert m["accompaniment"]["demucs_model"] == "htdemucs"
    assert list(m["accompaniment"]["stems"]) == ["drums", "bass", "other"]
    for name, public in m["accompaniment"]["stems"].items():
        assert public == {"sha256": V2_STEMS[name]["sha256"], "size_bytes": V2_STEMS[name]["size_bytes"]}
        assert set(public) == {"sha256", "size_bytes"}
    assert "soundfont" not in m and "vocals" not in m["accompaniment"]["stems"]
    serialized = json.dumps(m["accompaniment"])
    assert "storage_key" not in serialized and '"kind"' not in serialized and '"mime"' not in serialized
    assert "fluidsynth" not in m["renderer_versions"]


@pytest.mark.parametrize("mutate", [
    lambda m: m.update(extra=1),
    lambda m: m.update(package_id=PKG.upper()),
    lambda m: m.update(language="de"),
    lambda m: m.update(duration_ms=0),
    lambda m: m.update(soundfont={"id": SF, "version": "1", "sha256": SHA}),
    lambda m: m["accompaniment"].update(mode="synth"),
    lambda m: m["accompaniment"].update(demucs_model=""),
    lambda m: m["accompaniment"].update(mix_version="other"),
    lambda m: m["accompaniment"]["stems"].pop("other"),
    lambda m: m["accompaniment"]["stems"].update(vocals={"sha256": SHA, "size_bytes": 1}),
    lambda m: m["accompaniment"]["stems"]["drums"].update(sha256="AB" * 32),
    lambda m: m["accompaniment"]["stems"]["drums"].update(size_bytes=0),
    lambda m: m["accompaniment"]["stems"]["drums"].update(storage_key="private/key"),
    lambda m: m["accompaniment"]["stems"]["drums"].update(kind="stem_drums"),
    lambda m: m["accompaniment"]["stems"]["drums"].update(mime="audio/wav"),
    lambda m: m["renderer_versions"].update(ffmpeg=6),
    lambda m: m["renderer_versions"].pop("mix"),
    lambda m: m["files"][0].update(sha256="AB" * 32),
    lambda m: m["files"][0].update(size_bytes=-1),
    lambda m: m["files"][0].update(extra=1),
    lambda m: m["files"].pop(),
    lambda m: m.update(title=""),
])
def test_manifest_v2_schema_rejects_invalid_contract_and_provenance(mutate):
    m = valid_manifest_v2()
    validate_contract("manifest_v2", m)
    mutate(m)
    with pytest.raises(ValueError, match="manifest_v2 contract"):
        validate_contract("manifest_v2", m)


@pytest.mark.parametrize("spelling", ["1.0", "1e0"])
def test_validate_manifest_accepts_integral_json_v1_format_versions(spelling):
    payload = json.dumps(valid_manifest()).replace('"format_version": 1', f'"format_version": {spelling}', 1)
    m = json.loads(payload)
    assert isinstance(m["format_version"], float)
    mf.validate_manifest(m)
    validate_contract("manifest", m)
    assert len(m["files"]) == 9


@pytest.mark.parametrize("spelling", ["2.0", "2e0"])
def test_validate_manifest_accepts_integral_json_v2_format_versions(spelling):
    payload = json.dumps(valid_manifest_v2()).replace('"format_version": 2', f'"format_version": {spelling}', 1)
    m = json.loads(payload)
    assert isinstance(m["format_version"], float)
    mf.validate_manifest(m)
    validate_contract("manifest_v2", m)
    assert len(m["files"]) == 9


@pytest.mark.parametrize("version", [
    ..., None, 0, 1.5, 2.5, json.loads("1.0000000000000002"), json.loads("1.9999999999999998"),
    3, True, False, "1", "2", "v2", json.loads("NaN"), json.loads("Infinity"), json.loads("-Infinity"),
    10 ** 1000,
])
def test_validate_manifest_rejects_missing_null_nonintegral_unknown_and_nonfinite_versions(version):
    m = valid_manifest_v2()
    if version is ...:
        m.pop("format_version")
    else:
        m["format_version"] = version
    with pytest.raises(StageError) as error:
        mf.validate_manifest(m)
    assert (error.value.code, error.value.retryable) == ("invalid_package", False)


def test_validate_manifest_dispatches_v1_and_v2_to_their_own_schemas():
    mf.validate_manifest(valid_manifest())
    mf.validate_manifest(valid_manifest_v2())
    v2_with_v1_provenance = valid_manifest_v2()
    v2_with_v1_provenance["soundfont"] = {"id": SF, "version": "1", "sha256": SHA}
    with pytest.raises(StageError, match="manifest_v2 contract"):
        mf.validate_manifest(v2_with_v1_provenance)
    v1_with_v2_version = valid_manifest()
    v1_with_v2_version["format_version"] = 2
    with pytest.raises(StageError, match="manifest_v2 contract"):
        mf.validate_manifest(v1_with_v2_version)


def test_manifest_v2_shared_validation_rejects_wrong_file_set_and_mime():
    duplicate = valid_manifest_v2()
    duplicate["files"][1]["path"] = "cover.jpg"
    with pytest.raises(StageError, match="nine package files"):
        mf.validate_manifest(duplicate)
    wrong_mime = valid_manifest_v2()
    wrong_mime["files"][0]["mime"] = "image/png"
    with pytest.raises(StageError, match="MIME"):
        mf.validate_manifest(wrong_mime)


def test_manifest_v2_shared_verification_detects_hash_size_and_missing_files(tmp_path):
    sample_files(tmp_path)
    m = build_v2(tmp_path)
    (tmp_path / "lyrics" / "cues.vtt").write_bytes(b"changed")
    with pytest.raises(StageError, match="lyrics/cues.vtt"):
        mf.verify_files(m, tmp_path)

    (tmp_path / "video" / "final.mp4").unlink()
    with pytest.raises(StageError, match="video/final.mp4"):
        mf.verify_files(m, tmp_path)


def test_manifest_v2_lists_piano_and_guitar_when_present(tmp_path):
    sample_files(tmp_path)
    stems = {
        name: {"sha256": hashlib.sha256(name.encode()).hexdigest(), "size_bytes": 10}
        for name in ("drums", "bass", "other", "piano", "guitar")
    }
    m = build_v2(tmp_path, demucs_model="htdemucs_6s", stems=stems)
    validate_contract("manifest_v2", m)
    assert sorted(m["accompaniment"]["stems"]) == ["bass", "drums", "guitar", "other", "piano"]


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
                          soundfont={"id": SF, "version": "3.1", "sha256": SHA},
                          renderer_versions={"fluidsynth": "1", "ffmpeg": "1", "worker_format": "1"}, root=tmp_path)
    mf.validate_manifest(m)  # core + one optional is valid
    bad = dict(m, files=m["files"] + [dict(m["files"][0], path="extra.bin")])
    with pytest.raises(StageError):
        mf.validate_manifest(bad)
    missing = dict(m, files=[f for f in m["files"] if f["path"] != "cover.jpg"])
    with pytest.raises(StageError):
        mf.validate_manifest(missing)
