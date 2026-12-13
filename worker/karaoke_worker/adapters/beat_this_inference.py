"""Isolated real-model process for Beat This!; never import this module from fast unit tests."""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("checkpoint", type=Path)
    parser.add_argument("audio", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args(argv)
    from beat_this.inference import File2Beats

    file2beats = File2Beats(checkpoint_path=str(args.checkpoint), device="cpu", dbn=False)
    beats, downbeats = file2beats(str(args.audio))
    payload = {"beats": [float(x) for x in beats], "downbeats": [float(x) for x in downbeats]}
    partial = args.output.with_suffix(".partial")
    partial.write_text(json.dumps(payload), encoding="utf-8")
    os.replace(partial, args.output)


if __name__ == "__main__":
    main()
