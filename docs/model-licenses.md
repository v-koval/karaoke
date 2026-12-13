# Models, libraries, tools and media: licenses

Sources: the installed package metadata of the production worker image
(`deploy/worker.Dockerfile`, built 2026-11-26 from `worker/uv.lock`), the
Debian `copyright` files in that image, the Go module and npm package license
files, and the publishers' own notices. Code licenses, model-weight licenses
and media licenses are listed separately because they are separate works.
Where no license statement was found it says so; nothing is guessed. This is
an engineering inventory, not legal advice: check the upstream notices before
redistributing anything.

## Model weights

| Model | Used by | Where the weights come from | Weights license |
|---|---|---|---|
| Demucs `htdemucs` (default `DEMUCS_MODEL`) | `separate` | Downloaded on first use by `demucs` 4.1.0 (`demucs/hf.py`) from the Hugging Face Hub repository `adefossez/HTDemucs` (`htdemucs.yaml` + `955717e8.safetensors`, revision `cbc8a9b1a87023b7fd74e7b3412e6321c0eab003`) into `HF_HOME` (`/models/hf`, the `model-cache` volume). | **Not stated.** The model repository's card metadata declares no license, and the installed `demucs` package (MIT for the code, per its metadata; source headers say "licensed under the license found in the LICENSE file") ships no separate license for the checkpoints. Confirm with Meta's upstream notices before redistributing the weights. The weights are never part of a karaoke package. |
| Demucs `htdemucs_6s` (`DEMUCS_MODEL=htdemucs_6s`, required by `stem_ensemble`) | `separate` (six stems: vocals, drums, bass, other, piano, guitar) | Downloaded on first use by `demucs` 4.1.0 from its official source, the Hugging Face Hub repository `adefossez/HTDemucs-6s` (revision `3c5ee475be622df764938de97e4281a7b07ffa58`), into `HF_HOME` (`/models/hf`): `htdemucs_6s.yaml` (21 bytes, SHA-256 `207405151270af8fd81c2373c25d27950916682ac91dca7884a11ce13dad6f58`) and `5c90dfd2.safetensors` (54,885,744 bytes, SHA-256 `d2a1745f0744721f6b8ca5bf469b67c651ea5ed1b52998cab033b2158609d411`), recorded 2026-12-13. | **Not stated**, as for `htdemucs`: the model card metadata at that revision declares no license; the `demucs` code is MIT. The upstream Demucs repository is archived, and its documentation describes the piano stem as weak and the guitar stem as of limited quality. The weights are never part of a karaoke package. |
| Whisper `small` (production default `ASR_WHISPER_MODEL`) | `transcribe_lyrics` | CTranslate2 conversion `Systran/faster-whisper-small` from the Hugging Face Hub into `HF_HOME` (`/models/hf`). | MIT according to the model card metadata (`cardData.license: mit`, revision `536b0662742c02347bc0e980a01041f333bce120`), converted from OpenAI Whisper. |
| Whisper `tiny` (acceptance, `ASR_WHISPER_MODEL=tiny`) | `transcribe_lyrics` | `Systran/faster-whisper-tiny` from the Hugging Face Hub. | MIT according to the model card metadata (revision `d90ca5fe260221311c53c58e660288d3deb8d356`). |
| Basic Pitch ICASSP 2022 model | `transcribe_score` | Bundled inside the `basic-pitch` 0.4.0 wheel (`basic_pitch/saved_models/icassp_2022`); nothing is downloaded. | Covered by the wheel's own `LICENSE` (Apache License 2.0, Copyright 2022 Spotify AB) and `NOTICE` (Spotify AB; includes software from librosa, ISC). |
| Beat This! `final0.ckpt` | `transcribe_score` with `stem_ensemble` (beat and downbeat grid) | Official CPJKU URL `https://cloud.cp.jku.at/public.php/dav/files/7ik4RrBKTS273gp/final0.ckpt`, SHA-256 `8c328b45f59d8dd3dff219253ff6a8d6482be57d0133a29140e2febbf8eb8331`, 81,058,141 bytes (~77 MiB); downloaded once and verified into `/models/beat-this/<sha256>/final0.ckpt` (`KARAOKE_BEAT_THIS_CACHE_DIR`, the `model-cache` volume). Run by the `beat-this` 1.1.0 package on CPU without the DBN post-processor. | MIT: the upstream repository (CPJKU/beat_this) releases code and checkpoints under the MIT license; the package metadata declares `License-Expression: MIT`. |
| Drum classifier (`karaoke_worker/adapters/drum_bands.py`) | `transcribe_score` with `stem_ensemble` (drum stem) | Project code (numpy + librosa band onsets); no third-party weights, nothing is downloaded. | Project code. |
| ADTOF drum transcription | — | **Not used**: the PyTorch port has no license (checked 2026-12-12). | — |
| MR-MT3 `mt3.pth` | `transcribe_score` candidate (`mr_mt3`) | Hugging Face repository `gudgud1014/MR-MT3`, file `mt3.pth`, revision `7bd24c3e1dc26468a6a9354c0a4f174405c9bad8`, SHA-256 `b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f`. This is the base checkpoint that the `mt3-infer` registry names `mr_mt3`; no memory-retaining `exp_segmem` checkpoint is used. | The model card declares `license: mit` at the pinned revision. That model-card label is the only located grant for the weights; no separate weights license or additional grant was found. |

Model outputs (stems, lyrics drafts, score drafts) stay in the private bucket
as working assets; published packages contain only the synthesized
accompaniment, the edited score/lyrics and the visualizer.

## SoundFont (media)

| SoundFont | Status | License |
|---|---|---|
| `FluidR3_GM.sf2` (148,398,306 bytes, SHA-256 `74594e8f4250680adf590507a306655a299935343583256f3b722c48a1bc1cb0`) from Debian `fluid-soundfont-gm` 3.1-5.3 | Used for acceptance; imported by an admin; **not in git** and not in any image. | MIT ("I hereby release Fluid under the MIT license" — Frank Wen, quoted in `/usr/share/doc/fluid-soundfont-gm/copyright`; Copyright © 2000-2002, 2008 Frank Wen, © 2008 Toby Smithe). The Debian packaging itself is GPL-2+. |

Every SoundFont is stored with the `license_text` the admin enters, and each
package manifest records the SoundFont id, version and SHA-256. Only import
SoundFonts whose license allows redistribution of rendered audio.

## Background pictures and covers

Pictures found by the editor's «Найти фон» search (disabled by default,
`KARAOKE_IMAGE_SEARCH_ENABLED`) are content, not software.

- **Album covers** (Cover Art Archive, Deezer) are copyrighted. They are used
  for local, non-commercial karaoke at the operator's discretion and are not
  filtered by licence. Do not redistribute packages containing them.
- **Openverse** results are limited to licences that allow adaptation: `cc0`,
  `pdm`, `by`, `by-sa`, `by-nc`, `by-nc-sa`. The creator and licence
  («author · CC BY 2.0») are drawn at the bottom-right of `cover.jpg` and of
  the video frame, and recorded with the cover (`GET .../covers`, `source`).
  The attribution is kept when the same image bytes are picked again from
  another source. Share-alike and non-commercial conditions of the chosen
  picture apply to the package.
- **Service terms.** MusicBrainz asks for at most one request per second per
  client (the API spaces its requests by 1.1 s) and an identifying
  User-Agent; Cover Art Archive and Deezer serve public metadata and cover
  URLs without an account; Openverse applies rate limits to anonymous clients,
  so a search may fail with a temporary error when they are reached. Check the
  current terms of each service before enabling the feature.
- Found pictures are never part of git or of the images; a picked picture is
  stored as a cover asset of its production like an uploaded cover.

## Acceptance fixtures (media)

`web/e2e/fixtures/ru-audio.wav` and `en-video.mp4` are generated by
`scripts/generate_fixtures.py` (sine melody, espeak-ng speech, solid-colour
video): project-generated, dedicated to the public domain (CC0 1.0). See
`web/e2e/fixtures/README.md`. espeak-ng is GPL-3+ software; the speech audio
it synthesizes is output, not a copy of the program.

## Worker runtime (Python, from `worker/uv.lock`, Linux image)

| Package | Version | License (package metadata) |
|---|---|---|
| torch (CPU wheel, `https://download.pytorch.org/whl/cpu`) | 2.15.0+cpu | Apache-2.0 AND Apache-2.0 WITH LLVM-exception AND BSD-2-Clause AND BSD-3-Clause |
| demucs | 4.1.0 | MIT |
| faster-whisper | 1.2.1 | MIT |
| ctranslate2 | 4.9.1 | MIT |
| basic-pitch | 0.4.0 | Apache-2.0 (wheel `LICENSE`; no license field in METADATA) |
| tensorflow | 2.14.0 | Apache 2.0 |
| onnxruntime | 1.32.0 | MIT |
| librosa | 0.11.0 | ISC |
| resampy | 0.4.2 | ISC |
| pretty-midi | 0.2.11.post0 | MIT |
| mt3-infer | commit `2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4` | MIT, Copyright (c) 2025 MT3-Infer Contributors (upstream `LICENSE`). |
| MR-MT3 code vendored by mt3-infer | commit `826ea84a933f93cd707d11e91af711f1d19c8d79` | MIT, Copyright (c) 2024 Hao Hao Tan, Kin Wai Cheuk, Taemin Cho, Wei-Hsiang Liao, Yuki Mitsufuji. The extracted `contrib`/vocabulary implementation in `mt3_infer/adapters/vocab_utils.py` additionally carries the upstream Apache-2.0 notice from the MT3 Authors; `mt3_infer/models/mr_mt3/t5.py` also retains an Apache-2.0 header. |
| mido | 1.3.3 | MIT |
| music21 | 9.9.2 | BSD-3-Clause |
| numpy | 1.26.4 | BSD (classifier) |
| scipy | 1.17.1 | BSD (classifier) |
| soundfile | 0.14.0 | BSD 3-Clause |
| av (PyAV) | 18.1.1 | BSD-3-Clause |
| tokenizers | 0.22.2 | Apache (classifier) |
| huggingface-hub | 1.23.0 | Apache-2.0 |
| transformers | 5.13.1 | Apache-2.0 |
| safetensors | 0.8.0 | Apache (classifier) |
| julius | 0.2.8 | MIT |
| einops | 0.8.2 | MIT |
| beat-this | 1.1.0 | MIT (`License-Expression: MIT`; declared dependencies numpy, torch, torchaudio, einops, rotary-embedding-torch, soxr) |
| rotary-embedding-torch | 0.9.2 | MIT |
| soxr | 1.1.0 | LGPL-2.1-or-later (python-soxr; already a dependency of mt3-infer; used unmodified as a separately loaded, replaceable extension module; license text ships in its dist-info) |
| tqdm | 4.70.1 | MPL-2.0 AND MIT |
| lameenc | 1.9.0 | LGPL-3.0-or-later |
| sphn | 0.2.1 | Apache License 2.0 (license file in `licenses/`; no license field in METADATA) |
| jsonschema | 4.26.0 | MIT |
| httpx | 0.28.1 | BSD-3-Clause |
| setuptools | 80.10.2 | MIT |
| pillow | 13.0.0 | MIT-CMU (HPND); draws the generated package cover (`karaoke_worker/cover.py`) |

## System tools in the worker image (Debian bookworm packages)

| Package | Version | License (Debian `copyright`) |
|---|---|---|
| ffmpeg | 7:5.1.9-0+deb12u1 | LGPL-2.1+ with GPL-2+/GPL-3+ parts (Debian builds enable GPL components such as libx264) |
| fluidsynth | 2.3.1-2 | LGPL-2.1+ |
| libsndfile1 | 1.2.0-1+deb12u1 | LGPL-2.1+ (with gsm and Apache-2.0 parts) |
| espeak-ng | 1.51+dfsg-10+deb12u2 | GPL-3+ (a few source files under other terms) |
| fonts-dejavu-core | Debian bookworm package (see `dpkg -s fonts-dejavu-core` in the image) | Bitstream Vera Fonts licence plus public-domain DejaVu changes: free use, modification and embedding. Used only to draw text on generated covers; the font files are installed from Debian, never stored in the repository. |

## API and web UI

| Component | Version | License |
|---|---|---|
| github.com/aws/aws-sdk-go-v2 (+ credentials, service/s3) | v1.48.0 / v1.21.3 / v1.116.0 | Apache-2.0 |
| github.com/jackc/pgx/v5 | v5.13.0 | MIT |
| github.com/pressly/goose/v3 | v3.30.1 | MIT |
| github.com/santhosh-tekuri/jsonschema/v6 | v6.0.3 | Apache-2.0 |
| golang.org/x/crypto, golang.org/x/text | v0.59.0, v0.44.0 | BSD-3-Clause (Go Authors) |
| react, react-dom | 19.3.1 | MIT |
| react-router-dom | 7.18.7 | MIT |

## Infrastructure images

| Image | License |
|---|---|
| `postgres:16-alpine` | PostgreSQL License |
| `pgsty/minio` (community build of the MinIO server, used because the official repositories refused anonymous pulls) | GNU AGPLv3 (printed by `minio --version`) |
| `alpine`, `python:3.11-slim-bookworm`, `node:22-bookworm-slim`, `golang:1.26-bookworm`, `ghcr.io/astral-sh/uv` | Base/build images; their packages keep their own licenses. Only the Alpine runtime (API) and the Python/Debian runtime (worker) ship. |
