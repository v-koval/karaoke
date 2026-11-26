# syntax=docker/dockerfile:1
# Karaoke API + staff web UI. Build context: the repository root
#   docker build -f deploy/api.Dockerfile -t karaoke-api .
# Base images are pinned by the digests `docker buildx imagetools inspect`
# returned on 2026-11-26 (see docs/operations.md, "Image pins").

FROM node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY contracts/ /src/contracts/
COPY web/ ./
# The committed editor types must match the contracts (generation is
# deterministic); a drift fails the build instead of shipping stale types.
RUN cp src/editor/types.ts /tmp/committed-types.ts \
    && npm run generate:contracts \
    && cmp src/editor/types.ts /tmp/committed-types.ts \
    && npm run build

FROM golang:1.26-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS go-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY doc.go ./
COPY cmd/ cmd/
COPY contracts/ contracts/
COPY internal/ internal/
COPY migrations/ migrations/
# Contracts and SQL migrations are embedded in the binary.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab
# ca-certificates for TLS object storage/database; busybox wget serves the healthcheck.
RUN apk add --no-cache ca-certificates
COPY --from=go-build /out/api /usr/local/bin/api
COPY --from=web-build /src/web/dist /app/web/dist
WORKDIR /app
ENV WEB_DIST=/app/web/dist \
    LISTEN_ADDRESS=:8080
USER nobody
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=6 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/api"]
