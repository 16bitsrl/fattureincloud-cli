// Package update tells once a day, on stderr, when a newer fic is available.
//
// The check runs in a short-lived background process (`fic __update-check`,
// started detached, with no terminal and no output), so it never delays a
// command and still finishes when the command ends first: its result is
// cached in the state folder (update-check.json) and shown on a later run.
// Each attempt is recorded before the check starts: an attempt that did not
// finish (the process could not start or was killed) is retried an hour
// later at the earliest, and failed checks back off (one day, doubling up to
// a week).
//
// No check and no notice when stderr is not a terminal, with --json or -q,
// in CI, with FIC_NO_UPDATE_CHECK, with `fic config set updates off`, for
// development builds and for package-manager installs other than Composer
// (whose notice names the Composer command). The check never starts for the
// bare overview, help, version, completion, config, upgrade and `api list`.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/config"
	"github.com/16bitsrl/fattureincloud-cli/internal/release"
)

// CheckCommand is the hidden command that runs the check in the background.
const CheckCommand = "__update-check"

// CacheFile is the name of the cache in the state folder.
const CacheFile = "update-check.json"

// Interval between checks, and between two notices for the same version.
const Interval = 24 * time.Hour

const maxBackoff = 7 * 24 * time.Hour

// retryAbandoned is the wait after an attempt that did not finish (the
// background process could not start, or was killed).
const retryAbandoned = time.Hour

// checkTimeout bounds the background request.
const checkTimeout = 10 * time.Second

type cache struct {
	// CheckedAt is the last finished check (successful or not).
	CheckedAt time.Time `json:"checked_at"`
	// AttemptedAt is recorded before every check starts.
	AttemptedAt time.Time `json:"attempted_at"`
	Latest      string    `json:"latest,omitempty"`
	// Failures counts failed checks since the last success.
	Failures        int       `json:"failures,omitempty"`
	NotifiedAt      time.Time `json:"notified_at,omitempty"`
	NotifiedVersion string    `json:"notified_version,omitempty"`
}

// Start begins the background check for the running command and returns a
// function that prints a cached notice, if any, after the command ended.
// It never delays the command.
func Start(ctx context.Context, a *app.App, command string) (finish func()) {
	noop := func() {}
	exe := executable(a)
	if a.GOOS == "windows" && exe != "" {
		release.CleanupOld(exe)
	}
	upgrade := upgradeCommand(a, command, exe)
	if upgrade == "" {
		return noop
	}
	path := a.Paths().StateFile(CacheFile)
	cached := load(path)
	now := a.Now()

	finish = func() {
		if !release.IsNewer(cached.Latest, a.Version) {
			return
		}
		if cached.NotifiedVersion == cached.Latest && now.Sub(cached.NotifiedAt) < Interval {
			return
		}
		msg := fmt.Sprintf("fic %s is available (installed: %s). Upgrade with: %s", cached.Latest, a.Version, upgrade)
		if a.ColorErr() {
			msg = "\x1b[33m" + msg + "\x1b[0m"
		}
		fmt.Fprintln(a.Err, msg)
		modify(path, func(c *cache) { c.NotifiedAt, c.NotifiedVersion = now, cached.Latest })
	}

	if !due(cached, now) {
		return finish
	}
	if !modify(path, func(c *cache) { c.AttemptedAt = now }) {
		// Without a writable cache every run would check: skip.
		return finish
	}
	// If it cannot start, the attempt stays recorded: retried in an hour.
	_ = spawn()
	return finish
}

// spawn starts `fic __update-check` detached from this process: no
// terminal, no output, not waited for, not stopped by Ctrl-C.
func spawn() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, CheckCommand)
	// Stdin, Stdout and Stderr stay nil: the null device.
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// Check asks GitHub for the latest release and records the answer in the
// cache, as the result of the attempt Start recorded. It prints nothing.
func Check(ctx context.Context, a *app.App) {
	path := a.Paths().StateFile(CacheFile)
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	src := release.NewSource(a.HTTP, a.Getenv, a.UserAgent())
	latest, err := src.Latest(cctx, release.ArchiveName(a.GOOS, runtime.GOARCH))
	modify(path, func(c *cache) {
		c.CheckedAt = c.AttemptedAt
		if c.CheckedAt.IsZero() {
			c.CheckedAt = a.Now()
		}
		switch {
		case err == nil:
			c.Latest, c.Failures = latest, 0
		case errors.Is(err, release.ErrRateLimited):
			c.Failures = 0 // no news
		default:
			c.Failures++
		}
	})
}

// Command is the hidden command the background process runs.
func Command(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:    CheckCommand,
		Hidden: true,
		Args:   cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			Check(cmd.Context(), a)
		},
	}
}

// due reports whether a check is needed: once a day, backing off (doubling,
// up to a week) after consecutive failures, and not within an hour of the
// previous attempt.
func due(c cache, now time.Time) bool {
	if !c.AttemptedAt.IsZero() && !c.AttemptedAt.After(now) && now.Sub(c.AttemptedAt) < retryAbandoned {
		return false
	}
	if c.CheckedAt.IsZero() || c.CheckedAt.After(now) {
		return true
	}
	wait := Interval
	for i := 1; i < c.Failures && wait < maxBackoff; i++ {
		wait *= 2
	}
	if wait > maxBackoff {
		wait = maxBackoff
	}
	return now.Sub(c.CheckedAt) >= wait
}

// upgradeCommand returns the command the notice suggests, or "" when this
// command and installation get no check and no notice.
func upgradeCommand(a *app.App, command, exe string) string {
	if !a.ErrTTY || a.JSON || a.Quiet || a.Env("CI") != "" || a.EnvBool("FIC_NO_UPDATE_CHECK") {
		return ""
	}
	if !release.IsRelease(a.Version) || skipped(command) {
		return ""
	}
	upgrade := "fic upgrade"
	switch in := release.Detect(exe, a.Version, a.Getenv); in.Manager {
	case "":
	case release.ManagerComposer:
		upgrade = in.Command
	default:
		return ""
	}
	st, err := a.Store()
	if err != nil {
		return ""
	}
	if v, err := st.ConfigString("updates"); err != nil || v == "off" {
		return ""
	}
	return upgrade
}

// skipped lists commands that never start a check: offline ones, the
// diagnostics that change nothing, the upgrade itself and the hidden ones
// (completion, the check).
func skipped(command string) bool {
	first, _, _ := strings.Cut(command, " ")
	switch first {
	case "", "fic", "help", "version", "completion", "config", "upgrade", "doctor":
		return true
	}
	return strings.HasPrefix(first, "__") || command == "api list" || command == "auth status"
}

func executable(a *app.App) string {
	if v := a.Env("FIC_UPGRADE_EXECUTABLE"); v != "" {
		return v
	}
	exe, err := release.Executable()
	if err != nil {
		return ""
	}
	return exe
}

func load(path string) cache {
	var c cache
	data, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

// modify rewrites the cache under a short lock: the command and the
// background check both write it.
func modify(path string, fn func(*cache)) bool {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false
	}
	lock, err := config.LockFile(path+".lock", 2*time.Second)
	if err != nil {
		return false
	}
	defer lock.Unlock()
	c := load(path)
	fn(&c)
	return save(path, c)
}

func save(path string, c cache) bool {
	data, err := json.Marshal(c)
	if err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false
	}
	return config.WriteFileAtomic(path, append(data, '\n'), 0o600) == nil
}
