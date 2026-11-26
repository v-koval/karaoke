# Real-pipeline acceptance fixtures

The media here are **generated, never committed** (`*.wav`, `*.mp4` are
ignored by git) and regenerated before every real acceptance run.

| File | Content | Duration | Language |
|---|---|---|---|
| `ru-audio.wav` | espeak-ng voice `ru` saying «Мы поём эту песню вместе. Пусть звучит музыка.» from 1.0 s, mixed over a harmonic sine melody (C-major phrase, 0.5 s notes, fundamental + 2nd/3rd harmonics); 16-bit PCM, 44.1 kHz, mono | 7.000 s | ru |
| `en-video.mp4` | espeak-ng voice `en-us` saying "We sing this happy song together. Let the music play." over the same kind of melody, muxed with a solid-colour (`#1d4e89`) 640×360 30 fps H.264 video; AAC 128 kbit/s | 9.000 s | en |

Durations and sizes above are from the generation on 2026-11-26 with
espeak-ng 1.51 (Debian bookworm, inside the worker image) and FFmpeg 8.0
(host): `ru-audio.wav` 617,444 bytes, `en-video.mp4` 163,631 bytes. The
melody and mix are pure Python and deterministic; speech depends only on the
espeak-ng version.

## Generate

```sh
# from the repository root; espeak-ng runs inside the worker image (no host install)
docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .
python scripts/generate_fixtures.py                # writes web/e2e/fixtures/{ru-audio.wav,en-video.mp4}
python scripts/generate_fixtures.py --espeak /usr/bin/espeak-ng   # or a locally installed espeak-ng
```

Options: `--out DIR`, `--espeak PATH`, `--espeak-image IMAGE` (default
`karaoke-worker:local`, env `KARAOKE_ESPEAK_IMAGE`), `--ffmpeg PATH` (env
`FFMPEG`; needs libx264 and AAC). The script prints each file's language,
text, duration and size.

## License

Project-generated for this repository: no recording, voice bank sample or
commercial media is used. The fixtures are dedicated to the public domain
under **CC0 1.0** (https://creativecommons.org/publicdomain/zero/1.0/).
