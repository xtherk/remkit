#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST="$ROOT/dist"
BIN_DIR="$ROOT/bin"

mkdir -p "$DIST"

# Keep self-contained skill references synced with docs/AI-*.md
SKILL_REFS="$ROOT/skills/remkit/references"
mkdir -p "$SKILL_REFS"
[ -f "$ROOT/docs/AI-CLI-GUIDE.md" ] && cp -f "$ROOT/docs/AI-CLI-GUIDE.md" "$SKILL_REFS/cli.md"
[ -f "$ROOT/docs/AI-MCP-GUIDE.md" ] && cp -f "$ROOT/docs/AI-MCP-GUIDE.md" "$SKILL_REFS/mcp.md"
[ -f "$ROOT/docs/AI-CUA-GUIDE.md" ] && cp -f "$ROOT/docs/AI-CUA-GUIDE.md" "$SKILL_REFS/cua.md"
[ -f "$ROOT/docs/AI-SETUP-GUIDE.md" ] && cp -f "$ROOT/docs/AI-SETUP-GUIDE.md" "$SKILL_REFS/setup.md"

bundle_cua() {
    local goos="$1"
    local goarch="$2"
    local out_dir="$3"
    local ext=""
    [ "$goos" = "windows" ] && ext=".exe"
    local dest="$out_dir/open-computer-use$ext"

    rm -f "$dest" "$out_dir/ocu$ext"
    [ -d "$BIN_DIR" ] || return 0

    # 1. Direct platform-specific binary in bin/
    local cand
    for cand in \
        "$BIN_DIR/$goos-$goarch/open-computer-use$ext" \
        "$BIN_DIR/$goos-$goarch/ocu$ext" \
        "$BIN_DIR/open-computer-use-$goos-$goarch$ext" \
        "$BIN_DIR/ocu-$goos-$goarch$ext"
    do
        if [ -f "$cand" ]; then
            cp -f "$cand" "$dest"
            [ "$goos" != "windows" ] && chmod +x "$dest"
            echo "  Bundled open-computer-use ($cand) -> $dest"
            return 0
        fi
    done

    # 2. Official release archive in bin/
    local picked=""
    picked="$(
        shopt -s nullglob
        files=(
            "$BIN_DIR"/open-computer-use*-"$goos"-"$goarch".tar.gz
            "$BIN_DIR"/open-computer-use*-"$goos"-"$goarch".tgz
            "$BIN_DIR"/open-computer-use*-"$goos"-"$goarch".zip
            "$BIN_DIR"/ocu*-"$goos"-"$goarch".tar.gz
            "$BIN_DIR"/ocu*-"$goos"-"$goarch".tgz
            "$BIN_DIR"/ocu*-"$goos"-"$goarch".zip
        )
        if [ "${#files[@]}" -gt 0 ]; then
            printf '%s\n' "${files[@]}" | sort -V | tail -n 1
        fi
    )"
    if [ -n "$picked" ]; then
        local tmp_dir
        tmp_dir="$(mktemp -d)"
        trap 'rm -rf "$tmp_dir"' RETURN
        case "$picked" in
            *.zip) unzip -q "$picked" -d "$tmp_dir" ;;
            *)     tar -xzf "$picked" -C "$tmp_dir" ;;
        esac
        local extracted
        extracted="$(find "$tmp_dir" -type f \( -name "open-computer-use$ext" -o -name "ocu$ext" \) | head -n 1)"
        if [ -z "$extracted" ]; then
            echo "ERROR: archive $(basename "$picked") does not contain open-computer-use$ext or ocu$ext" >&2
            return 1
        fi
        cp -f "$extracted" "$dest"
        [ "$goos" != "windows" ] && chmod +x "$dest"
        rm -rf "$tmp_dir"
        trap - RETURN
        echo "  Bundled open-computer-use ($(basename "$picked")) -> $dest"
        return 0
    fi

    # 3. Windows amd64 convenience fallback
    if [ "$goos" = "windows" ] && [ "$goarch" = "amd64" ]; then
        for cand in "$BIN_DIR/open-computer-use.exe" "$BIN_DIR/ocu.exe"; do
            if [ -f "$cand" ]; then
                cp -f "$cand" "$dest"
                echo "  Bundled open-computer-use ($cand) -> $dest"
                return 0
            fi
        done
    fi

    echo "  Skipped open-computer-use (optional: no binary/archive found in bin/ for $goos/$goarch)"
}

build_target() {
    local goos="$1"
    local goarch="$2"
    local ext=""
    [ "$goos" = "windows" ] && ext=".exe"
    local out_dir="$DIST/$goos-$goarch"
    mkdir -p "$out_dir"

    echo "Building remkit + remkit-agent for $goos/$goarch..."
    (
        cd "$ROOT"
        CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "$out_dir/remkit$ext" ./cmd/remkit
        CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "$out_dir/remkit-agent$ext" ./cmd/remkit-agent
    )

    # Bundle baocode-dev/bash-exe alongside Windows remkit-agent.exe if present in bin/bash.exe
    if [ "$goos" = "windows" ] && [ -f "$BIN_DIR/bash.exe" ]; then
        cp -f "$BIN_DIR/bash.exe" "$out_dir/bash.exe"
        echo "  Bundled bash.exe -> $out_dir/bash.exe"
    fi

    bundle_cua "$goos" "$goarch" "$out_dir"

    # Bundle AI guides (docs/) and Agent Skill (skills/remkit/)
    mkdir -p "$out_dir/docs" "$out_dir/skills"
    for doc in AI-CLI-GUIDE.md AI-MCP-GUIDE.md AI-CUA-GUIDE.md AI-SETUP-GUIDE.md; do
        [ -f "$ROOT/docs/$doc" ] && cp -f "$ROOT/docs/$doc" "$out_dir/docs/$doc"
    done
    rm -rf "$out_dir/skills/remkit"
    cp -r "$ROOT/skills/remkit" "$out_dir/skills/remkit"
    if [ -d "$ROOT/browser_extension" ]; then
        rm -rf "$out_dir/browser_extension"
        cp -r "$ROOT/browser_extension" "$out_dir/browser_extension"
    fi
    echo "  Bundled docs/ + skills/remkit/ + browser_extension/ -> $out_dir"
}

usage() {
    cat <<'EOF'
Usage: ./scripts/build.sh [options | targets...]

Targets:
  (none)          Build for current host OS/ARCH
  --all, all      Build all platforms (windows/amd64, linux/amd64, linux/arm64, darwin/arm64, darwin/amd64)
  windows | win   Build windows/amd64
  linux           Build linux/amd64 and linux/arm64
  darwin | macos  Build darwin/arm64 and darwin/amd64
  <os>/<arch>     Build a specific target (e.g. linux/amd64, darwin/arm64, windows/arm64)

Examples:
  ./scripts/build.sh --all
  ./scripts/build.sh linux
  ./scripts/build.sh linux/amd64 darwin/arm64
EOF
}

TARGETS=()
add_target() {
    local t="$1"
    local existing
    for existing in "${TARGETS[@]+"${TARGETS[@]}"}"; do
        [ "$existing" = "$t" ] && return 0
    done
    TARGETS+=("$t")
}

if [ "$#" -eq 0 ]; then
    add_target "$(go env GOOS)/$(go env GOARCH)"
else
    for arg in "$@"; do
        case "$arg" in
            -h|--help) usage; exit 0 ;;
            --all|all)
                add_target "windows/amd64"
                add_target "linux/amd64"
                add_target "linux/arm64"
                add_target "darwin/arm64"
                add_target "darwin/amd64"
                ;;
            windows|win)
                add_target "windows/amd64"
                ;;
            linux)
                add_target "linux/amd64"
                add_target "linux/arm64"
                ;;
            darwin|macos|mac)
                add_target "darwin/arm64"
                add_target "darwin/amd64"
                ;;
            */*|*-*)
                norm="${arg//-/\//}"
                # Replace first '-' only if no '/' present
                if [[ "$arg" != */* ]]; then
                    norm="${arg/-//}"
                else
                    norm="$arg"
                fi
                if [[ ! "$norm" =~ ^[a-z0-9]+/[a-z0-9]+$ ]]; then
                    echo "ERROR: invalid target '$arg'" >&2
                    usage >&2
                    exit 1
                fi
                add_target "$norm"
                ;;
            *)
                echo "ERROR: unknown argument '$arg'" >&2
                usage >&2
                exit 1
                ;;
        esac
    done
fi

for target in "${TARGETS[@]}"; do
    goos="${target%/*}"
    goarch="${target#*/}"
    build_target "$goos" "$goarch"
done

echo "Done! Artifacts in $DIST"
