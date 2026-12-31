#!/usr/bin/env bash
set -euo pipefail

# Downloads optional third-party runtime binaries into bin/ so scripts/build.sh
# automatically bundles them into platform packages:
#   - baocode-dev/bash-exe        -> bin/bash.exe (Windows unified Bash 5.3 + 80+ Unix tools)
#   - iFurySt/open-computer-use   -> bin/open-computer-use*-<os>-<arch>.{zip,tar.gz}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
BIN_DIR="$ROOT/bin"
mkdir -p "$BIN_DIR"

gh_api() {
    local url="$1"
    if [ -n "${GITHUB_TOKEN:-}" ]; then
        curl -fsSL \
            -H "Accept: application/vnd.github+json" \
            -H "Authorization: Bearer ${GITHUB_TOKEN}" \
            "$url"
    else
        curl -fsSL -H "Accept: application/vnd.github+json" "$url"
    fi
}

download_file() {
    local url="$1"
    local dest="$2"
    local tmp="${dest}.tmp"
    rm -f "$tmp"
    if [ -n "${GITHUB_TOKEN:-}" ]; then
        curl -fsSL -L -H "Authorization: Bearer ${GITHUB_TOKEN}" -o "$tmp" "$url"
    else
        curl -fsSL -L -o "$tmp" "$url"
    fi
    if [ ! -s "$tmp" ]; then
        rm -f "$tmp"
        return 1
    fi
    mv -f "$tmp" "$dest"
}

warn() {
    echo "::warning::$*"
}

fetch_bash_exe() {
    if [ -f "$BIN_DIR/bash.exe" ]; then
        echo "Using existing $BIN_DIR/bash.exe"
        return 0
    fi

    echo "Fetching latest baocode-dev/bash-exe manifest from https://dl.baocode.dev/tools/bash-exe/latest.json ..."
    local manifest
    if ! manifest="$(curl -fsSL "https://dl.baocode.dev/tools/bash-exe/latest.json")"; then
        warn "Failed to fetch https://dl.baocode.dev/tools/bash-exe/latest.json; Windows package will be built without bundled bash.exe"
        return 0
    fi

    local url sha256 ver
    ver="$(printf '%s' "$manifest" | jq -r '.version // empty')"
    url="$(printf '%s' "$manifest" | jq -r '.files.x64.url // empty')"
    sha256="$(printf '%s' "$manifest" | jq -r '.files.x64.sha256 // empty')"
    if [ -z "$url" ]; then
        warn "No files.x64.url found in bash-exe latest.json; skipping"
        return 0
    fi

    local tmp_gz="$BIN_DIR/bash.exe.gz.tmp"
    local tmp_exe="$BIN_DIR/bash.exe.tmp"
    rm -f "$tmp_gz" "$tmp_exe"

    echo "Downloading bash-exe ${ver} (x64) from $url ..."
    if ! curl -fsSL -L -o "$tmp_gz" "$url" || [ ! -s "$tmp_gz" ]; then
        rm -f "$tmp_gz"
        warn "Failed to download $url; skipping bundled bash.exe"
        return 0
    fi

    if [ -n "$sha256" ]; then
        local got_sha
        got_sha="$(sha256sum "$tmp_gz" | awk '{print tolower($1)}')"
        if [ "$got_sha" != "$(printf '%s' "$sha256" | tr '[:upper:]' '[:lower:]')" ]; then
            rm -f "$tmp_gz"
            warn "SHA-256 mismatch for bash-exe archive (expected $sha256, got $got_sha); skipping"
            return 0
        fi
    fi

    if [[ "$url" == *.gz ]]; then
        if ! gzip -dc "$tmp_gz" > "$tmp_exe" || [ ! -s "$tmp_exe" ]; then
            rm -f "$tmp_gz" "$tmp_exe"
            warn "Failed to decompress $url; skipping bundled bash.exe"
            return 0
        fi
        rm -f "$tmp_gz"
    else
        mv -f "$tmp_gz" "$tmp_exe"
    fi

    mv -f "$tmp_exe" "$BIN_DIR/bash.exe"
    echo "  Saved verified bash.exe (${ver}) -> $BIN_DIR/bash.exe"
}

fetch_open_computer_use() {
    echo "Fetching latest iFurySt/open-computer-use release metadata..."
    local meta
    if ! meta="$(gh_api "https://api.github.com/repos/iFurySt/open-computer-use/releases/latest")"; then
        warn "Failed to query iFurySt/open-computer-use latest release; skipping optional CUA binaries"
        return 0
    fi

    local matched=0
    while IFS=$'\t' read -r name url; do
        [ -n "$name" ] && [ -n "$url" ] || continue
        matched=$((matched + 1))
        local dest="$BIN_DIR/$name"
        if [ -f "$dest" ]; then
            echo "  Using existing $dest"
            continue
        fi
        echo "  Downloading $name..."
        if download_file "$url" "$dest"; then
            echo "  Saved $dest"
        else
            warn "Failed to download $name from $url"
        fi
    done < <(
        printf '%s' "$meta" | jq -r '
            .assets[]
            | select((.name | ascii_downcase) | test("^(open-computer-use|ocu).*-(windows|linux|darwin)-(amd64|arm64)\\.(zip|tar\\.gz|tgz)$"))
            | "\(.name)\t\(.browser_download_url)"
        '
    )

    if [ "$matched" -eq 0 ]; then
        warn "No matching open-computer-use archives found in latest release"
    fi
}

fetch_bash_exe
fetch_open_computer_use
echo "Bundled binary directory contents:"
ls -lh "$BIN_DIR" || true
