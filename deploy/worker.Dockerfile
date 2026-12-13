# syntax=docker/dockerfile:1
# Karaoke CPU media worker (FFmpeg, FluidSynth, Demucs, faster-whisper,
# Basic Pitch). Build context: the repository root
#   docker build -f deploy/worker.Dockerfile -t karaoke-worker .
# Python dependencies come only from worker/uv.lock (--locked): PyTorch is the
# CPU-only wheel from https://download.pytorch.org/whl/cpu (no CUDA
# libraries); Basic Pitch/TensorFlow are the Linux entries of the same lock.
# Base images are pinned by the digests `docker buildx imagetools inspect`
# returned on 2026-11-26 (see docs/operations.md, "Image pins").

FROM ghcr.io/astral-sh/uv:0.8.22@sha256:9874eb7afe5ca16c363fe80b294fe700e460df29a55532bbfea234a0f12eddb1 AS uv

FROM python:3.11-slim-bookworm@sha256:ef56ae98435cc40d8a27020b0b32a9941515acd5840f0fba34858bb34dd362d1
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
       ffmpeg fluidsynth espeak-ng libsndfile1 git fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/*
COPY --from=uv /uv /usr/local/bin/uv

ENV UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PYTHON_DOWNLOADS=never \
    UV_PROJECT_ENVIRONMENT=/app/.venv \
    PYTHONUNBUFFERED=1
WORKDIR /app/worker
COPY worker/pyproject.toml worker/uv.lock ./
# Media dependencies only (no dev/test extra), from the lock.
RUN --mount=type=cache,target=/root/.cache/uv \
    uv sync --locked --no-dev --extra media --no-install-project
COPY worker/karaoke_worker ./karaoke_worker
RUN --mount=type=cache,target=/root/.cache/uv \
    uv sync --locked --no-dev --extra media --no-editable --reinstall-package karaoke-worker
COPY contracts/ /app/contracts/

# Model weights (Demucs 4.1 and faster-whisper both download from the Hugging
# Face hub into HF_HOME; TORCH_HOME covers torch.hub fallbacks; the pinned
# MR-MT3 and Beat This! checkpoints are SHA-256-verified into their own
# directories) and numba's compiled-function cache (librosa) live in the
# /models volume; Basic Pitch ships its model in the wheel. Site-packages
# stay read-only.
RUN useradd --system --uid 10001 --create-home --home-dir /home/worker --shell /usr/sbin/nologin worker \
    && mkdir -p /models/hf /models/torch /models/numba /models/mr-mt3 /models/beat-this /work \
    && chown -R worker /models /work
ENV PATH=/app/.venv/bin:$PATH \
    KARAOKE_CONTRACTS_DIR=/app/contracts \
    HF_HOME=/models/hf \
    TORCH_HOME=/models/torch \
    NUMBA_CACHE_DIR=/models/numba \
    KARAOKE_BEAT_THIS_CACHE_DIR=/models/beat-this \
    KARAOKE_WORKSPACE_DIR=/work
USER worker
WORKDIR /app
# Every adapter must import in the image, and librosa must really decode audio
# and estimate a tempo as this user (numba caching included); the build fails
# otherwise.
RUN python -c "import karaoke_worker.main, karaoke_worker.pipeline, karaoke_worker.contracts as c, demucs.separate, faster_whisper, basic_pitch.inference, librosa, pretty_midi, torch; import karaoke_worker.adapters.mr_mt3_inference, beat_this.inference, karaoke_worker.adapters.beat_this_inference, karaoke_worker.adapters.drum_bands; from mt3_infer.adapters.mr_mt3 import MRMT3Adapter; c.validator('manifest'); c.validator('manifest_v2'); assert torch.__version__.endswith('+cpu'), torch.__version__; print('torch', torch.__version__)" \
    && python -c "import pathlib, numpy as np, soundfile as sf; from karaoke_worker.adapters import rhythm; p = pathlib.Path('/work/check.wav'); sf.write(p, 0.3 * np.sin(2 * np.pi * 440 * np.arange(88200) / 44100), 44100); print('tempo', rhythm.estimate_tempo(p)); p.unlink()" \
    && basic-pitch --help > /dev/null \
    && basic-pitch --help | grep -q -- "--onset-threshold" && basic-pitch --help | grep -q -- "--minimum-frequency" \
    && basic-pitch --help | grep -q -- "--frame-threshold" && basic-pitch --help | grep -q -- "--minimum-note-length" \
    && basic-pitch --help | grep -q -- "--maximum-frequency" \
    && python -m demucs --help > /dev/null \
    && fluidsynth --version && ffmpeg -hide_banner -version | head -1 && espeak-ng --version
CMD ["python", "-m", "karaoke_worker.main"]
