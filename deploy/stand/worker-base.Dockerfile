# Базовый образ воркера на стенде: системные пакеты и все Python-зависимости
# из worker/uv.lock, но без кода самого воркера. Собирается на сервере
# (deploy/lib.sh, build_base) только когда меняется этот файл,
# worker/pyproject.toml или worker/uv.lock: тег — хеш их содержимого,
# karaoke-worker-base:<хеш>. Сборка долгая (10–30 минут, образ ~6 ГБ) и
# требует интернета: PyPI, индекс CPU-колёс PyTorch, GitHub (mt3-infer).
#
# Образ релиза (worker.Dockerfile) добавляет к нему только код воркера и
# контракты — сборка релиза в сеть не ходит.
#
# Состав повторяет первую половину deploy/worker.Dockerfile; расхождение между
# ними — повод поправить оба файла. Отличия: нет cache-mount (он требует
# синтаксиса BuildKit из Docker Hub при каждой сборке) — кэш uv не попадает в
# слой за счёт UV_NO_CACHE.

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
    UV_NO_CACHE=1 \
    UV_PROJECT_ENVIRONMENT=/app/.venv \
    PYTHONUNBUFFERED=1
WORKDIR /app/worker
COPY pyproject.toml uv.lock ./
# Только медиазависимости (без dev/test), строго по lock-файлу. Сам пакет
# karaoke-worker не ставится: его код приходит с каждым релизом.
#
# TensorFlow удаляется сразу после установки. Его колёса собраны с AVX, а
# виртуальные машины часто получают урезанную модель процессора без AVX
# (например, "QEMU Virtual CPU"): импорт падает с Illegal instruction,
# поймать это нельзя. На стенде TensorFlow нужен только Basic Pitch, а тот без
# него сам берёт ONNX-вариант той же модели (nmp.onnx через onnxruntime, AVX
# не требует). Проверка ниже не даёт собрать образ, где модель выбрана другая.
RUN uv sync --locked --no-dev --extra media --no-install-project \
    && rm -rf /app/.venv/lib/python3.11/site-packages/tensorflow \
              /app/.venv/lib/python3.11/site-packages/tensorflow-*.dist-info \
    && /app/.venv/bin/python -c "import basic_pitch as b; assert not b.TF_PRESENT and b.ICASSP_2022_MODEL_PATH.name == 'nmp.onnx', b.ICASSP_2022_MODEL_PATH"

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
WORKDIR /app
