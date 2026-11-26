# Real-pipeline acceptance fixtures

The media here are **generated, never committed** (`*.wav`, `*.mp4` are
ignored by git) and regenerated before every real acceptance run.

| File | Content | Duration | Language |
|---|---|---|---|
| `ru-audio.wav` | espeak-ng voice `ru` saying «Мы поём эту песню вместе. Пусть звучит музыка.» from 1.0 s, mixed by FFmpeg over a harmonic sine melody written with Python `wave`/`math` (C-major phrase, 0.5 s notes, fundamental + 2nd/3rd harmonics); 16-bit PCM, 44.1 kHz, mono | 7.000 s | ru |
| `en-video.mp4` | espeak-ng voice `en-us` saying "We sing this happy song together. Let the music play." over the same kind of melody, muxed with a solid-colour (`#1d4e89`) 640×360 30 fps H.264 video; AAC 128 kbit/s | 9.000 s | en |

Generation steps: the melody is written with Python `wave`/`math` (whole 2 s
bars covering the speech, plus 1 s); espeak-ng (`-s 130 -p 55 -a 180`)
speaks the text; FFmpeg resamples the speech to 44.1 kHz mono, scales it to a
0.6 peak, delays it by 1 s and sums it into the melody
(`amix=inputs=2:duration=first:normalize=0`, `-bitexact`, 16-bit PCM); for the
MP4 FFmpeg muxes that mix (AAC 128 kbit/s) with a generated colour video
(libx264, yuv420p).

Generated on 2026-11-26 with espeak-ng 1.51 (Debian bookworm, inside the
worker image) and FFmpeg 8.0.1 (host): `ru-audio.wav` 617,444 bytes,
SHA-256 `b494d1f514161f14e2aca0677830a52b9fcde2206e9d1158598cda525f1a80d9`
(bit-identical on regeneration); `en-video.mp4` 161,889 bytes. The WAV is
deterministic for a given espeak-ng and FFmpeg version; the MP4 additionally
depends on the x264/AAC encoder build.

## Generate

```sh
# from the repository root; espeak-ng runs inside the worker image (no host install)
docker build -f deploy/worker.Dockerfile -t karaoke-worker:local .
python scripts/generate_fixtures.py                # writes web/e2e/fixtures/{ru-audio.wav,en-video.mp4}
python scripts/generate_fixtures.py --espeak /usr/bin/espeak-ng   # or a locally installed espeak-ng
python scripts/generate_fixtures.py --container                   # force the container even if espeak-ng is installed
```

The container fallback mounts nothing: the text goes to `docker run -i` on
stdin and the WAV comes back on stdout (written first to the container's own
`/tmp`), so it works for the image's non-root user and for private (0700)
host temp directories on Linux.

Options: `--out DIR`, `--espeak PATH`, `--container`, `--espeak-image IMAGE` (default
`karaoke-worker:local`, env `KARAOKE_ESPEAK_IMAGE`), `--ffmpeg PATH` (env
`FFMPEG`; needs libx264 and AAC). The script prints each file's language,
text, duration and size.

## License

Project-generated for this repository: no recording, voice bank sample or
commercial media is used. The fixtures are dedicated to the public domain
under **CC0 1.0** (https://creativecommons.org/publicdomain/zero/1.0/).
