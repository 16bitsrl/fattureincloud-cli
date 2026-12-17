#!/bin/sh
# Install the Fatture in Cloud CLI (fic): one native binary, no PHP needed.
#
#   curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh
#
# Prefer to read it first? Download, read, then run:
#
#   curl -fsSLO https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh
#   less install.sh && sh install.sh
#
# Environment variables:
#   FIC_VERSION      version to install, e.g. 2.1.0 (default: the latest release)
#   FIC_INSTALL_DIR  target folder (default: $HOME/.local/bin)
#
# The download is checked against the release's checksums.txt (SHA-256).
# When the GitHub CLI (gh) is installed and signed in, the build provenance
# is verified too (gh attestation verify): a file GitHub did not build for
# this repository stops the installation. Without gh, or when gh cannot
# check (too old, offline, API error), the verified checksum is enough.
#
# FIC_DOWNLOAD_BASE points the script at a fake release server for tests
# (default https://github.com/16bitsrl/fattureincloud-cli/releases). It never
# turns off the checksum verification; it skips the provenance check, unless
# FIC_TEST_PROVENANCE=1 (tests with a fake gh).

set -eu

REPO="16bitsrl/fattureincloud-cli"

say() { printf '%s\n' "$*"; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

main() {
    install_dir="${FIC_INSTALL_DIR:-${HOME:?HOME is not set}/.local/bin}"
    base="${FIC_DOWNLOAD_BASE:-https://github.com/$REPO/releases}"
    base="${base%/}"
    staged=""
    tmp=""
    trap cleanup EXIT
    trap 'cleanup; exit 130' INT
    trap 'cleanup; exit 143' TERM

    # Plain http only for a test server on this machine.
    protos="=https"
    case "$base" in
        https://*) ;;
        http://127.0.0.1[:/]* | http://localhost[:/]*) protos="=http,https" ;;
        *) die "FIC_DOWNLOAD_BASE must be an https:// URL" ;;
    esac

    if command -v curl >/dev/null 2>&1; then
        fetch() { curl --proto "$protos" --tlsv1.2 -fsSL --retry 3 -o "$2" "$1"; }
        latest_url() { curl --proto "$protos" --tlsv1.2 -fsSL -o /dev/null -w '%{url_effective}' "$1"; }
    elif command -v wget >/dev/null 2>&1; then
        fetch() { wget -q -O "$2" "$1"; }
        latest_url() { wget -q -S --max-redirect=0 -O /dev/null "$1" 2>&1 | awk 'tolower($1) == "location:" { print $2 }' | tr -d '\r' | tail -n 1; }
    else
        die "curl or wget is required"
    fi
    if command -v sha256sum >/dev/null 2>&1; then
        sha256() { sha256sum "$1" | cut -d' ' -f1; }
    elif command -v shasum >/dev/null 2>&1; then
        sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
    else
        die "sha256sum or shasum is required to verify the download"
    fi
    command -v tar >/dev/null 2>&1 || die "tar is required"

    case "$(uname -s)" in
        Linux) os=linux ;;
        Darwin) os=darwin ;;
        MINGW* | MSYS* | CYGWIN*) die "on Windows run in PowerShell: irm https://raw.githubusercontent.com/$REPO/main/install.ps1 | iex" ;;
        *) die "unsupported operating system: $(uname -s). See https://github.com/$REPO/releases" ;;
    esac
    case "$(uname -m)" in
        x86_64 | amd64) arch=amd64 ;;
        arm64 | aarch64) arch=arm64 ;;
        *) die "unsupported architecture: $(uname -m). See https://github.com/$REPO/releases" ;;
    esac
    # A Terminal running under Rosetta on Apple silicon: install the native build.
    if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
        arch=arm64
    fi

    version="${FIC_VERSION:-}"
    version="${version#v}"
    if [ -z "$version" ]; then
        url="$(latest_url "$base/latest" || true)"
        case "$url" in
            */releases/tag/*) version="${url##*/releases/tag/}" ;;
            *) die "could not find the latest release at $base/latest; set FIC_VERSION to choose one" ;;
        esac
        version="${version#v}"
    fi
    case "$version" in
        *[!0-9A-Za-z.-]* | "") die "invalid version: $version" ;;
    esac

    # fic 1.x was published as raw binaries with other names.
    legacy=0
    case "$version" in 0.* | 1.*) legacy=1 ;; esac
    if [ "$legacy" = 1 ]; then
        legacy_os=$os
        [ "$os" = darwin ] && legacy_os=macos
        legacy_arch=x86_64
        [ "$arch" = arm64 ] && legacy_arch=aarch64
        asset="fic-$legacy_os-$legacy_arch"
    else
        asset="fic_${os}_${arch}.tar.gz"
    fi

    tmp="$(mktemp -d)"
    url="$base/download/v$version"
    say "Downloading fic $version ($asset)..."
    fetch "$url/checksums.txt" "$tmp/checksums.txt" ||
        die "fic $version was not found. See the releases: https://github.com/$REPO/releases"
    fetch "$url/$asset" "$tmp/$asset" ||
        die "fic $version has no download for $os/$arch ($asset). See https://github.com/$REPO/releases"

    expected="$(awk -v f="$asset" '$2 == f || $2 == "*" f { print tolower($1) }' "$tmp/checksums.txt")"
    [ -n "$expected" ] || die "checksums.txt has no entry for $asset"
    [ "$(sha256 "$tmp/$asset")" = "$expected" ] || die "the download does not match its checksum: nothing was installed"
    say "Checksum verified."

    # Releases before 2.0 have no attestations, nor has a test server.
    if [ "$legacy" = 0 ] && { [ -z "${FIC_DOWNLOAD_BASE:-}" ] || [ "${FIC_TEST_PROVENANCE:-}" = 1 ]; } &&
        command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
        verify_provenance "$tmp/$asset" "$asset"
    fi

    if [ "${asset%.tar.gz}" != "$asset" ]; then
        mkdir "$tmp/x"
        tar -xzf "$tmp/$asset" -C "$tmp/x" fic || die "the archive does not contain fic"
        binary="$tmp/x/fic"
    else
        binary="$tmp/$asset"
    fi
    [ -f "$binary" ] && [ ! -h "$binary" ] || die "the archive does not contain fic"

    mkdir -p "$install_dir" || die "cannot create $install_dir; choose another folder with FIC_INSTALL_DIR"
    staged="$(mktemp "$install_dir/.fic-new.XXXXXX")" || die "cannot write to $install_dir; choose another folder with FIC_INSTALL_DIR"
    cat "$binary" > "$staged"
    chmod 755 "$staged"
    reported="$("$staged" --version 2>/dev/null || true)"
    if [ "$legacy" = 0 ] && [ "$reported" != "fic $version" ]; then
        die "the downloaded fic did not start correctly ($reported): nothing was installed"
    fi
    mv -f "$staged" "$install_dir/fic"
    staged=""

    say "Installed $("$install_dir/fic" --version 2>/dev/null) to $install_dir/fic"

    case ":$PATH:" in
        *":$install_dir:"*) ;;
        *)
            say ""
            say "$install_dir is not in your PATH. Add it with:"
            say "  export PATH=\"$install_dir:\$PATH\""
            ;;
    esac

    warn_other_copies

    say ""
    say "Next: fic auth login    # sign in with your Fatture in Cloud account"
    say "      fic               # status and the main commands"
}

# Checks the build provenance of $1 (named $2) with gh. Only a file GitHub
# did not build for this repository stops the installation.
verify_provenance() {
    if ! gh attestation --help >/dev/null 2>&1; then
        say "Build provenance not checked: this gh has no \"gh attestation\" (update gh to check it)."
        return 0
    fi
    if out="$(gh attestation verify "$1" --repo "$REPO" 2>&1)"; then
        say "Build provenance verified with gh."
        return 0
    fi
    case "$(printf '%s' "$out" | tr '[:upper:]' '[:lower:]')" in
        *"no attestations found"* | *"verification failed"* | *"failed to verify"*)
            printf '%s\n' "$out" >&2
            die "$2 was not built by GitHub for $REPO (gh attestation verify failed): nothing was installed"
            ;;
    esac
    say "Build provenance not checked: gh could not check it (the checksum is verified)."
    printf '%s\n' "$out" | sed 's/^/  /'
}

# Other fic copies on the PATH (Composer, the 1.x download) shadow or confuse
# the new one: say how to remove them. PHP copies are not run.
warn_other_copies() {
    old_ifs=$IFS
    IFS=:
    # shellcheck disable=SC2086
    set -- $PATH
    IFS=$old_ifs
    for dir in "$@"; do
        [ -n "$dir" ] || continue
        f="$dir/fic"
        [ -f "$f" ] && [ -x "$f" ] || continue
        [ "$f" -ef "$install_dir/fic" ] && continue
        case "$(head -c 2 "$f" 2>/dev/null)" in
            "#!") what="a PHP version of fic" ;;
            *) what="$("$f" --version 2>/dev/null | head -n 1 || true)" ;;
        esac
        [ -n "$what" ] || what="another fic"
        case "$f" in
            */vendor/bin/fic | */composer/*) how="composer global remove $REPO" ;;
            *) how="rm \"$f\"" ;;
        esac
        say ""
        say "Found $what at $f. Remove it so the new fic is the one you run:"
        say "  $how"
    done
}

cleanup() {
    if [ -n "${staged:-}" ]; then rm -f "$staged"; fi
    if [ -n "${tmp:-}" ]; then rm -rf "$tmp"; fi
}

main "$@"
