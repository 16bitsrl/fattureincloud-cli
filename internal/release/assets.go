// Package release finds fic releases on GitHub, verifies their checksums and
// replaces the running binary. It also tells how fic was installed, so
// package-manager installs are left to their manager.
package release

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"
)

// Repo is the GitHub repository that publishes fic.
const Repo = "16bitsrl/fattureincloud-cli"

// ChecksumsFile lists the SHA-256 of every asset of a release.
const ChecksumsFile = "checksums.txt"

// ArchiveName is the release asset for a platform:
// fic_<os>_<arch>.tar.gz, .zip on Windows.
func ArchiveName(goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "fic_" + goos + "_" + goarch + ext
}

// BinaryName is the executable inside the archive.
func BinaryName(goos string) string {
	if goos == "windows" {
		return "fic.exe"
	}
	return "fic"
}

// LegacyName is the raw binary name fic 1.x downloads in `fic upgrade`
// (fic-macos-aarch64, fic-windows-x86_64.exe, ...). Releases keep publishing
// it so 1.x installs move to 2.x on their own. Empty when unsupported.
func LegacyName(goos, goarch string) string {
	os := map[string]string{"darwin": "macos", "linux": "linux", "windows": "windows"}[goos]
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	if os == "" || arch == "" {
		return ""
	}
	name := "fic-" + os + "-" + arch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// ExpectedChecksum returns the lowercase SHA-256 listed for name in a
// sha256sum-style manifest ("<hex>  name" or "<hex> *name").
func ExpectedChecksum(manifest []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(manifest))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 {
			continue
		}
		if strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
			return "", fmt.Errorf("the checksum for %s in %s is malformed", name, ChecksumsFile)
		}
		return sum, nil
	}
	return "", fmt.Errorf("%s has no checksum for %s", ChecksumsFile, name)
}
