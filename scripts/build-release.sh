#!/usr/bin/env bash
set -euo pipefail
unset CDPATH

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

# --- 在调用目录解析相对路径，避免 go -C 把产物写到另一处 ---
mkdir -p -- "$OUT_DIR"
OUT_DIR="$(cd -- "$OUT_DIR" && pwd -P)"
read -r -a arch_list <<< "${ARCHES//$'\n'/ }"
if (( ${#arch_list[@]} == 0 )); then
  echo "ARCHES 不能为空" >&2
  exit 1
fi
seen=" "
for arch in "${arch_list[@]}"; do
  if [[ ! "$arch" =~ ^[a-z0-9]+$ || "$seen" == *" $arch "* ]]; then
    echo "架构名称无效或重复: $arch" >&2
    exit 1
  fi
  seen+="$arch "
done

if [[ "$SKIP_WEB" != "true" ]]; then
  echo "[1/3] Building embedded Web UI bundles..."
  npm --prefix "${ROOT_DIR}/web" run build
fi

# --- .gitkeep 也能满足 go:embed，发布前必须确认三个页面的入口实际存在 ---
for app in admin user probe; do
  entry="$ROOT_DIR/internal/master/webui/dist/$app/index.html"
  if [[ ! -f "$entry" || ! -s "$entry" ]]; then
    echo "缺少前端入口 $app/index.html，请先构建 Web UI" >&2
    exit 1
  fi
done

# --- 仅清理本次创建的文件。编译或校验失败时保留原有发布包 ---
assets=()
stage="$(mktemp -d "$OUT_DIR/.release.XXXXXXXX")"
cleanup_release() {
  local name
  for name in "${assets[@]}" SHA256SUMS; do
    rm -f -- "$stage/$name"
  done
  rmdir -- "$stage"
}
trap cleanup_release EXIT

echo "[2/3] Cross-compiling stripped Linux binaries (${ARCHES})..."
for role in master agent; do
  for arch in "${arch_list[@]}"; do
    name="w-ui-$role-linux-$arch"
    assets+=("$name")
    echo "  -> $name"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
      go -C "$ROOT_DIR" build -trimpath -ldflags="$LDFLAGS" \
      -o "$stage/$name" "./cmd/w-ui-$role"
  done
done

echo "[3/3] Generating SHA256SUMS..."
(
  cd "$stage"
  # --- 二进制模式计算，统一清单中的文件名前缀，兼容现有安装器 ---
  sha256sum -b "${assets[@]}" | sed 's/ \*/  /' > SHA256SUMS
  sha256sum -c SHA256SUMS
)

for name in "${assets[@]}" SHA256SUMS; do
  if [[ -d "$OUT_DIR/$name" ]]; then
    echo "发布目标是目录: $name" >&2
    exit 1
  fi
done
# --- 同一文件系统内逐个替换，全部成功后才更新校验清单 ---
for name in "${assets[@]}" SHA256SUMS; do
  mv -f -- "$stage/$name" "$OUT_DIR/$name"
done
echo "Release build completed cleanly in ${OUT_DIR}"
