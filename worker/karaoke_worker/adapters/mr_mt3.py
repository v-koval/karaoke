"""Pinned MR-MT3 model identity and installed-package provenance."""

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
