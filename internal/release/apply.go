package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Errors of Apply that callers turn into specific messages.
var (
	// ErrChecksum: the download does not match checksums.txt.
	ErrChecksum = errors.New("checksum mismatch")
	// ErrPermission: the folder of the executable is not writable.
	ErrPermission = errors.New("permission denied")
	// ErrBadBinary: the new executable does not report the expected version.
	ErrBadBinary = errors.New("the downloaded executable did not start correctly")
)

// OldName is where Windows parks the running executable during an upgrade;
// CleanupOld deletes it on the next start.
const OldName = ".fic-old"

// errSharingViolation is the Windows error for a file another program has
// open (ERROR_SHARING_VIOLATION).
const errSharingViolation = syscall.Errno(32)

// busyTimeout is how long an upgrade waits for a busy file on Windows.
var busyTimeout = 10 * time.Second

// Apply replaces exe with release version of fic for goos/goarch. On any
// failure exe is left untouched.
func Apply(ctx context.Context, src *Source, version, exe, goos, goarch string) error {
	archive := ArchiveName(goos, goarch)
	sums, err := src.Download(ctx, version, ChecksumsFile)
	if err != nil {
		return fmt.Errorf("could not download %s of fic %s: %w", ChecksumsFile, version, err)
	}
	expected, err := ExpectedChecksum(sums, archive)
	if err != nil {
		return fmt.Errorf("fic %s has no download for this platform (%s): %w", version, archive, ErrNotFound)
	}
	data, err := src.Download(ctx, version, archive)
	if err != nil {
		return fmt.Errorf("could not download %s of fic %s: %w", archive, version, err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expected {
		return fmt.Errorf("%s does not match its checksum: %w", archive, ErrChecksum)
	}

	dir := filepath.Dir(exe)
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	tmp, err := os.CreateTemp(dir, ".fic-new-*"+ext)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot write to %s: %w", dir, ErrPermission)
		}
		return fmt.Errorf("cannot write to %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	if err := ExtractBinary(archive, data, BinaryName(goos), tmp, MaxBinarySize); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil && goos != "windows" {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if err := checkVersion(ctx, tmpName, version); err != nil {
		return err
	}
	if err := swap(tmpName, exe, goos); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot replace %s: %w", exe, ErrPermission)
		}
		return fmt.Errorf("cannot replace %s: %w", exe, err)
	}
	keep = true
	return nil
}

// checkVersion runs the new executable with --version and requires
// "fic <version>".
func checkVersion(ctx context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = append(os.Environ(), "FIC_NO_UPDATE_CHECK=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %v", ErrBadBinary, err)
	}
	if got := strings.TrimSpace(out.String()); got != "fic "+version {
		return fmt.Errorf("%w: it reports %q instead of fic %s", ErrBadBinary, got, version)
	}
	return nil
}

// swap moves newPath over exe with one rename. Windows cannot overwrite a
// running executable but can rename it: it is parked as .fic-old, and put
// back if the move fails.
func swap(newPath, exe, goos string) error {
	if goos != "windows" {
		return os.Rename(newPath, exe)
	}
	old := filepath.Join(filepath.Dir(exe), OldName)
	_ = os.Remove(old)
	if err := renameBusy(exe, old); err != nil {
		return err
	}
	if err := renameBusy(newPath, exe); err != nil {
		if rerr := renameBusy(old, exe); rerr != nil {
			return fmt.Errorf("%v (and restoring the previous version failed: %v; it is at %s)", err, rerr, old)
		}
		return err
	}
	return nil
}

// renameBusy renames a file on Windows, waiting while another program has it
// open: an antivirus often scans an executable that has just run.
func renameBusy(from, to string) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		err := os.Rename(from, to)
		if !errors.Is(err, errSharingViolation) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// CleanupOld deletes the executable parked by a previous Windows upgrade.
func CleanupOld(exe string) {
	_ = os.Remove(filepath.Join(filepath.Dir(exe), OldName))
}
