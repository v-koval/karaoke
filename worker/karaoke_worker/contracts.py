import json
import os
from functools import lru_cache
from pathlib import Path
from jsonschema import Draft202012Validator, FormatChecker

ROOT = Path(__file__).resolve().parents[2] / "contracts"
CONTRACTS_DIR_ENV = "KARAOKE_CONTRACTS_DIR"


def contracts_root() -> Path:
    """The shared JSON Schema directory: ``KARAOKE_CONTRACTS_DIR`` when set
    (installed workers, e.g. the container), else the repository's
    ``contracts/`` next to ``worker/``."""
    configured = os.environ.get(CONTRACTS_DIR_ENV)
    return Path(configured) if configured else ROOT
CONTRACT_NAMES = frozenset({"score", "lyrics", "visualizer", "manifest", "manifest_v2"})


def field_path(parts) -> str:
    """Canonical field path shared with the Go API: ``$`` root, ``.key`` for
    object members and ``[i]`` for array items, e.g. ``$.tracks[0].notes[0].start_ms``."""
    out = "$"
    for part in parts:
        out += f"[{part}]" if isinstance(part, int) else f".{part}"
    return out


def _path_key(parts) -> tuple:
    # Array indexes sort numerically and before member names, exactly like Go.
    return tuple((0, p, "") if isinstance(p, int) else (1, 0, p) for p in parts)


class ContractError(ValueError):
    """A contract violation at one canonical field path."""

    def __init__(self, contract: str, path: str, message: str):
        self.contract, self.path, self.message = contract, path, message
        super().__init__(f"{contract} contract at {path}: {message}")


@lru_cache
def validator(name: str) -> Draft202012Validator:
    if name not in CONTRACT_NAMES:
        raise ValueError(f"unknown contract: {name!r}")
    path = contracts_root() / f"{name}.schema.json"
    if not path.is_file():
        raise FileNotFoundError(f"contract schema {path} not found (set {CONTRACTS_DIR_ENV} to the contracts directory)")
    schema = json.loads(path.read_text(encoding="utf-8"))
    return Draft202012Validator(schema, format_checker=FormatChecker())


def _reject_nul(name: str, value, parts: list) -> None:
    # PostgreSQL jsonb cannot store U+0000, so it is a contract violation.
    if isinstance(value, str):
        if "\x00" in value:
            raise ContractError(name, field_path(parts), "text must not contain NUL characters")
    elif isinstance(value, dict):
        for key in sorted(value):  # same order as Go: member names sorted
            _reject_nul(name, value[key], parts + [key])
    elif isinstance(value, list):
        for index, item in enumerate(value):
            _reject_nul(name, item, parts + [index])


def validate_contract(name: str, value: dict) -> None:
    errors = sorted(validator(name).iter_errors(value), key=lambda e: _path_key(e.absolute_path))
    if errors:
        error = errors[0]
        raise ContractError(name, field_path(error.absolute_path), error.message)
    _reject_nul(name, value, [])


def contract_json_dumps(value: object) -> str:
    """Serialize contract JSON; NaN/Infinity are rejected (ValueError)."""
    return json.dumps(value, ensure_ascii=False, allow_nan=False)
