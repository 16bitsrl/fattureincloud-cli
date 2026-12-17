// Package upgradecmd implements `fic upgrade`: replace the running fic with
// a verified release.
package upgradecmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/release"
)

// InstallHint is the one-liner shown when fic cannot replace itself.
const InstallHint = "Reinstall with the one-liner (curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh, or install.ps1 on Windows), or update with the package manager you used."

// Register adds the commands of this package to root.
func Register(root *cobra.Command, a *app.App) {
	var check bool
	cmd := &cobra.Command{
		Use:     "upgrade [VERSION]",
		Aliases: []string{"update", "self-update"},
		Short:   "Upgrade fic to the latest version (or to VERSION)",
		Long: `Download a fic release from GitHub, verify its SHA-256 checksum and replace
the running fic. If anything fails, the installed fic stays as it was.

Without VERSION it installs the latest release; with VERSION (e.g. 2.1.0) it
installs exactly that one, older ones included. --check only tells whether a
newer version exists (exit 0 either way; --json gives current, latest and
update_available).

Installed with Homebrew, Composer, go install or another package manager?
fic tells you that manager's command instead.`,
		Example: `  fic upgrade
  fic upgrade 2.1.0
  fic upgrade --check
  fic upgrade --check --json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var pinned string
			if len(args) == 1 {
				v, ok := release.ParseVersion(args[0])
				if !ok {
					return app.UsageError("Example: fic upgrade 2.1.0", "%q is not a version.", args[0])
				}
				pinned = v.String()
			}
			return run(cmd.Context(), a, pinned, check)
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "Only tell whether a newer version is available")
	root.AddCommand(cmd)
}

func run(ctx context.Context, a *app.App, pinned string, check bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	current := a.Version
	goarch := runtime.GOARCH
	src := release.NewSource(a.HTTP, a.Getenv, a.UserAgent())
	exe := a.Env("FIC_UPGRADE_EXECUTABLE") // tests only
	if exe == "" {
		var err error
		if exe, err = release.Executable(); err != nil {
			return app.Errorf(app.KindFailed, InstallHint, "Cannot find the fic executable: %v", err)
		}
	}
	inst := release.Detect(exe, current, a.Getenv)
	// Another tool owns this copy: say so before asking GitHub anything.
	if inst.Manager != "" && !check {
		return refuse(inst)
	}

	target := pinned
	if target == "" {
		latest, err := src.Latest(ctx, release.ArchiveName(a.GOOS, goarch))
		if err != nil {
			return checkFailed(err)
		}
		target = latest
	}
	available := release.IsNewer(target, current)
	if pinned != "" {
		available = target != current
	}

	if check {
		if a.JSON {
			return a.PrintJSON(map[string]any{"current": current, "latest": target, "update_available": available})
		}
		if available {
			how := "fic upgrade"
			if pinned != "" {
				how += " " + pinned
			}
			if inst.Manager != "" {
				how = inst.Command
			}
			a.Printf("fic %s is available (installed: %s). Upgrade with: %s\n", target, current, how)
			return nil
		}
		a.Printf("fic %s is up to date.\n", current)
		return nil
	}

	if !available {
		if a.JSON {
			return a.PrintJSON(map[string]any{"previous": current, "current": current, "upgraded": false, "path": exe})
		}
		a.Success("fic %s is up to date.", current)
		return nil
	}

	a.Status("Downloading fic %s...", target)
	if err := release.Apply(ctx, src, target, exe, a.GOOS, goarch); err != nil {
		return applyFailed(err, target)
	}
	refreshSkills(ctx, exe)

	if a.JSON {
		return a.PrintJSON(map[string]any{"previous": current, "current": target, "upgraded": true, "path": exe})
	}
	a.Success("Upgraded fic %s to %s (%s).", current, target, exe)
	return nil
}

func checkFailed(err error) error {
	if errors.Is(err, release.ErrRateLimited) {
		return &app.Error{Kind: app.KindRateLimited, Message: "Could not check for a newer fic: GitHub refused the request (rate limit).", Hint: "Try again later, or run: fic upgrade X.Y.Z", Err: err}
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, release.ErrNotFound) {
		return &app.Error{Kind: app.KindNotFound, Message: "No published fic release has a download for this platform yet.", Hint: "See https://github.com/" + release.Repo + "/releases", Err: err}
	}
	return &app.Error{Kind: app.KindNetwork, Message: "Could not check for a newer fic on GitHub.", Hint: "Check your connection and try again.", Err: err}
}

func refuse(inst release.Installation) error {
	if inst.Manager == release.ManagerSource {
		return &app.Error{Kind: app.KindFailed, Message: "This fic is a development build: it cannot upgrade itself.", Hint: "Update the source and rebuild (" + inst.Command + "), or install a release: curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh"}
	}
	names := map[string]string{
		release.ManagerComposer: "Composer", release.ManagerHomebrew: "Homebrew", release.ManagerGo: "go install",
		release.ManagerScoop: "Scoop", release.ManagerWinGet: "WinGet", release.ManagerNix: "Nix",
	}
	hint := "Run: " + inst.Command
	if inst.Manager == release.ManagerComposer {
		hint += " (or drop Composer: composer global remove " + release.ComposerPackage + ", then install with curl -fsSL https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.sh | sh)"
	}
	if inst.Manager == release.ManagerNix {
		hint = strings.ToUpper(inst.Command[:1]) + inst.Command[1:] + "."
	}
	return &app.Error{Kind: app.KindFailed, Message: "fic was installed with " + names[inst.Manager] + ": update it the same way.", Hint: hint,
		Details: map[string]any{"manager": inst.Manager}}
}

func applyFailed(err error, target string) error {
	switch {
	case errors.Is(err, release.ErrPermission):
		return &app.Error{Kind: app.KindFailed, Message: upperFirst(err.Error()) + ". fic was not changed.", Hint: InstallHint, Err: err}
	case errors.Is(err, release.ErrChecksum):
		return &app.Error{Kind: app.KindFailed, Message: "The download of fic " + target + " does not match its checksum: fic was not changed.", Hint: "Try again later; if it happens again, report it at https://github.com/" + release.Repo + "/issues", Err: err}
	case errors.Is(err, release.ErrNotFound):
		return &app.Error{Kind: app.KindNotFound, Message: "fic " + target + " is not available for this platform: fic was not changed.", Hint: "See the releases: https://github.com/" + release.Repo + "/releases", Err: err}
	case errors.Is(err, release.ErrRateLimited):
		return checkFailed(err)
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, release.ErrBadBinary):
		return &app.Error{Kind: app.KindFailed, Message: "The downloaded fic " + target + " did not start correctly: fic was not changed.", Hint: InstallHint, Err: err}
	}
	return &app.Error{Kind: app.KindNetwork, Message: "Could not upgrade: " + err.Error() + ". fic was not changed.", Hint: "Check your connection and try again.", Err: err}
}

// refreshSkills asks the new binary to refresh installed agent skills that
// nobody edited, so they match the new version. Failures are ignored.
func refreshSkills(ctx context.Context, exe string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "skill", "update", "--quiet")
	cmd.Env = append(os.Environ(), "FIC_NO_UPDATE_CHECK=1")
	_ = cmd.Run()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
