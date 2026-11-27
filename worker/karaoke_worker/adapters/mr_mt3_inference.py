"""Isolated real-model process; never import this module from fast unit tests."""
from __future__ import annotations

import argparse
import json
import os
from pathlib import Path


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("audio", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("checkpoint", type=Path)
    parser.add_argument("metadata", type=Path)
    args = parser.parse_args(argv)
    import librosa
    import mido
    from mt3_infer.adapters import vocab_utils
    from mt3_infer.adapters.mr_mt3 import MRMT3Adapter
    from karaoke_worker.score import model_midi

    class ProgramPreservingMRMT3(MRMT3Adapter):
        def decode(self, outputs):
            sequence, invalid, dropped = model_midi.decode_note_sequence(
                outputs, self.codec, vocab_utils.decode_and_combine_predictions)
            self.decode_stats = (invalid, dropped)
            import io
            return mido.MidiFile(file=io.BytesIO(model_midi.note_sequence_to_midi_bytes(sequence)))

    audio, sr = librosa.load(args.audio, sr=16000, mono=True)
    model = ProgramPreservingMRMT3()
    model.load_model(str(args.checkpoint), device="cpu")
    midi = model.transcribe(audio, sr=16000)
    partial = args.output.with_suffix(".partial.mid")
    midi.save(partial)
    mido.MidiFile(partial)
    os.replace(partial, args.output)
    invalid, dropped = getattr(model, "decode_stats", (0, 0))
    try:
        import resource
        peak = max(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,
                   resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss) * 1024
    except (ImportError, AttributeError):
        peak = None
    args.metadata.write_text(json.dumps({"invalid_events": invalid, "dropped_events": dropped,
                                         "peak_rss_bytes": peak}, allow_nan=False), encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
