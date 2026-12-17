package upgradecmd_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/16bitsrl/fattureincloud-cli/internal/clitest"
	"github.com/16bitsrl/fattureincloud-cli/internal/release"
)

// fakeReleases is a GitHub stand-in: the releases API and the download
// URLs, with one archive per version for this platform.
type fakeReleases struct {
	srv      *httptest.Server
	versions []string
	files    map[string][]byte // "v2.1.0/fic_linux_arm64.tar.gz" -> bytes
	requests []string
}

var asset = release.ArchiveName("linux", runtime.GOARCH) // clitest runs as linux

func newFakeReleases(t *testing.T, versions ...string) *fakeReleases {
	f := &fakeReleases{versions: versions, files: map[string][]byte{}}
	for _, v := range versions {
		f.publish(t, v, fakeBinary(v))
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests = append(f.requests, r.URL.Path)
		switch {
		case r.URL.Path == "/api/releases":
			var list []map[string]any
			for _, v := range f.versions {
				list = append(list, map[string]any{"tag_name": "v" + v, "draft": false, "prerelease": false,
					"assets": []map[string]string{{"name": asset}, {"name": "checksums.txt"}}})
			}
			// A newer draft, prerelease and release without our asset are skipped.
			list = append(list,
				map[string]any{"tag_name": "v9.0.0", "draft": true, "assets": []map[string]string{{"name": asset}, {"name": "checksums.txt"}}},
				map[string]any{"tag_name": "v9.1.0-rc.1", "prerelease": true, "assets": []map[string]string{{"name": asset}, {"name": "checksums.txt"}}},
				map[string]any{"tag_name": "v9.2.0", "assets": []map[string]string{{"name": "checksums.txt"}}},
			)
			json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(r.URL.Path, "/releases/download/"):
			data, ok := f.files[strings.TrimPrefix(r.URL.Path, "/releases/download/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeReleases) publish(t *testing.T, version string, binary []byte) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string][]byte{"README.md": []byte("readme"), "fic": binary} {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write(body)
	}
	tw.Close()
	gz.Close()
	sum := sha256.Sum256(buf.Bytes())
	f.files["v"+version+"/"+asset] = buf.Bytes()
	f.files["v"+version+"/checksums.txt"] = []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
}

// fakeBinary is a tiny executable that reports a version.
func fakeBinary(version string) []byte {
	return []byte("#!/bin/sh\necho 'fic " + version + "'\n")
}

func setup(t *testing.T, installed string, versions ...string) (*clitest.Env, *fakeReleases, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake release binaries are shell scripts")
	}
	f := newFakeReleases(t, versions...)
	e := clitest.New(t)
	e.Version = installed
	exe := filepath.Join(t.TempDir(), "fic")
	if err := os.WriteFile(exe, fakeBinary(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	e.Vars["FIC_RELEASES_API"] = f.srv.URL + "/api"
	e.Vars["FIC_DOWNLOAD_BASE"] = f.srv.URL + "/releases"
	e.Vars["FIC_UPGRADE_EXECUTABLE"] = exe
	return e, f, exe
}

func installedVersion(t *testing.T, exe string) string {
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func leftovers(t *testing.T, exe string) []string {
	entries, _ := os.ReadDir(filepath.Dir(exe))
	var names []string
	for _, e := range entries {
		if e.Name() != "fic" {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestUpgradeInstallsTheLatestRelease(t *testing.T) {
	e, _, exe := setup(t, "2.0.0", "2.0.0", "2.1.0", "2.0.5")
	r := e.Run("upgrade", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil || out["current"] != "2.1.0" || out["previous"] != "2.0.0" || out["upgraded"] != true {
		t.Fatalf("stdout %q", r.Stdout)
	}
	if got := installedVersion(t, exe); !strings.Contains(got, "fic 2.1.0") {
		t.Fatalf("binary not replaced: %q", got)
	}
	if fi, _ := os.Stat(exe); fi.Mode().Perm()&0o111 == 0 {
		t.Fatal("new binary is not executable")
	}
	if l := leftovers(t, exe); len(l) != 0 {
		t.Fatalf("leftover files: %v", l)
	}
}

func TestUpgradeToAPinnedVersionEvenIfOlder(t *testing.T) {
	e, _, exe := setup(t, "2.1.0", "2.0.0", "2.1.0")
	r := e.Run("update", "v2.0.0")
	if r.Code != 0 || !strings.Contains(r.Stderr, "Upgraded fic 2.1.0 to 2.0.0") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") {
		t.Fatal("pinned version not installed")
	}
}

func TestUpgradeWhenAlreadyUpToDateChangesNothing(t *testing.T) {
	e, f, exe := setup(t, "2.1.0", "2.0.0", "2.1.0")
	r := e.Run("self-update")
	if r.Code != 0 || !strings.Contains(r.Stderr, "fic 2.1.0 is up to date") {
		t.Fatalf("got %+v", r)
	}
	for _, p := range f.requests {
		if strings.HasPrefix(p, "/releases/download/") {
			t.Fatalf("downloaded %s while up to date", p)
		}
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.1.0") {
		t.Fatal("binary changed")
	}
}

func TestChecksumMismatchLeavesTheBinaryUntouched(t *testing.T) {
	e, f, exe := setup(t, "2.0.0", "2.0.0", "2.1.0")
	f.files["v2.1.0/checksums.txt"] = []byte(strings.Repeat("0", 64) + "  " + asset + "\n")
	r := e.Run("upgrade")
	if r.Code != 1 || !strings.Contains(r.Stderr, "does not match its checksum") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") {
		t.Fatal("binary replaced despite checksum mismatch")
	}
	if l := leftovers(t, exe); len(l) != 0 {
		t.Fatalf("leftover files: %v", l)
	}
}

func TestBinaryReportingTheWrongVersionIsNotInstalled(t *testing.T) {
	e, f, exe := setup(t, "2.0.0", "2.0.0")
	f.publish(t, "2.1.0", fakeBinary("2.0.9"))
	f.versions = append(f.versions, "2.1.0")
	r := e.Run("upgrade")
	if r.Code != 1 || !strings.Contains(r.Stderr, "did not start correctly") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") || len(leftovers(t, exe)) != 0 {
		t.Fatal("binary changed or leftovers")
	}
}

func TestMissingVersionFailsCleanly(t *testing.T) {
	e, _, exe := setup(t, "2.0.0", "2.0.0")
	r := e.Run("upgrade", "7.7.7", "--json")
	if r.Code != 1 || r.Stdout != "" {
		t.Fatalf("got %+v", r)
	}
	var env struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(r.Stderr), &env); err != nil || env.Error["kind"] != "not_found" {
		t.Fatalf("stderr %q", r.Stderr)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") || len(leftovers(t, exe)) != 0 {
		t.Fatal("binary changed or leftovers")
	}
}

func TestCheckReportsAvailableUpdateAsJSON(t *testing.T) {
	e, f, _ := setup(t, "2.0.0", "2.0.0", "2.1.0")
	r := e.Run("upgrade", "--check", "--json")
	if r.Code != 0 {
		t.Fatalf("got %+v", r)
	}
	var out map[string]any
	json.Unmarshal([]byte(r.Stdout), &out)
	if out["current"] != "2.0.0" || out["latest"] != "2.1.0" || out["update_available"] != true {
		t.Fatalf("stdout %q", r.Stdout)
	}
	for _, p := range f.requests {
		if strings.HasPrefix(p, "/releases/download/") {
			t.Fatal("--check downloaded something")
		}
	}

	e.Version = "2.1.0"
	r = e.Run("upgrade", "--check")
	if r.Code != 0 || r.Stdout != "fic 2.1.0 is up to date.\n" {
		t.Fatalf("got %+v", r)
	}
}

func TestDevBuildIsNeverOlderAndRefusesToUpgrade(t *testing.T) {
	e, _, exe := setup(t, "dev", "2.1.0")
	r := e.Run("upgrade", "--check", "--json")
	if r.Code != 0 || !strings.Contains(r.Stdout, `"update_available":false`) {
		t.Fatalf("got %+v", r)
	}
	r = e.Run("upgrade", "2.1.0")
	if r.Code != 1 || !strings.Contains(r.Stderr, "development build") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic dev") {
		t.Fatal("binary changed")
	}
}

func TestComposerInstallIsLeftToComposer(t *testing.T) {
	e, _, exe := setup(t, "2.0.0", "2.0.0", "2.1.0")
	e.Vars["FIC_INSTALLED_WITH"] = "composer"
	r := e.Run("upgrade")
	if r.Code != 1 || !strings.Contains(r.Stderr, "composer global require 16bitsrl/fattureincloud-cli:^2") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") {
		t.Fatal("binary changed")
	}
}

func TestRateLimitIsReportedAsAFailure(t *testing.T) {
	e := clitest.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	}))
	defer srv.Close()
	e.Vars["FIC_RELEASES_API"] = srv.URL
	r := e.Run("upgrade", "--check")
	if r.Code != 1 || !strings.Contains(r.Stderr, "rate limit") {
		t.Fatalf("got %+v", r)
	}
}

func TestReadOnlyFolderSuggestsReinstalling(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	e, _, exe := setup(t, "2.0.0", "2.0.0", "2.1.0")
	dir := filepath.Dir(exe)
	os.Chmod(dir, 0o555)
	defer os.Chmod(dir, 0o755)
	r := e.Run("upgrade")
	if r.Code != 1 || !strings.Contains(r.Stderr, "Reinstall with the one-liner") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(installedVersion(t, exe), "fic 2.0.0") {
		t.Fatal("binary changed")
	}
}

// Found running the real Composer path: the refusal must not depend on
// reaching GitHub first.
func TestComposerRefusalNeedsNoNetwork(t *testing.T) {
	e := clitest.New(t)
	e.Vars["FIC_INSTALLED_WITH"] = "composer"
	e.Vars["FIC_RELEASES_API"] = "http://127.0.0.1:1"
	e.Vars["FIC_DOWNLOAD_BASE"] = "http://127.0.0.1:1"
	r := e.Run("upgrade")
	if r.Code != 1 || !strings.Contains(r.Stderr, "composer global require 16bitsrl/fattureincloud-cli:^2") {
		t.Fatalf("got %+v", r)
	}
}
