#!/usr/bin/env bash
set -euo pipefail

# Packages dist/<os>-<arch>/ directories produced by scripts/build.sh --all
# into clean release archives (.zip for Windows, .tar.gz for Linux/macOS),
# a standalone browser extension zip, and SHA256SUMS.txt.

VERSION="${1:-dev}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST_DIR="$ROOT/dist"
RELEASE_DIR="$ROOT/release"

rm -rf "$RELEASE_DIR"
mkdir -p "$RELEASE_DIR"

STAGE_ROOT="$(mktemp -d)"
trap 'rm -rf "$STAGE_ROOT"' EXIT

TARGETS=(
    "windows-amd64"
    "linux-amd64"
    "linux-arm64"
    "darwin-arm64"
    "darwin-amd64"
)

for target in "${TARGETS[@]}"; do
    src="$DIST_DIR/$target"
    if [ ! -d "$src" ]; then
        echo "ERROR: expected build directory $src does not exist" >&2
        exit 1
    fi

    pkg_name="remkit-${VERSION}-${target}"
    stage="$STAGE_ROOT/$pkg_name"
    mkdir -p "$stage"
    cp -a "$src/." "$stage/"

    # Include LICENSE and bilingual READMEs in every distribution archive
    for meta in LICENSE README.md README.zh-CN.md; do
        [ -f "$ROOT/$meta" ] && cp -f "$ROOT/$meta" "$stage/$meta"
    done

    case "$target" in
        windows-*)
            (cd "$STAGE_ROOT" && zip -q -r "$RELEASE_DIR/${pkg_name}.zip" "$pkg_name")
            echo "Packaged ${pkg_name}.zip"
            ;;
        *)
            tar -C "$STAGE_ROOT" -czf "$RELEASE_DIR/${pkg_name}.tar.gz" "$pkg_name"
            echo "Packaged ${pkg_name}.tar.gz"
            ;;
    esac
done

# Package standalone Chrome/Edge MV3 browser extension for quick download
if [ -d "$ROOT/browser_extension" ]; then
    ext_name="remkit-${VERSION}-browser-extension"
    ext_stage="$STAGE_ROOT/$ext_name"
    mkdir -p "$ext_stage"
    cp -a "$ROOT/browser_extension/." "$ext_stage/"
    (cd "$STAGE_ROOT" && zip -q -r "$RELEASE_DIR/${ext_name}.zip" "$ext_name")
    echo "Packaged ${ext_name}.zip"
fi

# Generate SHA256SUMS.txt
(
    cd "$RELEASE_DIR"
    LC_ALL=C ls -1 *.zip *.tar.gz 2>/dev/null | sort | xargs sha256sum > SHA256SUMS.txt
)

echo "Release artifacts ready in $RELEASE_DIR:"
ls -lh "$RELEASE_DIR"
cat "$RELEASE_DIR/SHA256SUMS.txt"
