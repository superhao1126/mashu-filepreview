#!/usr/bin/env bash
set -euo pipefail

# Build a self-contained offline Docker image (Go binary + PDF.js + LibreOffice + Poppler + LibreDWG + CJK fonts)
# and export it as dist/file-preview-<target>-docker.tar.gz for air-gapped Linux servers.
#
# Usage:
#   ./deploy/build-offline-image.sh linux-amd64
#   ./deploy/build-offline-image.sh linux-arm64

TARGET="${1:-linux-amd64}"
case "$TARGET" in
  linux-amd64) ARCH="amd64" ;;
  linux-arm64) ARCH="arm64" ;;
  *)
    echo "Unsupported target: $TARGET (expected linux-amd64 or linux-arm64)" >&2
    exit 1
    ;;
esac

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PDFJS_DIR="$ROOT/frontend/node_modules/pdfjs-dist"
OUT_DIR="$ROOT/dist"
IMAGE_TAG="${IMAGE_TAG:-file-preview:$TARGET}"
OUT_FILE="$OUT_DIR/file-preview-$TARGET-docker.tar.gz"

if [[ ! -f "$PDFJS_DIR/build/pdf.min.mjs" ]]; then
  echo "Missing PDF.js assets. Run: pnpm --dir frontend install --frozen-lockfile --no-optional --ignore-scripts" >&2
  exit 1
fi

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/file-preview-docker.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

CTX_DIR="$TMP_DIR/context"
mkdir -p "$CTX_DIR/pdfjs"

VERSION="${PREVIEW_VERSION:-}"
if [[ -z "$VERSION" ]]; then
  VERSION="$(git -C "$ROOT" describe --tags --exact-match 2>/dev/null || git -C "$ROOT" describe --tags --always 2>/dev/null || echo dev)"
fi

echo "[1/3] Compiling static Linux ($ARCH) binary (version $VERSION)..."
(
  cd "$ROOT"
  GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 \
    go build -trimpath -ldflags "-s -w -X main.buildVersion=$VERSION -X main.packagedBuild=true" -o "$CTX_DIR/file-preview" ./backend/cmd/file-preview
)

cp "$ROOT/scripts/release/config.json" "$CTX_DIR/config.json"
cp "$ROOT/scripts/release/THIRD_PARTY_NOTICES.txt" "$CTX_DIR/THIRD_PARTY_NOTICES.txt"
if [[ -f "$ROOT/LICENSE" ]]; then
  cp "$ROOT/LICENSE" "$CTX_DIR/LICENSE"
fi
cp "$PDFJS_DIR/LICENSE" "$CTX_DIR/pdfjs/LICENSE"
for sub in build cmaps iccs standard_fonts wasm web; do
  cp -R "$PDFJS_DIR/$sub" "$CTX_DIR/pdfjs/$sub"
done

echo "[2/3] Building Docker image $IMAGE_TAG (linux/$ARCH)..."
BUILD_ARGS=()
if [[ -n "${PREVIEW_BASE_IMAGE:-}" ]]; then
  BUILD_ARGS+=(--build-arg "BASE_IMAGE=$PREVIEW_BASE_IMAGE")
fi
if [[ -n "${PREVIEW_APT_MIRROR:-}" ]]; then
  BUILD_ARGS+=(--build-arg "APT_MIRROR=$PREVIEW_APT_MIRROR")
fi
if [[ -n "${PREVIEW_LIBREDWG_SRC_URL:-}" ]]; then
  BUILD_ARGS+=(--build-arg "LIBREDWG_SRC_URL=$PREVIEW_LIBREDWG_SRC_URL")
fi
if [[ -n "${PREVIEW_IMAGE_SOURCE:-}" ]]; then
  BUILD_ARGS+=(--label "org.opencontainers.image.source=$PREVIEW_IMAGE_SOURCE")
fi
if docker buildx version >/dev/null 2>&1; then
  BUILD_ARGS+=(--provenance=false --sbom=false)
fi
docker build \
  --platform "linux/$ARCH" \
  "${BUILD_ARGS[@]}" \
  -f "$ROOT/deploy/Dockerfile" \
  -t "$IMAGE_TAG" \
  "$CTX_DIR"

if [[ "${SKIP_EXPORT:-0}" != "1" ]]; then
  mkdir -p "$OUT_DIR"
  echo "[3/3] Exporting offline image to $OUT_FILE ..."
  docker save "$IMAGE_TAG" | gzip -3 > "$OUT_FILE"

  echo "Done: $OUT_FILE"
  echo "Load on target server: gunzip -c $(basename "$OUT_FILE") | docker load"
else
  echo "[3/3] Skipping tarball export (SKIP_EXPORT=1); image tagged as $IMAGE_TAG"
fi
