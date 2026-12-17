package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.1", "2.0.0", -1},
		{"2.0.0", "2.0.0", 0},
		{"v2.0.1", "2.0.0", 1},
		{"2.10.0", "2.9.9", 1},
		{"2.0.0-rc.1", "2.0.0", -1},
		{"2.0.0-rc.2", "2.0.0-rc.10", -1},
		{"2.0.0-alpha", "2.0.0-alpha.1", -1},
		{"2.0.0-rc.1", "2.0.0-beta", 1},
	}
	for _, c := range cases {
		a, ok1 := ParseVersion(c.a)
		b, ok2 := ParseVersion(c.b)
		if !ok1 || !ok2 {
			t.Fatalf("parse %q %q", c.a, c.b)
		}
		if got := a.Compare(b); got != c.want {
			t.Errorf("%s vs %s = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	for _, bad := range []string{"dev", "", "1.2", "1.2.x", "01.2.3"} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestDevBuildIsNeverOlder(t *testing.T) {
	if IsNewer("9.9.9", "dev") {
		t.Fatal("dev counted as older")
	}
	if !IsNewer("2.0.1", "2.0.0") || IsNewer("2.0.0", "2.0.0") || IsNewer("1.9.0", "2.0.0") {
		t.Fatal("IsNewer wrong")
	}
}

func TestLocalBuildsAreNotReleases(t *testing.T) {
	for _, v := range []string{
		"dev",
		"1.4.2-0.20261217143447-de720183209a",       // go build in a checkout after a tag
		"0.0.0-20261217143447-de720183209a",         // no tag before the commit
		"2.0.0-rc.2.0.20261217143447-de720183209a",  // after a prerelease tag
		"1.4.2-0.20261217143447-de720183209a+dirty", // uncommitted changes
		"2.0.0+dirty",
	} {
		if IsRelease(v) {
			t.Errorf("%q counted as a release", v)
		}
		if IsNewer("9.9.9", v) {
			t.Errorf("%q counted as older than a release", v)
		}
	}
	for _, v := range []string{"2.0.0", "2.0.0-rc.2", "v2.1.0"} {
		if !IsRelease(v) {
			t.Errorf("%q not a release", v)
		}
	}
}

func TestAssetNames(t *testing.T) {
	cases := map[[2]string][2]string{
		{"darwin", "arm64"}:  {"fic_darwin_arm64.tar.gz", "fic-macos-aarch64"},
		{"darwin", "amd64"}:  {"fic_darwin_amd64.tar.gz", "fic-macos-x86_64"},
		{"linux", "amd64"}:   {"fic_linux_amd64.tar.gz", "fic-linux-x86_64"},
		{"linux", "arm64"}:   {"fic_linux_arm64.tar.gz", "fic-linux-aarch64"},
		{"windows", "amd64"}: {"fic_windows_amd64.zip", "fic-windows-x86_64.exe"},
		{"windows", "arm64"}: {"fic_windows_arm64.zip", "fic-windows-aarch64.exe"},
	}
	for p, want := range cases {
		if got := ArchiveName(p[0], p[1]); got != want[0] {
			t.Errorf("ArchiveName%v = %s", p, got)
		}
		if got := LegacyName(p[0], p[1]); got != want[1] {
			t.Errorf("LegacyName%v = %s", p, got)
		}
	}
	if LegacyName("freebsd", "amd64") != "" {
		t.Error("unsupported platform has a legacy name")
	}
}

func TestExpectedChecksum(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	manifest := []byte(strings.Repeat("0", 64) + "  fic_linux_amd64.tar.gz.sig\n" +
		strings.ToUpper(sum) + " *fic_linux_amd64.tar.gz\r\n" + "garbage\n")
	got, err := ExpectedChecksum(manifest, "fic_linux_amd64.tar.gz")
	if err != nil || got != sum {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := ExpectedChecksum(manifest, "fic_darwin_arm64.tar.gz"); err == nil {
		t.Fatal("missing entry accepted")
	}
	if _, err := ExpectedChecksum([]byte("xyz  fic\n"), "fic"); err == nil {
		t.Fatal("malformed checksum accepted")
	}
}

func tarGz(t *testing.T, entries map[string]string, typ byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		h := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: typ}
		if typ == tar.TypeSymlink {
			h.Size, h.Linkname = 0, "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractTakesOnlyTheBinaryAtTheRoot(t *testing.T) {
	data := tarGz(t, map[string]string{
		"../fic":          "evil",
		"/fic":            "evil",
		"completions/fic": "nope",
		"README.md":       "readme",
		"./fic":           "BINARY",
	}, tar.TypeReg)
	var out bytes.Buffer
	if err := ExtractBinary("x.tar.gz", data, "fic", &out, 1<<20); err != nil || out.String() != "BINARY" {
		t.Fatalf("got %q %v", out.String(), err)
	}

	onlyTraversal := tarGz(t, map[string]string{"../fic": "evil", "a/../fic": "evil"}, tar.TypeReg)
	out.Reset()
	if err := ExtractBinary("x.tar.gz", onlyTraversal, "fic", &out, 1<<20); !errors.Is(err, errNotFound) || out.Len() != 0 {
		t.Fatalf("path traversal entry extracted: %v %q", err, out.String())
	}

	link := tarGz(t, map[string]string{"fic": ""}, tar.TypeSymlink)
	if err := ExtractBinary("x.tar.gz", link, "fic", &out, 1<<20); err == nil {
		t.Fatal("symlink accepted")
	}

	big := tarGz(t, map[string]string{"fic": strings.Repeat("x", 100)}, tar.TypeReg)
	if err := ExtractBinary("x.tar.gz", big, "fic", &out, 10); err == nil {
		t.Fatal("size limit ignored")
	}
}

func TestExtractZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{"..\\fic.exe": "evil", "fic.exe": "EXE", "README.md": "r"} {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	var out bytes.Buffer
	if err := ExtractBinary("fic_windows_amd64.zip", buf.Bytes(), "fic.exe", &out, 1<<20); err != nil || out.String() != "EXE" {
		t.Fatalf("got %q %v", out.String(), err)
	}
}

func TestDetectPackageManagers(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		exe, version string
		vars         map[string]string
		manager      string
	}{
		{"/home/u/.local/bin/fic", "2.0.0", nil, ""},
		{"/home/u/.local/bin/fic", "2.0.0", map[string]string{"FIC_INSTALLED_WITH": "composer"}, ManagerComposer},
		{"/opt/homebrew/Cellar/fic/2.0.0/bin/fic", "2.0.0", nil, ManagerHomebrew},
		// go install is not supported: a release copied there upgrades itself.
		{"/home/u/go/bin/fic", "2.0.0", map[string]string{"HOME": "/home/u"}, ""},
		{"/home/u/go/bin/fic", "1.4.2-0.20261217143447-de720183209a", map[string]string{"HOME": "/home/u"}, ManagerSource},
		{"C:/Users/u/scoop/apps/fic/current/fic.exe", "2.0.0", nil, ManagerScoop},
		{"/home/u/.local/bin/fic", "dev", nil, ManagerSource},
	}
	for _, c := range cases {
		got := Detect(c.exe, c.version, env(c.vars))
		if got.Manager != c.manager {
			t.Errorf("%s %v: manager %q, want %q", c.exe, c.vars, got.Manager, c.manager)
		}
		if c.manager != "" && got.Command == "" {
			t.Errorf("%s: no command", c.exe)
		}
	}
}

func TestWindowsSwapParksTheRunningExeAndCleansUpLater(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "fic.exe")
	newer := filepath.Join(dir, ".fic-new-1.exe")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(newer, []byte("new"), 0o755)
	if err := swap(newer, exe, "windows"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("exe = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, OldName)); string(b) != "old" {
		t.Fatalf("parked = %q", b)
	}
	CleanupOld(exe)
	if _, err := os.Stat(filepath.Join(dir, OldName)); !os.IsNotExist(err) {
		t.Fatal("parked exe not cleaned up")
	}

	// The move fails: the old exe is put back.
	if err := swap(filepath.Join(dir, "missing.exe"), exe, "windows"); err == nil {
		t.Fatal("swap of a missing file succeeded")
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("not rolled back: %q", b)
	}
}
