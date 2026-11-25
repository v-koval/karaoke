# Karaoke

CPU-only, single-venue karaoke system (Go API, Python ML worker, PostgreSQL, MinIO, React).

## Prerequisites

- Docker
- Go 1.26
- Python 3.11
- uv
- Node 22
- FFmpeg
- FluidSynth

## Getting started

```sh
cp .env.example .env
make up      # starts PostgreSQL (127.0.0.1:15433) and MinIO (API 9100, console 9101)
make test    # runs Go, worker and web tests
make down    # stops local services
```

## Warnings

- Real models (Demucs, Whisper, Basic Pitch) are CPU-intensive and slow. Tests marked `slow` run them; the default `make test-worker` skips them.
- `deploy/docker-compose.yml` is for local development only. Its credentials (`karaoke`, `karaoke-local-only`) and the sample `WORKER_TOKEN` in `.env.example` are not production secrets.

MinIO host ports default to 9100 (API) and 9101 (console) to avoid clashing with other local MinIO instances. Override with `KARAOKE_MINIO_API_PORT` and `KARAOKE_MINIO_CONSOLE_PORT`; if you change the API port, update `S3_ENDPOINT` and `S3_PUBLIC_ENDPOINT` in `.env`.

PostgreSQL is published on loopback only, host port 15433 by default (the usual 5432 often collides with a native PostgreSQL). Override with `KARAOKE_POSTGRES_PORT`; if you change it, update `DATABASE_URL` in `.env`.
