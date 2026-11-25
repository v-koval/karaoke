import json
from functools import lru_cache
from pathlib import Path
from jsonschema import Draft202012Validator, FormatChecker

ROOT = Path(__file__).resolve().parents[2] / "contracts"
CONTRACT_NAMES = frozenset({"score", "lyrics", "visualizer", "manifest"})

@lru_cache
def validator(name: str) -> Draft202012Validator:
    if name not in CONTRACT_NAMES:
        raise ValueError(f"unknown contract: {name!r}")
    schema = json.loads((ROOT / f"{name}.schema.json").read_text(encoding="utf-8"))
    return Draft202012Validator(schema, format_checker=FormatChecker())

def validate_contract(name: str, value: dict) -> None:
    errors = sorted(validator(name).iter_errors(value), key=lambda e: list(e.path))
    if errors:
        error = errors[0]
        path = ".".join(str(part) for part in error.path)
        raise ValueError(f"{name} contract at {path}: {error.message}")


def contract_json_dumps(value: object) -> str:
    """Serialize contract JSON; NaN/Infinity are rejected (ValueError)."""
    return json.dumps(value, ensure_ascii=False, allow_nan=False)
