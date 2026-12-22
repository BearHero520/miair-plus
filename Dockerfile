# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS frontend
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run typecheck && npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.1-bookworm AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=frontend /src/frontend/dist/ ./internal/web/dist/
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/miair-plus ./cmd/miair-plus

# Build the verified native audio runtime (FFmpeg n8.1, Shairport Sync 5.8.3-dev
# with --with-mrp-relay for Apple Home artwork/controls, and NQPTP 1.2.9).
FROM debian:bookworm AS audio
COPY scripts/build-airplay2.sh /workspace/scripts/build-airplay2.sh
RUN MIAIR_SKIP_SOURCES=1 bash /workspace/scripts/build-airplay2.sh \
    && test -x /out/bin/ffmpeg && test -x /out/bin/shairport-sync && test -x /out/bin/nqptp

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata dbus avahi-daemon avahi-utils alsa-utils curl tini \
    && rm -rf /var/lib/apt/lists/*
COPY --from=backend /out/miair-plus /usr/local/bin/miair-plus
COPY --from=audio /out/ /opt/miair-audio/
COPY LICENSE UPSTREAM.md /usr/share/doc/miair-plus/
COPY --chmod=755 packaging/docker/entrypoint.sh /usr/local/bin/docker-entrypoint.sh
COPY packaging/docker/avahi-daemon.conf /etc/avahi/avahi-daemon.conf
ENV TZ=Asia/Shanghai MIAIR_AUDIO_DIR=/opt/miair-audio PATH=/opt/miair-audio/bin:$PATH
WORKDIR /data
EXPOSE 18310/tcp 8311/tcp 8899/tcp
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD curl -fsS http://127.0.0.1:18310/api/v1/login/status || exit 1
ENTRYPOINT ["/usr/bin/tini", "-g", "--", "/usr/local/bin/docker-entrypoint.sh"]
CMD ["miair-plus", "--data", "/data", "--listen", ":18310"]
