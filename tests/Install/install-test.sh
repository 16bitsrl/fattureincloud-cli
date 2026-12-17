#!/bin/sh
# End-to-end test of the release assets, install.sh, `fic upgrade`, the 1.x
# upgrade path and the Composer shim, against a local fake release server.
# Needs go; the shim part needs php and is skipped without it.

set -eu

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
SERVER_PID=""
cleanup() {
    if [ -n "$SERVER_PID" ]; then kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true; fi
    rm -rf "$WORK"
}
trap cleanup EXIT

fail() {
    echo "FAIL: $1" >&2
    exit 1
}

# No leftover temp files next to the installed binary.
assert_clean() {
    for f in "$1"/.fic-*; do
        if [ -e "$f" ]; then
            ls -la "$1"
            fail "temp files left in $1"
        fi
    done
}

HOST="$(go env GOOS)/$(go env GOARCH)"
OS="$(go env GOOS)"
ARCH="$(go env GOARCH)"
LEGACY_OS=$OS
[ "$OS" = darwin ] && LEGACY_OS=macos
LEGACY_ARCH=x86_64
[ "$ARCH" = arm64 ] && LEGACY_ARCH=aarch64
LEGACY="fic-$LEGACY_OS-$LEGACY_ARCH"

echo "== building fake releases 9.9.8 and 9.9.9 for $HOST"
REL="$WORK/releases"
for v in 9.9.8 9.9.9; do
    FIC_BUILD_TARGETS="$HOST" FIC_DIST_DIR="$REL/v$v" "$ROOT/bin/build-release.sh" "$v" > "$WORK/build-$v.log" 2>&1 ||
        { cat "$WORK/build-$v.log"; fail "build of $v failed"; }
done
for f in "fic_${OS}_${ARCH}.tar.gz" "$LEGACY" fic checksums.txt; do
    [ -f "$REL/v9.9.9/$f" ] || fail "release asset $f missing"
done
grep -q " $LEGACY\$" "$REL/v9.9.9/checksums.txt" || fail "checksums.txt does not list $LEGACY"
grep -q ' fic$' "$REL/v9.9.9/checksums.txt" || fail "checksums.txt does not list the shim"

# 9.9.7: the 9.9.8 files with checksums that do not match.
mkdir "$REL/v9.9.7"
cp "$REL/v9.9.8/"* "$REL/v9.9.7/"
sed 's/^[0-9a-f]*/0000000000000000000000000000000000000000000000000000000000000000/' "$REL/v9.9.8/checksums.txt" > "$REL/v9.9.7/checksums.txt"

(cd "$ROOT" && go build -o "$WORK/fakerelease" ./tests/Install/fakerelease)
"$WORK/fakerelease" -dir "$REL" -latest 9.9.9 -url-file "$WORK/url" &
SERVER_PID=$!
i=0
while [ ! -s "$WORK/url" ]; do
    i=$((i + 1))
    [ $i -lt 100 ] || fail "fake release server did not start"
    sleep 0.1
done
BASE="$(cat "$WORK/url")"
export FIC_DOWNLOAD_BASE="$BASE/releases"
export FIC_RELEASES_API="$BASE/api"
export FIC_NO_UPDATE_CHECK=1
export HOME="$WORK/home"
export FIC_STATE_DIR="$WORK/state"
mkdir -p "$HOME"

echo "== latest release, piped like curl | sh"
FIC_INSTALL_DIR="$WORK/latest" sh < "$ROOT/install.sh" > "$WORK/latest.log" 2>&1 || { cat "$WORK/latest.log"; fail "install of latest failed"; }
[ "$("$WORK/latest/fic" --version)" = "fic 9.9.9" ] || fail "latest is not 9.9.9"
grep -q "Next: fic auth login" "$WORK/latest.log" || fail "no next step"
assert_clean "$WORK/latest"

echo "== pinned version"
FIC_VERSION=v9.9.8 FIC_INSTALL_DIR="$WORK/pinned" sh "$ROOT/install.sh" > "$WORK/pinned.log" 2>&1 || { cat "$WORK/pinned.log"; fail "install of pinned failed"; }
[ "$("$WORK/pinned/fic" --version)" = "fic 9.9.8" ] || fail "pinned version not installed"

echo "== missing version fails cleanly"
if FIC_VERSION=8.8.8 FIC_INSTALL_DIR="$WORK/missing" sh "$ROOT/install.sh" > "$WORK/missing.log" 2>&1; then
    fail "install of a missing version should fail"
fi
[ ! -e "$WORK/missing/fic" ] || fail "a failed install left a binary behind"
assert_clean "$WORK/missing"

echo "== checksum mismatch installs nothing and keeps the old binary"
cp -R "$WORK/pinned" "$WORK/tampered"
if FIC_VERSION=9.9.7 FIC_INSTALL_DIR="$WORK/tampered" sh "$ROOT/install.sh" > "$WORK/tampered.log" 2>&1; then
    fail "install with a wrong checksum should fail"
fi
grep -q "does not match its checksum" "$WORK/tampered.log" || { cat "$WORK/tampered.log"; fail "no checksum error"; }
[ "$("$WORK/tampered/fic" --version)" = "fic 9.9.8" ] || fail "the existing binary was changed"
assert_clean "$WORK/tampered"

echo "== build provenance with gh: checked when possible, a mismatch stops the install"
# A fake gh: FAKE_GH picks how `gh attestation` behaves.
mkdir "$WORK/gh"
cat > "$WORK/gh/gh" <<'GH'
#!/bin/sh
echo "$*" >> "$FAKE_GH_LOG"
case "$1 $2" in
    "auth status") exit 0 ;;
    "attestation --help") [ "$FAKE_GH" != old ] || { echo 'unknown command "attestation" for "gh"' >&2; exit 1; }; exit 0 ;;
    "attestation verify")
        case "$FAKE_GH" in
            ok) echo "Verification succeeded!" ;;
            offline) echo "Error: failed to fetch attestations: dial tcp: lookup api.github.com: no such host" >&2; exit 1 ;;
            mismatch) echo "X No attestations found for subject sha256:0000" >&2; exit 1 ;;
        esac ;;
esac
GH
chmod 755 "$WORK/gh/gh"
# Only system tools on the PATH: no real gh, and no other fic for the
# installer to look at.
provenance() { # $1 behaviour, $2 install folder
    : > "$WORK/gh.log"
    FAKE_GH="$1" FAKE_GH_LOG="$WORK/gh.log" FIC_TEST_PROVENANCE=1 PATH="$WORK/gh:/usr/bin:/bin:/usr/sbin:/sbin" \
        FIC_VERSION=9.9.9 FIC_INSTALL_DIR="$2" sh "$ROOT/install.sh" > "$WORK/gh-$1.log" 2>&1
}
provenance ok "$WORK/gh-ok" || { cat "$WORK/gh-ok.log"; fail "install with a verified provenance"; }
grep -q "Build provenance verified with gh" "$WORK/gh-ok.log" || fail "no provenance message"
grep -q "^attestation verify .*fic_${OS}_${ARCH}.tar.gz --repo 16bitsrl/fattureincloud-cli\$" "$WORK/gh.log" || { cat "$WORK/gh.log"; fail "gh attestation verify not called"; }
provenance old "$WORK/gh-old" || { cat "$WORK/gh-old.log"; fail "install with a gh without attestation"; }
grep -q "Build provenance not checked" "$WORK/gh-old.log" || fail "no notice for an old gh"
! grep -q "^attestation verify" "$WORK/gh.log" || fail "an old gh was asked to verify"
[ "$("$WORK/gh-old/fic" --version)" = "fic 9.9.9" ] || fail "old gh: not installed"
provenance offline "$WORK/gh-offline" || { cat "$WORK/gh-offline.log"; fail "install when gh cannot check"; }
grep -q "Build provenance not checked" "$WORK/gh-offline.log" || fail "no notice when gh cannot check"
grep -q "no such host" "$WORK/gh-offline.log" || fail "gh's reason not shown"
[ "$("$WORK/gh-offline/fic" --version)" = "fic 9.9.9" ] || fail "offline gh: not installed"
if provenance mismatch "$WORK/gh-mismatch"; then
    fail "installed a file without a valid provenance"
fi
grep -q "No attestations found" "$WORK/gh-mismatch.log" || fail "gh's reason not shown for a mismatch"
grep -q "nothing was installed" "$WORK/gh-mismatch.log" || fail "no error for a mismatch"
[ ! -e "$WORK/gh-mismatch/fic" ] || fail "a provenance mismatch left a binary behind"

echo "== fic upgrade --check, then fic upgrade to the latest"
"$WORK/pinned/fic" upgrade --check --json | grep -q '"update_available":true' || fail "upgrade --check"
"$WORK/pinned/fic" upgrade > "$WORK/upgrade.log" 2>&1 || { cat "$WORK/upgrade.log"; fail "fic upgrade failed"; }
[ "$("$WORK/pinned/fic" --version)" = "fic 9.9.9" ] || fail "fic upgrade did not install 9.9.9"
assert_clean "$WORK/pinned"
"$WORK/pinned/fic" upgrade 9.9.7 > "$WORK/upgrade-bad.log" 2>&1 && fail "upgrade with a wrong checksum should fail"
[ "$("$WORK/pinned/fic" --version)" = "fic 9.9.9" ] || fail "failed upgrade changed the binary"

echo "== fic 1.x upgrade path: raw $LEGACY verified against checksums.txt"
# What `fic upgrade` in 1.4.x does: download the raw asset and checksums.txt,
# compare SHA-256, rename over itself.
mkdir "$WORK/v1"
curl -fsSL -o "$WORK/v1/new" "$FIC_DOWNLOAD_BASE/download/v9.9.9/$LEGACY"
curl -fsSL -o "$WORK/v1/checksums.txt" "$FIC_DOWNLOAD_BASE/download/v9.9.9/checksums.txt"
expected="$(awk -v f="$LEGACY" '$2 == f { print $1 }' "$WORK/v1/checksums.txt")"
if command -v sha256sum >/dev/null 2>&1; then actual="$(sha256sum "$WORK/v1/new" | cut -d' ' -f1)"; else actual="$(shasum -a 256 "$WORK/v1/new" | cut -d' ' -f1)"; fi
[ -n "$expected" ] && [ "$expected" = "$actual" ] || fail "legacy asset checksum"
chmod 755 "$WORK/v1/new"
[ "$("$WORK/v1/new" --version)" = "fic 9.9.9" ] || fail "legacy asset does not run"

if ! command -v php >/dev/null 2>&1; then
    echo "== php not found: skipping the Composer shim tests"
    echo "OK"
    exit 0
fi

# A copy of the shim pinned to version $1, at path $2.
shim() {
    mkdir -p "$(dirname "$2")"
    sed "s/^const VERSION = '.*';/const VERSION = '$1';/" "$ROOT/builds/fic" > "$2"
    chmod 755 "$2"
}

echo "== Composer shim installs the native fic once, then passes argv, output and exit codes"
SHIM="$WORK/composer/vendor/16bitsrl/fattureincloud-cli/builds/fic"
shim 9.9.9 "$SHIM"
export FIC_INSTALL_DIR="$WORK/shim-bin"
php "$SHIM" --version > "$WORK/shim.out" 2> "$WORK/shim.err" || { cat "$WORK/shim.err"; fail "shim first run"; }
[ "$(cat "$WORK/shim.out")" = "fic 9.9.9" ] || fail "shim stdout: $(cat "$WORK/shim.out")"
grep -q "installing the native fic 9.9.9" "$WORK/shim.err" || fail "no install message"
grep -q "composer global remove 16bitsrl/fattureincloud-cli" "$WORK/shim.err" || fail "no Composer notice"
[ "$(head -c 2 "$WORK/shim-bin/fic")" != "#!" ] || fail "the installed fic is a script"
assert_clean "$WORK/shim-bin"

php "$SHIM" version --json > "$WORK/shim.out" 2> "$WORK/shim.err" || fail "shim second run"
grep -q '"version":"9.9.9"' "$WORK/shim.out" || fail "argv not passed: $(cat "$WORK/shim.out")"
[ ! -s "$WORK/shim.err" ] || fail "second run printed on stderr: $(cat "$WORK/shim.err")"

set +e
php "$SHIM" no-such-command > /dev/null 2>&1
code=$?
php -d disable_functions=pcntl_exec "$SHIM" no-such-command > /dev/null 2>&1
code2=$?
php "$SHIM" upgrade > /dev/null 2> "$WORK/shim.err"
code3=$?
FIC_SHIM_ACTIVE=1 php "$SHIM" --version > /dev/null 2>&1
code4=$?
set -e
[ $code = 2 ] || fail "exit code not passed through (pcntl_exec): $code"
[ $code2 = 2 ] || fail "exit code not passed through (proc_open): $code2"
if [ $code3 != 1 ] || ! grep -q "composer global require 16bitsrl/fattureincloud-cli:^2" "$WORK/shim.err"; then
    fail "fic upgrade under Composer should point to Composer"
fi
[ $code4 = 1 ] || fail "recursion guard"

echo "== Composer shim with a wrong checksum installs nothing"
shim 9.9.7 "$WORK/composer2/vendor/x/builds/fic"
if FIC_INSTALL_DIR="$WORK/shim-bad" php "$WORK/composer2/vendor/x/builds/fic" --version > /dev/null 2> "$WORK/shim.err"; then
    fail "shim installed a tampered binary"
fi
grep -q "does not match its checksum" "$WORK/shim.err" || fail "no checksum error from the shim"
[ ! -e "$WORK/shim-bad/fic" ] || fail "shim left a binary behind"
assert_clean "$WORK/shim-bad"

# $1 holds exactly one JSON error object (the envelope of the native fic).
assert_json_error() {
    [ "$(wc -l < "$1" | tr -d ' ')" = 1 ] || { cat "$1"; fail "stderr is not one line"; }
    # shellcheck disable=SC2016
    php -r '$d = json_decode(file_get_contents($argv[1]), true); exit(is_string($d["error"]["kind"] ?? null) && is_string($d["error"]["message"] ?? null) ? 0 : 1);' "$1" ||
        { cat "$1"; fail "stderr is not a JSON error"; }
}

echo "== Composer shim with --json: no plain notices, failures as one JSON error"
shim 9.9.9 "$WORK/composer3/vendor/x/builds/fic"
FIC_STATE_DIR="$WORK/state-json" FIC_INSTALL_DIR="$WORK/shim-json" php "$WORK/composer3/vendor/x/builds/fic" version --json > "$WORK/shim.out" 2> "$WORK/shim.err" ||
    { cat "$WORK/shim.err"; fail "shim first run with --json"; }
grep -q '"version":"9.9.9"' "$WORK/shim.out" || fail "shim --json stdout: $(cat "$WORK/shim.out")"
[ ! -s "$WORK/shim.err" ] || fail "shim printed notices with --json: $(cat "$WORK/shim.err")"
# The Composer notice waits for a run without --json.
FIC_STATE_DIR="$WORK/state-json" FIC_INSTALL_DIR="$WORK/shim-json" php "$WORK/composer3/vendor/x/builds/fic" --version > /dev/null 2> "$WORK/shim.err"
grep -q "composer global remove 16bitsrl/fattureincloud-cli" "$WORK/shim.err" || fail "Composer notice lost after a --json run"
if FIC_STATE_DIR="$WORK/state-json" FIC_INSTALL_DIR="$WORK/shim-json-bad" php "$WORK/composer2/vendor/x/builds/fic" --json version > /dev/null 2> "$WORK/shim.err"; then
    fail "shim installed a tampered binary"
fi
assert_json_error "$WORK/shim.err"
grep -q "does not match its checksum" "$WORK/shim.err" || fail "no checksum error in the JSON error"

echo "== Composer shim downloads only over https (plain http only from this machine)"
HOSTPORT="${BASE#http://}"
for insecure in "http://example.com/releases" "file://$REL" "ftp://example.com/releases" "http://localhost:pw@$HOSTPORT/releases" "http://127.0.0.1.example.com/releases"; do
    if FIC_DOWNLOAD_BASE="$insecure" FIC_INSTALL_DIR="$WORK/shim-insecure" php "$WORK/composer3/vendor/x/builds/fic" --version > /dev/null 2> "$WORK/shim.err"; then
        fail "shim downloaded from $insecure"
    fi
    grep -q "FIC_DOWNLOAD_BASE must be an https:// URL" "$WORK/shim.err" || { cat "$WORK/shim.err"; fail "no error for $insecure"; }
    [ ! -e "$WORK/shim-insecure/fic" ] || fail "shim installed from $insecure"
done
FIC_DOWNLOAD_BASE="file://$REL" FIC_INSTALL_DIR="$WORK/shim-insecure" php "$WORK/composer3/vendor/x/builds/fic" --version --json > /dev/null 2> "$WORK/shim.err" &&
    fail "shim downloaded from file:// with --json"
assert_json_error "$WORK/shim.err"

echo "== Composer shim checks every redirect"
# $1 is the download base, $2 the install folder.
shim_from() {
    FIC_DOWNLOAD_BASE="$1" FIC_INSTALL_DIR="$2" php "$WORK/composer3/vendor/x/builds/fic" --version > /dev/null 2> "$WORK/shim.err"
}
shim_from "$BASE/redirect/http/$HOSTPORT/releases" "$WORK/shim-redirect" || { cat "$WORK/shim.err"; fail "shim did not follow a redirect to this machine"; }
[ "$("$WORK/shim-redirect/fic" --version)" = "fic 9.9.9" ] || fail "shim after a redirect: not installed"
for bad in "redirect/http/localhost:pw@$HOSTPORT/releases" "loop/releases"; do
    if shim_from "$BASE/$bad" "$WORK/shim-bad-redirect"; then
        fail "shim followed $bad"
    fi
    grep -q "could not download" "$WORK/shim.err" || { cat "$WORK/shim.err"; fail "no download error for $bad"; }
    [ ! -e "$WORK/shim-bad-redirect/fic" ] || fail "shim installed through $bad"
done

echo "== 1.x PHAR download: the shim replaces itself with the native fic"
unset FIC_INSTALL_DIR
shim 9.9.9 "$WORK/phar/bin/fic"
"$WORK/phar/bin/fic" --version > "$WORK/shim.out" 2> "$WORK/shim.err" || { cat "$WORK/shim.err"; fail "standalone shim"; }
[ "$(cat "$WORK/shim.out")" = "fic 9.9.9" ] || fail "standalone shim stdout"
[ "$(head -c 2 "$WORK/phar/bin/fic")" != "#!" ] || fail "the shim did not replace itself"
[ "$("$WORK/phar/bin/fic" --version)" = "fic 9.9.9" ] || fail "replaced binary does not run"

# Run with php, a launcher must stay PHP: php would print a native binary as
# text. It installs the native fic in the standard place and says where.
# $1 is the launcher, $2 its home folder, $3 where the native fic goes
# (default $2/.local/bin/fic).
assert_stays_launcher() {
    native="${3:-$2/.local/bin/fic}"
    for run in 1 2; do
        HOME="$2" FIC_STATE_DIR="$2/state" php "$1" --version > "$WORK/shim.out" 2> "$WORK/shim.err" ||
            { cat "$WORK/shim.err"; fail "php $1 (run $run)"; }
        [ "$(cat "$WORK/shim.out")" = "fic 9.9.9" ] || fail "php $1 (run $run) stdout: $(head -c 200 "$WORK/shim.out")"
        [ "$(head -c 2 "$1")" = "#!" ] || fail "php $1 (run $run) replaced the launcher"
        if [ $run = 1 ]; then
            grep -q "installed in $native" "$WORK/shim.err" || fail "php $1: no notice of the native fic: $(cat "$WORK/shim.err")"
        else
            [ ! -s "$WORK/shim.err" ] || fail "php $1 (run $run) printed on stderr: $(cat "$WORK/shim.err")"
        fi
    done
    [ "$("$native" --version)" = "fic 9.9.9" ] || fail "native fic of $1 does not run"
    assert_clean "$(dirname "$native")"
}

echo "== 1.x PHAR named fic.phar, run with php twice: stays a launcher"
shim 9.9.9 "$WORK/phar2/fic.phar"
assert_stays_launcher "$WORK/phar2/fic.phar" "$WORK/home-phar2"

echo "== 1.x PHAR copy that is not executable, run with php twice: stays a launcher"
shim 9.9.9 "$WORK/phar3/fic"
chmod 644 "$WORK/phar3/fic"
assert_stays_launcher "$WORK/phar3/fic" "$WORK/home-phar3"

echo "== 1.x PHAR copy that is not executable in ~/.local/bin, run with php twice: stays a launcher"
shim 9.9.9 "$WORK/home-phar4/.local/bin/fic"
chmod 644 "$WORK/home-phar4/.local/bin/fic"
assert_stays_launcher "$WORK/home-phar4/.local/bin/fic" "$WORK/home-phar4" "$WORK/home-phar4/.local/share/fic/bin/fic"

echo "== FIC_INSTALL_DIR on the folder of a launcher run with php: refused, the launcher stays"
shim 9.9.9 "$WORK/phar5/fic"
chmod 644 "$WORK/phar5/fic"
if FIC_INSTALL_DIR="$WORK/phar5" HOME="$WORK/home-phar5" FIC_STATE_DIR="$WORK/home-phar5/state" php "$WORK/phar5/fic" --version > /dev/null 2> "$WORK/shim.err"; then
    fail "the launcher installed the native fic over itself"
fi
grep -q "FIC_INSTALL_DIR" "$WORK/shim.err" || { cat "$WORK/shim.err"; fail "no error for FIC_INSTALL_DIR on the launcher"; }
[ "$(head -c 2 "$WORK/phar5/fic")" = "#!" ] || fail "FIC_INSTALL_DIR on the launcher replaced it"

echo "OK"
