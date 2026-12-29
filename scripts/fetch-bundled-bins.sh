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

    echo "Fetching latest baocode-dev/bash-exe release metadata..."
    local meta
    if ! meta="$(gh_api "https://api.github.com/repos/baocode-dev/bash-exe/releases/latest")"; then
        warn "Failed to query baocode-dev/bash-exe latest release; Windows package will be built without bundled bash.exe"
        return 0
    fi

    local direct_url
    direct_url="$(printf '%s' "$meta" | jq -r '.assets[] | select((.name | ascii_downcase) == "bash.exe" or ((.name | ascii_downcase) | test("^bash.*\\.exe$"))) | .browser_download_url' | head -n 1)"
    if [ -n "$direct_url" ]; then
        echo "Downloading bash.exe from $direct_url"
        if download_file "$direct_url" "$BIN_DIR/bash.exe"; then
            echo "  Saved $BIN_DIR/bash.exe"
            return 0
        fi
    fi

    local archive_url archive_name
    archive_name="$(printf '%s' "$meta" | jq -r '.assets[] | select((.name | ascii_downcase) | test("\\.(zip|tar\\.gz|tgz)$")) | .name' | head -n 1)"
    archive_url="$(printf '%s' "$meta" | jq -r --arg name "$archive_name" '.assets[] | select(.name == $name) | .browser_download_url' | head -n 1)"
    if [ -n "$archive_url" ]; then
        local tmp_dir
        tmp_dir="$(mktemp -d)"
        echo "Downloading $archive_name from $archive_url"
        if download_file "$archive_url" "$tmp_dir/$archive_name"; then
            case "$archive_name" in
                *.zip) unzip -q "$tmp_dir/$archive_name" -d "$tmp_dir/out" ;;
                *)     mkdir -p "$tmp_dir/out" && tar -xzf "$tmp_dir/$archive_name" -C "$tmp_dir/out" ;;
            esac
            local found
            found="$(find "$tmp_dir/out" -type f -iname "bash.exe" | head -n 1)"
            if [ -n "$found" ]; then
                cp -f "$found" "$BIN_DIR/bash.exe"
                echo "  Extracted bash.exe -> $BIN_DIR/bash.exe"
                rm -rf "$tmp_dir"
                return 0
            fi
        fi
        rm -rf "$tmp_dir"
    fi

    warn "Could not find bash.exe asset in baocode-dev/bash-exe; skipping"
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
