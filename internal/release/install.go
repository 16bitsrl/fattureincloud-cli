package release

import (
	"os"
	"path/filepath"
	"strings"
)

// Install managers that update fic instead of `fic upgrade`.
const (
	ManagerComposer = "composer"
	ManagerHomebrew = "homebrew"
	ManagerGo       = "go"
	ManagerScoop    = "scoop"
	ManagerWinGet   = "winget"
	ManagerNix      = "nix"
	ManagerSource   = "source"
)

// Installation is where the running fic lives and what updates it.
type Installation struct {
	// Path is the executable, symlinks resolved.
	Path string
	// Manager is empty when `fic upgrade` may replace Path.
	Manager string
	// Command is what updates this copy when Manager is set.
	Command string
}

// ComposerPackage is the package name 1.x users required with Composer.
const ComposerPackage = "16bitsrl/fattureincloud-cli"

// Detect tells how fic was installed. exe is the executable path (already
// resolved through symlinks), version the running version. The Composer
// shim (builds/fic) sets FIC_INSTALLED_WITH=composer.
func Detect(exe, version string, getenv func(string) string) Installation {
	if getenv == nil {
		getenv = os.Getenv
	}
	in := Installation{Path: exe}
	slash := filepath.ToSlash(exe)
	lower := strings.ToLower(slash)
	set := func(m, cmd string) Installation {
		in.Manager, in.Command = m, cmd
		return in
	}
	switch {
	case getenv("FIC_INSTALLED_WITH") == ManagerComposer:
		return set(ManagerComposer, "composer global require "+ComposerPackage+":^2")
	case strings.Contains(slash, "/Cellar/") || strings.Contains(slash, "/homebrew/") || strings.Contains(slash, "/linuxbrew/"):
		return set(ManagerHomebrew, "brew upgrade fic")
	case strings.HasPrefix(slash, "/nix/store/"):
		return set(ManagerNix, "update it with Nix (nix profile upgrade, or your flake)")
	case strings.Contains(lower, "/scoop/apps/"):
		return set(ManagerScoop, "scoop update fic")
	case strings.Contains(lower, "/winget/packages/"):
		return set(ManagerWinGet, "winget upgrade fic")
	}
	if !IsRelease(version) {
		return set(ManagerSource, "git pull && go build -o fic ./cmd/fic")
	}
	if isGoBin(filepath.Dir(exe), getenv) {
		return set(ManagerGo, "go install github.com/16bitsrl/fattureincloud-cli/cmd/fic@latest")
	}
	return in
}

func isGoBin(dir string, getenv func(string) string) bool {
	var cands []string
	if v := getenv("GOBIN"); v != "" {
		cands = append(cands, v)
	}
	if v := getenv("GOPATH"); v != "" {
		for _, p := range filepath.SplitList(v) {
			cands = append(cands, filepath.Join(p, "bin"))
		}
	} else if home := getenv("HOME"); home != "" {
		cands = append(cands, filepath.Join(home, "go", "bin"))
	}
	for _, c := range cands {
		if sameDir(c, dir) {
			return true
		}
	}
	return false
}

func sameDir(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// Executable returns the running executable with symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}
