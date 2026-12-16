# Образ релиза воркера на стенде: базовый образ с зависимостями
# (worker-base.Dockerfile) плюс код воркера и контракты этого релиза.
#
# Код кладётся каталогом в PYTHONPATH, а не ставится пакетом: установка через
# uv потребовала бы сборочного бэкенда hatchling, то есть сети. Запуск тот же,
# что в deploy/worker.Dockerfile: python -m karaoke_worker.main.

ARG WORKER_BASE=karaoke-worker-base:no-build-arg
FROM ${WORKER_BASE}

COPY karaoke_worker /app/worker/karaoke_worker
COPY contracts /app/contracts
COPY RELEASE /app/RELEASE
RUN chmod -R a+rX /app/worker /app/contracts /app/RELEASE

ENV PYTHONPATH=/app/worker
USER worker
WORKDIR /app

# Те же проверки, что в deploy/worker.Dockerfile: каждый адаптер импортируется
# в образе, librosa действительно декодирует звук и оценивает темп под этим
# пользователем (с кэшем numba), инструменты командной строки на месте. Образ,
# не прошедший их, не собирается, и переключения не происходит.
RUN python -c "import karaoke_worker.main, karaoke_worker.pipeline, karaoke_worker.contracts as c, demucs.separate, faster_whisper, basic_pitch.inference, librosa, pretty_midi, torch; import karaoke_worker.adapters.mr_mt3_inference, beat_this.inference, karaoke_worker.adapters.beat_this_inference, karaoke_worker.adapters.drum_bands; from mt3_infer.adapters.mr_mt3 import MRMT3Adapter; c.validator('manifest'); c.validator('manifest_v2'); assert torch.__version__.endswith('+cpu'), torch.__version__; print('torch', torch.__version__)" \
    && python -c "import pathlib, numpy as np, soundfile as sf; from karaoke_worker.adapters import rhythm; p = pathlib.Path('/work/check.wav'); sf.write(p, 0.3 * np.sin(2 * np.pi * 440 * np.arange(88200) / 44100), 44100); print('tempo', rhythm.estimate_tempo(p)); p.unlink()" \
    && basic-pitch --help | grep -q -- "--onset-threshold" \
    && python -m demucs --help > /dev/null \
    && fluidsynth --version > /dev/null && ffmpeg -hide_banner -version > /dev/null && espeak-ng --version > /dev/null

CMD ["python", "-m", "karaoke_worker.main"]
