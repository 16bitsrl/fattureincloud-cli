// Package config stores the user's settings (config.json), the sign-in
// (auth.json plus the OS keychain) and the app state, and migrates the files
// written by fic 1.x.
package config

import (
	"os"
	"path/filepath"
)

// AppDir is the folder name used for config, state and cache. fic 1.x used
// the same name, so existing configs are found where they are.
const AppDir = "fattureincloud-cli"

// Paths are the folders the CLI reads and writes.
type Paths struct {
	ConfigDir string // config.json, auth.json (what the person chose)
	StateDir  string // update check, installed skill hashes (what the app records)
	CacheDir  string // safe to delete

	// LegacyConfigDir is where fic 1.x kept its files when different from
	// ConfigDir (Windows only), moved on first use.
	LegacyConfigDir string
}

// ResolvePaths computes the folders from the environment.
//
// Config: FIC_CONFIG_DIR, $XDG_CONFIG_HOME/fattureincloud-cli,
// ~/.config/fattureincloud-cli (macOS too), %AppData%\fattureincloud-cli.
// State: FIC_STATE_DIR, $XDG_STATE_HOME/..., ~/.local/state/..., %LocalAppData%\...\state.
// Cache: FIC_CACHE_DIR, $XDG_CACHE_HOME/..., ~/.cache/..., %LocalAppData%\...\cache.
func ResolvePaths(getenv func(string) string, goos string) Paths {
	if getenv == nil {
		getenv = os.Getenv
	}
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	var p Paths
	if goos == "windows" {
		profile := getenv("USERPROFILE")
		if profile == "" {
			profile = home
		}
		appData := getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(profile, "AppData", "Roaming")
		}
		local := getenv("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(profile, "AppData", "Local")
		}
		p.ConfigDir = filepath.Join(appData, AppDir)
		p.StateDir = filepath.Join(local, AppDir, "state")
		p.CacheDir = filepath.Join(local, AppDir, "cache")
		// fic 1.x (PHP) used %USERPROFILE%\.config\fattureincloud-cli.
		p.LegacyConfigDir = filepath.Join(profile, ".config", AppDir)
	} else {
		p.ConfigDir = xdg(getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"))
		p.StateDir = xdg(getenv("XDG_STATE_HOME"), filepath.Join(home, ".local", "state"))
		p.CacheDir = xdg(getenv("XDG_CACHE_HOME"), filepath.Join(home, ".cache"))
	}
	if v := getenv("FIC_CONFIG_DIR"); v != "" {
		p.ConfigDir = v
		p.LegacyConfigDir = ""
	}
	if v := getenv("FIC_STATE_DIR"); v != "" {
		p.StateDir = v
	}
	if v := getenv("FIC_CACHE_DIR"); v != "" {
		p.CacheDir = v
	}
	if p.LegacyConfigDir == p.ConfigDir {
		p.LegacyConfigDir = ""
	}
	return p
}

func xdg(base, fallback string) string {
	if base == "" || !filepath.IsAbs(base) {
		base = fallback
	}
	return filepath.Join(base, AppDir)
}

// AuthFile is the sign-in metadata file.
func (p Paths) AuthFile() string { return filepath.Join(p.ConfigDir, "auth.json") }

// ConfigFile is the settings file.
func (p Paths) ConfigFile() string { return filepath.Join(p.ConfigDir, "config.json") }

// StateFile returns a file in the state folder.
func (p Paths) StateFile(name string) string { return filepath.Join(p.StateDir, name) }
