from pathlib import Path
import tomllib

from karaoke_worker.adapters import mr_mt3


def test_candidate_identity_is_fully_pinned():
    p = mr_mt3.provenance()
    assert p["model_id"] == "mr_mt3"
    assert p["mt3_infer_commit"] == "2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"
    assert p["mr_mt3_commit"] == "826ea84a933f93cd707d11e91af711f1d19c8d79"
    assert p["checkpoint_revision"] == "7bd24c3e1dc26468a6a9354c0a4f174405c9bad8"
    assert p["checkpoint_sha256"] == "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
    assert p["device"] == "cpu"


def test_linux_audio_stack_is_locked_to_cpu_wheels():
    lock_path = Path(__file__).parents[1] / "uv.lock"
    with lock_path.open("rb") as stream:
        packages = tomllib.load(stream)["package"]
    cpu_source = {"registry": "https://download.pytorch.org/whl/cpu"}
    expected = {"torchaudio": "2.11.1+cpu", "torchvision": "0.29.2+cpu"}
    for name, version in expected.items():
        selected = [p for p in packages if p["name"] == name
                    and p["version"] == version and p["source"] == cpu_source]
        assert len(selected) == 1
        markers = selected[0].get("resolution-markers")
        if markers is not None:
            assert "sys_platform == 'linux'" in markers
