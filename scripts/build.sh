#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
(cd frontend && npm ci && npm run typecheck && npm run build)
cp -R frontend/dist/. internal/web/dist/
go test ./...
set -- --fnpack "${FNPACK:-fnpack}" --runtime-dir "${MIAIR_RUNTIME_DIR:?Set MIAIR_RUNTIME_DIR to the verified dual-architecture runtime directory}" --platform "${MIAIR_FPK_PLATFORM:-all}"
if [ -n "${FNPACK_KEY:-}" ]; then set -- "$@" --key "$FNPACK_KEY"; fi
if [ -n "${FNPACK_CERT:-}" ]; then set -- "$@" --cert "$FNPACK_CERT"; fi
if [ "${FNPACK_NOSIGN:-0}" = "1" ]; then set -- "$@" --nosign; fi
go run ./cmd/package "$@"
