#!/usr/bin/env bash
#
# Release fic X.Y.Z in one action:
#
#   bin/release.sh X.Y.Z [--no-push]
#
# 1. checks: clean tree, new tag, CHANGELOG.md has a "## [X.Y.Z]" section
# 2. runs gofmt, go vet and go test -race, builds the release for this machine and
#    checks the binary reports X.Y.Z
# 3. stamps the version into the Composer shim (builds/fic: the native
#    version Composer users get) and into the skill metadata, and commits
#    "Release vX.Y.Z" when they changed
# 4. tags vX.Y.Z and pushes branch and tag
#
# The tag is the version: CI (.github/workflows/release.yml) builds every
# platform from it with -X main.version, attests and publishes the release
# with the CHANGELOG section as notes. A suffix (2.1.0-rc.1) makes a
# prerelease.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:-}"
VERSION="${VERSION#v}"
NO_PUSH="${2:-}"

die() {
    echo "error: $*" >&2
    exit 1
}

[ -n "$VERSION" ] || die "usage: bin/release.sh X.Y.Z [--no-push]"
[ -z "$NO_PUSH" ] || [ "$NO_PUSH" = "--no-push" ] || die "unknown option $NO_PUSH"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "the version must look like X.Y.Z or X.Y.Z-rc.1"

TAG="v$VERSION"
cd "$ROOT"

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
trap 'rm -rf "$dist"' EXIT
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

# fic 1.x Composer installs are constrained to ^1: a v1.5.0 tag on the 2.0.0
# commit (same shim) lets `composer global update` bring them to 2.x. The
# Release workflow publishes nothing for v1.x tags.
BRIDGE_TAG=""
if [ "$VERSION" = "2.0.0" ] && ! git rev-parse -q --verify "refs/tags/v1.5.0" >/dev/null; then
    BRIDGE_TAG="v1.5.0"
    git tag -a "$BRIDGE_TAG" -m "fic 1.5.0: Composer bridge to fic 2"
fi

if [ "$NO_PUSH" != "--no-push" ]; then
    git push origin HEAD
    git push origin "$TAG"
    [ -z "$BRIDGE_TAG" ] || git push origin "$BRIDGE_TAG"
    echo "Pushed $TAG: the Release workflow publishes it."
else
    echo "Tagged $TAG (not pushed). Push with: git push origin HEAD && git push origin $TAG"
fi
