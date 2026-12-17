#!/usr/bin/env bash
#
# Build the release assets of fic into dist/ (or $FIC_DIST_DIR):
#
#   fic_<os>_<arch>.tar.gz / .zip   fic or fic.exe, README.md, LICENSE.md, completions/
#   fic-macos-aarch64, ...          raw binaries under the 1.x names, so `fic upgrade`
#                                   in 1.x installs 2.x on its own
#   fic                             the PHP shim (builds/fic) for the 1.x PHAR channel
#   checksums.txt                   SHA-256 of every asset
#
# Usage: bin/build-release.sh X.Y.Z
# FIC_BUILD_TARGETS="linux/amd64 darwin/arm64" limits the platforms (tests).

set -euo pipefail

# No macOS metadata files (._*) in the archives.
export COPYFILE_DISABLE=1

VERSION="${1:-}"
VERSION="${VERSION#v}"
if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    echo "Usage: bin/build-release.sh X.Y.Z" >&2
    exit 2
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="${FIC_DIST_DIR:-$ROOT/dist}"
TARGETS="${FIC_BUILD_TARGETS:-darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64}"
COMMIT="$(git -C "$ROOT" rev-parse --short=12 HEAD 2>/dev/null || echo unknown)"
LDFLAGS="-s -w -X main.version=$VERSION -X main.commit=$COMMIT"

if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$@"; }
else
    sha256() { shasum -a 256 "$@"; }
fi

legacy_name() {
    local os="$1" arch="$2"
    case "$os" in darwin) os=macos ;; esac
    case "$arch" in amd64) arch=x86_64 ;; arm64) arch=aarch64 ;; esac
    printf 'fic-%s-%s' "$os" "$arch"
    if [ "$1" = windows ]; then printf '.exe'; fi
}

rm -rf "$DIST"
mkdir -p "$DIST"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

cd "$ROOT"

echo "Generating completions..."
CGO_ENABLED=0 go build -trimpath -o "$WORK/host-fic" ./cmd/fic
mkdir -p "$WORK/completions"
for shell in bash zsh fish powershell; do
    case "$shell" in
        bash) out=fic.bash ;;
        zsh) out=_fic ;;
        fish) out=fic.fish ;;
        powershell) out=fic.ps1 ;;
    esac
    FIC_NO_UPDATE_CHECK=1 "$WORK/host-fic" completion "$shell" > "$WORK/completions/$out"
done

for target in $TARGETS; do
    os="${target%/*}"
    arch="${target#*/}"
    bin=fic
    if [ "$os" = windows ]; then bin=fic.exe; fi
    stage="$WORK/fic_${os}_${arch}"
    mkdir -p "$stage"
    echo "Building $os/$arch..."
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" -o "$stage/$bin" ./cmd/fic
    cp README.md LICENSE.md "$stage/"
    cp -R "$WORK/completions" "$stage/completions"

    if [ "$os" = windows ]; then
        (cd "$stage" && zip -qr -X "$DIST/fic_${os}_${arch}.zip" .)
    else
        tar -C "$stage" -czf "$DIST/fic_${os}_${arch}.tar.gz" "$bin" README.md LICENSE.md completions
    fi
    cp "$stage/$bin" "$DIST/$(legacy_name "$os" "$arch")"
done

cp builds/fic "$DIST/fic"
chmod 755 "$DIST/fic"

(cd "$DIST" && sha256 -- * > "$WORK/checksums.txt")
mv "$WORK/checksums.txt" "$DIST/checksums.txt"
echo "Assets in $DIST:"
cat "$DIST/checksums.txt"
