# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:24-slim AS web-builder
RUN corepack enable && corepack prepare pnpm@10 --activate
WORKDIR /src/web

COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile

COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27 AS go-builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=web-builder /src/web/dist ./web/dist

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build -trimpath -ldflags="-s -w" -o /out/spine ./cmd/spine

FROM debian:bookworm-slim

LABEL org.opencontainers.image.source="https://github.com/abs3ntdev/spine" \
      org.opencontainers.image.title="spine" \
      org.opencontainers.image.description="Streamlined self-hosted EPUB library, Hardcover metadata, manual MAM acquisition, and KOSync/OPDS sync hub"

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata curl gosu \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
RUN mkdir -p /data/library /data/covers /data/cache

COPY --from=go-builder /out/spine /usr/local/bin/spine
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

ENV SPINE_LISTEN_ADDR=:8080 \
    SPINE_LIBRARY_DIR=/data/library \
    SPINE_COVERS_DIR=/data/covers \
    SPINE_CACHE_DIR=/data/cache \
    PUID=99 \
    PGID=100

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
