package release

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// lock opens path like an antivirus scan does: others can read the file but
// not rename it, until release is called.
func lock(t *testing.T, path string) (release func()) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = syscall.CloseHandle(h) }
}

func TestSwapWaitsForABusyFile(t *testing.T) {
	for _, busy := range []string{"fic.exe", ".fic-new-1.exe"} {
		t.Run(busy, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "fic.exe")
			newer := filepath.Join(dir, ".fic-new-1.exe")
			os.WriteFile(exe, []byte("old"), 0o755)
			os.WriteFile(newer, []byte("new"), 0o755)
			timer := time.AfterFunc(500*time.Millisecond, lock(t, filepath.Join(dir, busy)))
			defer timer.Stop()
			if err := swap(newer, exe, "windows"); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(exe); string(b) != "new" {
				t.Fatalf("exe = %q", b)
			}
		})
	}
}

func TestSwapGivesUpOnAFileThatStaysBusy(t *testing.T) {
	defer func(d time.Duration) { busyTimeout = d }(busyTimeout)
	busyTimeout = 300 * time.Millisecond
	dir := t.TempDir()
	exe := filepath.Join(dir, "fic.exe")
	newer := filepath.Join(dir, ".fic-new-1.exe")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(newer, []byte("new"), 0o755)
	defer lock(t, newer)()
	if err := swap(newer, exe, "windows"); !errors.Is(err, errSharingViolation) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatalf("not rolled back: %q", b)
	}
}
