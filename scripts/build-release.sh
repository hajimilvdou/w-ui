#!/usr/bin/env bash
set -euo pipefail

# A5 Release Build Script: Builds stripped, reproducible multi-arch Linux binaries + SHA256SUMS.
# Usage:
#   VERSION=v1.2.0 bash scripts/build-release.sh
#   ARCHES="amd64 arm64" OUT_DIR=dist bash scripts/build-release.sh

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT_DIR="${OUT_DIR:-${ROOT_DIR}/dist}"
VERSION="${VERSION:-dev}"
COMMIT="${COMMIT:-$(git -C "$ROOT_DIR" rev-parse --short HEAD 2>/dev/null || echo 'nogit')}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
ARCHES="${ARCHES:-amd64 arm64}"
SKIP_WEB="${SKIP_WEB:-false}"

LDFLAGS="-s -w -X w-ui/pkg/version.Version=${VERSION} -X w-ui/pkg/version.Commit=${COMMIT} -X w-ui/pkg/version.BuildTime=${BUILD_TIME}"

mkdir -p "$OUT_DIR"

if [[ "$SKIP_WEB" != "true" ]]; then
  echo "[1/3] Building embedded Web UI bundles..."
  npm --prefix "${ROOT_DIR}/web" run build
fi

echo "[2/3] Cross-compiling stripped Linux binaries (${ARCHES})..."
for arch in $ARCHES; do
  echo "  -> w-ui-master-linux-${arch}"
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go -C "$ROOT_DIR" build -trimpath -ldflags="${LDFLAGS}" \
    -o "${OUT_DIR}/w-ui-master-linux-${arch}" ./cmd/w-ui-master

  echo "  -> w-ui-agent-linux-${arch}"
  CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go -C "$ROOT_DIR" build -trimpath -ldflags="${LDFLAGS}" \
    -o "${OUT_DIR}/w-ui-agent-linux-${arch}" ./cmd/w-ui-agent
done

echo "[3/3] Generating SHA256SUMS..."
(
  cd "$OUT_DIR"
  sha256sum w-ui-master-linux-* w-ui-agent-linux-* > SHA256SUMS
)

ls -lh "$OUT_DIR"
echo "Release build completed cleanly in ${OUT_DIR}"
