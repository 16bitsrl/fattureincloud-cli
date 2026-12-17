#!/usr/bin/env bash
#
# Release fic X.Y.Z in one action:
#
#   bin/release.sh X.Y.Z [--no-push]
#   bin/release.sh X.Y.Z --finish
#
# 1. checks: clean tree, new tag, CHANGELOG.md has a "## [X.Y.Z]" section,
#    gh installed and signed in
# 2. runs gofmt, go vet and go test -race, builds the release for this machine and
#    checks the binary reports X.Y.Z
# 3. stamps the version into the Composer shim (builds/fic: the native
#    version Composer users get) and into the skill metadata, and commits
#    "Release vX.Y.Z" when they changed
# 4. tags vX.Y.Z and pushes branch and tag (never other tags, even with
#    push.followTags)
# 5. waits for the Release workflow, checks that the release has every asset
#    and that checksums.txt lists them (this machine's binary is downloaded,
#    verified and run), and only then, for 2.0.0, creates and pushes the
#    Composer bridge tag v1.5.0
#
# --finish does only step 5, for a tag already pushed (after --no-push, or
# when the wait was interrupted).
#
# The tag is the version: CI (.github/workflows/release.yml) builds every
# platform from it with -X main.version, attests and publishes the release
# with the CHANGELOG section as notes. A suffix (2.1.0-rc.1) makes a
# prerelease.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:-}"
VERSION="${VERSION#v}"
MODE="${2:-}"
# Temporary folders of this run, removed on exit.
dist=""
dir=""
cleanup() {
    [ -z "$dist" ] || rm -rf "$dist"
    [ -z "$dir" ] || rm -rf "$dir"
}
trap cleanup EXIT

die() {
    echo "error: $*" >&2
    exit 1
}

[ -n "$VERSION" ] || die "usage: bin/release.sh X.Y.Z [--no-push | --finish]"
[ -z "$MODE" ] || [ "$MODE" = "--no-push" ] || [ "$MODE" = "--finish" ] || die "unknown option $MODE"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "the version must look like X.Y.Z or X.Y.Z-rc.1"

TAG="v$VERSION"
cd "$ROOT"

# fic 1.x Composer installs are constrained to ^1: a v1.5.0 tag on the 2.0.0
# commit (same shim) lets `composer global update` bring them to 2.x. The
# Release workflow publishes nothing for v1.x tags. It is created and pushed
# only once the 2.0.0 release is published and verified: before that,
# Composer would install a launcher whose download does not exist yet. Every
# push before then uses --no-follow-tags, so push.followTags cannot publish
# it early.
BRIDGE_TAG=""
[ "$VERSION" != "2.0.0" ] || BRIDGE_TAG="v1.5.0"

if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$@"; }
else
    sha256() { shasum -a 256 "$@"; }
fi

# The assets bin/build-release.sh makes for every platform.
expected_assets() {
    local targets target os arch ext
    targets="$(sed -n 's/^TARGETS="\${FIC_BUILD_TARGETS:-\(.*\)}"$/\1/p' bin/build-release.sh)"
    [ -n "$targets" ] || die "cannot read the platforms from bin/build-release.sh"
    for target in $targets; do
        os="${target%/*}"
        arch="${target#*/}"
        ext=tar.gz
        [ "$os" != windows ] || ext=zip
        echo "fic_${os}_${arch}.$ext"
        legacy_name "$os" "$arch"
    done
    echo fic
    echo checksums.txt
}

# The 1.x name of a raw binary, as bin/build-release.sh writes it.
legacy_name() {
    local os="$1" arch="$2" ext=""
    [ "$os" != darwin ] || os=macos
    case "$arch" in amd64) arch=x86_64 ;; arm64) arch=aarch64 ;; esac
    [ "$1" != windows ] || ext=.exe
    echo "fic-$os-$arch$ext"
}

# The steps still to do by hand, printed when the script stops before them.
remaining_steps() {
    echo "  bin/release.sh $VERSION --finish    # waits for the Release workflow, verifies the assets${BRIDGE_TAG:+, then creates and pushes $BRIDGE_TAG}"
    if [ -n "$BRIDGE_TAG" ]; then
        echo "or by hand: gh run watch on the Release run of $TAG, check the assets and checksums.txt of the release (gh release view $TAG), and only then: git tag -a $BRIDGE_TAG '$TAG^{commit}' -m 'fic 1.5.0: Composer bridge to fic 2' && git push --no-follow-tags origin $BRIDGE_TAG"
    fi
}

# Waits for the Release workflow of $TAG, verifies the published assets,
# then creates and pushes the bridge tag, if any.
finish() {
    local run="" attempt name missing="" host
    echo "Waiting for the Release workflow of $TAG..."
    for attempt in $(seq 1 30); do
        run="$(gh run list --workflow release.yml --branch "$TAG" --event push --limit 1 --json databaseId --jq '.[0].databaseId // empty' 2>/dev/null || true)"
        [ -z "$run" ] || break
        sleep "${FIC_RELEASE_POLL:-10}"
    done
    [ -n "$run" ] || { echo "error: the Release workflow of $TAG did not start.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.} When it has run:" >&2; remaining_steps >&2; exit 1; }
    if ! gh run watch "$run" --exit-status --interval 30 >/dev/null; then
        echo "error: the Release workflow of $TAG failed (gh run view $run --log-failed).${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}" >&2
        exit 1
    fi

    echo "Checking the assets of $TAG..."
    dir="$(mktemp -d)"
    gh release view "$TAG" --json assets --jq '.assets[].name' > "$dir/published" ||
        die "cannot read the release $TAG.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"
    for name in $(expected_assets); do
        grep -qxF "$name" "$dir/published" || missing="$missing $name"
    done
    [ -z "$missing" ] || die "the release $TAG lacks:$missing.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"

    host="$(legacy_name "$(go env GOOS)" "$(go env GOARCH)")"
    gh release download "$TAG" -D "$dir" -p checksums.txt -p "$host" ||
        die "cannot download checksums.txt and $host of $TAG.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"
    for name in $(expected_assets); do
        [ "$name" = checksums.txt ] || grep -Eq "^[0-9a-f]{64} [ *]?$name\$" "$dir/checksums.txt" || missing="$missing $name"
    done
    [ -z "$missing" ] || die "checksums.txt of $TAG does not list:$missing.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"
    (cd "$dir" && sha256 -c --status <(grep -E " [ *]?$host\$" checksums.txt)) ||
        die "$host of $TAG does not match checksums.txt.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"
    chmod 755 "$dir/$host"
    [ "$("$dir/$host" --version)" = "fic $VERSION" ] ||
        die "$host of $TAG does not report fic $VERSION.${BRIDGE_TAG:+ $BRIDGE_TAG was not pushed.}"
    echo "Release $TAG published with every asset."

    if [ -n "$BRIDGE_TAG" ]; then
        git rev-parse -q --verify "refs/tags/$BRIDGE_TAG" >/dev/null || git tag -a "$BRIDGE_TAG" "$TAG^{commit}" -m "fic 1.5.0: Composer bridge to fic 2"
        [ "$(git rev-parse "$BRIDGE_TAG^{commit}")" = "$(git rev-parse "$TAG^{commit}")" ] ||
            die "$BRIDGE_TAG is not on the commit of $TAG: not pushed."
        git push --no-follow-tags origin "refs/tags/$BRIDGE_TAG"
        echo "Pushed $BRIDGE_TAG: Composer installs constrained to ^1 now reach fic 2."
    fi
}

if [ "$MODE" != "--no-push" ]; then
    command -v gh >/dev/null 2>&1 || die "gh (GitHub CLI) is needed to wait for the release and verify it: https://cli.github.com"
    gh auth status >/dev/null 2>&1 || die "gh is not signed in: run gh auth login"
fi
if [ "$MODE" = "--finish" ]; then
    git rev-parse -q --verify "refs/tags/$TAG" >/dev/null || die "tag $TAG does not exist here"
    finish
    exit 0
fi

[ -z "$(git status --porcelain)" ] || die "the working tree is not clean: commit or stash first"
! git rev-parse -q --verify "refs/tags/$TAG" >/dev/null || die "tag $TAG already exists"
grep -q "^## \[$VERSION\]" CHANGELOG.md || die "CHANGELOG.md has no \"## [$VERSION]\" section: write the release notes first"

echo "Checking..."
unformatted="$(gofmt -l cmd internal ./*.go)"
[ -z "$unformatted" ] || die "gofmt needed: $unformatted"
go vet ./...
go test -race ./...

echo "Building for this machine..."
dist="$(mktemp -d)"
FIC_BUILD_TARGETS="$(go env GOOS)/$(go env GOARCH)" FIC_DIST_DIR="$dist" bin/build-release.sh "$VERSION" >/dev/null
for built in "$dist"/fic-*-*; do
    [ "$("$built" --version)" = "fic $VERSION" ] || die "the built binary does not report fic $VERSION"
done

echo "Stamping $VERSION into builds/fic and the skill..."
sed -i.bak "s/^const VERSION = '.*';/const VERSION = '$VERSION';/" builds/fic
sed -i.bak "s/^  version: .*/  version: $VERSION/" skills/fattureincloud/SKILL.md
rm -f builds/fic.bak skills/fattureincloud/SKILL.md.bak
grep -q "^const VERSION = '$VERSION';" builds/fic || die "could not stamp the version into builds/fic"

if [ -n "$(git status --porcelain)" ]; then
    git add builds/fic skills/fattureincloud/SKILL.md
    git commit -m "Release $TAG"
fi
git tag -a "$TAG" -m "fic $VERSION"

if [ "$MODE" = "--no-push" ]; then
    echo "Tagged $TAG (nothing pushed). To publish, in this order:"
    echo "  git push --no-follow-tags origin HEAD && git push --no-follow-tags origin $TAG"
    remaining_steps
    exit 0
fi
git push --no-follow-tags origin HEAD
git push --no-follow-tags origin "refs/tags/$TAG"
echo "Pushed $TAG: the Release workflow publishes it."
finish
