#!/usr/bin/env bash
set -euo pipefail

# Usage:
#   scripts/build-fpk.sh <arch: x86|arm> <version> <komari-binary-path> [output-dir]
# Example:
#   scripts/build-fpk.sh x86 1.7.0 /tmp/komari-linux-amd64 dist

if [ "$#" -lt 3 ]; then
    echo "Usage: $0 <x86|arm> <version> <komari-binary-path> [output-dir]" >&2
    exit 1
fi

FNOS_ARCH="$1"
RAW_VERSION="$2"
KOMARI_BIN_SRC="$3"
OUT_DIR="${4:-dist}"
VERSION="${RAW_VERSION#v}"

case "$FNOS_ARCH" in
    x86|amd64)
        FNOS_ARCH="x86"
        GO_ARCH="amd64"
        ;;
    arm|arm64)
        FNOS_ARCH="arm"
        GO_ARCH="arm64"
        ;;
    *)
        echo "Unsupported arch: ${FNOS_ARCH} (expected x86 or arm)" >&2
        exit 1
        ;;
esac

if [ ! -f "$KOMARI_BIN_SRC" ]; then
    echo "Komari binary not found: ${KOMARI_BIN_SRC}" >&2
    exit 1
fi

FNPACK_BIN="${FNPACK_BIN:-$(command -v fnpack || true)}"
if [ -z "$FNPACK_BIN" ] || [ ! -x "$FNPACK_BIN" ]; then
    echo "fnpack CLI not found. Set FNPACK_BIN or install fnpack in PATH." >&2
    exit 1
fi

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_ABS="$(mkdir -p "$OUT_DIR" && cd "$OUT_DIR" && pwd)"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/fn-komari-build.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

STAGE_DIR="${WORK_DIR}/fn-komari"
REPACK_DIR="${WORK_DIR}/repack"

echo "==> Staging FPK skeleton for ${FNOS_ARCH} (version=${VERSION})..."
cp -a "${ROOT_DIR}/fpk" "$STAGE_DIR"
chmod +x "${STAGE_DIR}/cmd/"*

# Remove any leftover artifacts in staging bin directory.
rm -rf "${STAGE_DIR}/app/bin"
mkdir -p "${STAGE_DIR}/app/bin"

echo "==> Copying Komari binary..."
cp -f "$KOMARI_BIN_SRC" "${STAGE_DIR}/app/bin/komari"
chmod 755 "${STAGE_DIR}/app/bin/komari"

echo "==> Building Go unified gateway proxy (linux/${GO_ARCH})..."
(
    cd "${ROOT_DIR}/proxy"
    CGO_ENABLED=0 GOOS=linux GOARCH="$GO_ARCH" \
        go build -trimpath -ldflags="-s -w" -o "${STAGE_DIR}/app/bin/komari-proxy" .
)
chmod 755 "${STAGE_DIR}/app/bin/komari-proxy"

echo "==> Stamping manifest version=${VERSION} platform=${FNOS_ARCH}..."
# Portable in-place edit (works on both GNU sed and macOS BSD sed).
python3 - "${STAGE_DIR}/manifest" "$VERSION" "$FNOS_ARCH" <<'PY'
import sys
from pathlib import Path

manifest_path = Path(sys.argv[1])
version = sys.argv[2]
platform = sys.argv[3]

lines = manifest_path.read_text(encoding="utf-8").splitlines()
out = []
for line in lines:
    if line.startswith("version="):
        out.append(f"version={version}")
    elif line.startswith("platform="):
        out.append(f"platform={platform}")
    else:
        out.append(line)
manifest_path.write_text("\n".join(out) + "\n", encoding="utf-8")
PY

echo "==> Running fnpack build..."
(
    cd "$STAGE_DIR"
    "$FNPACK_BIN" build
)

BUILT_FPK="$(find "$STAGE_DIR" -maxdepth 1 -type f -name '*.fpk' | head -n 1)"
if [ -z "$BUILT_FPK" ]; then
    echo "fnpack build did not produce an .fpk file in ${STAGE_DIR}" >&2
    exit 1
fi

echo "==> Repacking with top-level ui/ directory (mobile app icon compatibility)..."
mkdir -p "$REPACK_DIR"
tar -xzf "$BUILT_FPK" -C "$REPACK_DIR"
rm -rf "${REPACK_DIR}/ui"
cp -a "${STAGE_DIR}/app/ui" "${REPACK_DIR}/ui"

OUT_FILE="${OUT_ABS}/fn-komari_${VERSION}_${FNOS_ARCH}.fpk"
tar -C "$REPACK_DIR" -czf "$OUT_FILE" .

echo "==> Verifying FPK outer layout..."
tar -tzf "$OUT_FILE" | grep -v '^app\.tgz$' | grep -v '^\./$' | sort
ls -lh "$OUT_FILE"
