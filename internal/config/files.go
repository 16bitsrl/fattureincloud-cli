package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// FileError is a config file that cannot be read or written. Its message
// names the file; Hint says how to fix it.
type FileError struct {
	Path string
	Msg  string
	Hint string
	Err  error
}

func (e *FileError) Error() string { return e.Msg }
func (e *FileError) Unwrap() error { return e.Err }

// ensureDir creates dir with 0700 permissions.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &FileError{Path: dir, Msg: fmt.Sprintf("Could not create %s: %v", dir, err), Hint: "Check the permissions of the parent folder, or set FIC_CONFIG_DIR.", Err: err}
	}
	return nil
}

// readObject reads a JSON object file. A missing file is an empty object; a
// file that does not parse is an error and is never overwritten.
func readObject(path string) (map[string]json.RawMessage, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]json.RawMessage{}, false, nil
	}
	if err != nil {
		return nil, false, &FileError{Path: path, Msg: fmt.Sprintf("Could not read %s: %v", path, err), Err: err}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]json.RawMessage{}, true, nil
	}
	obj := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &obj); err != nil {
		msg := fmt.Sprintf("%s is not valid JSON: %v", path, err)
		var se *json.SyntaxError
		if errors.As(err, &se) {
			line, col := position(data, se.Offset)
			msg = fmt.Sprintf("%s is not valid JSON (line %d, column %d): %v", path, line, col, err)
		}
		return nil, true, &FileError{Path: path, Msg: msg, Hint: "Fix the file, or move it aside with: fic config reset", Err: err}
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	return obj, true, nil
}

func position(data []byte, offset int64) (int, int) {
	line, col := 1, 1
	for i := int64(0); i < offset && i < int64(len(data)); i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

// writeObject writes obj atomically: temp file in the same folder, fsync,
// rename. mode is applied to the new file.
func writeObject(path string, obj map[string]json.RawMessage, mode os.FileMode) error {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(obj, "", "    ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteFileAtomic(path, data, mode)
}

// WriteFileAtomic replaces path with data through a temp file and a rename.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return &FileError{Path: path, Msg: fmt.Sprintf("Could not write %s: %v", path, err), Err: err}
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return &FileError{Path: path, Msg: fmt.Sprintf("Could not write %s: %v", path, err), Err: err}
	}
	if err := tmp.Chmod(mode); err != nil && !isWindows() {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return &FileError{Path: path, Msg: fmt.Sprintf("Could not write %s: %v", path, err), Err: err}
	}
	return nil
}

// Lock is an OS file lock, released when the process dies.
type Lock struct{ fl *flock.Flock }

// lockFile takes an exclusive lock on path, waiting up to timeout.
// LockFile takes an exclusive lock on path, waiting at most timeout.
func LockFile(path string, timeout time.Duration) (*Lock, error) { return lockFile(path, timeout) }

func lockFile(path string, timeout time.Duration) (*Lock, error) {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fl := flock.New(path)
	deadline := time.Now().Add(timeout)
	for {
		ok, err := fl.TryLock()
		if err != nil {
			return nil, &FileError{Path: path, Msg: fmt.Sprintf("Could not lock %s: %v", path, err), Err: err}
		}
		if ok {
			return &Lock{fl: fl}, nil
		}
		if time.Now().After(deadline) {
			return nil, &FileError{Path: path, Msg: "Another fic process is updating the sign-in.", Hint: "Wait for it to finish and try again."}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Unlock releases the lock.
func (l *Lock) Unlock() {
	if l != nil && l.fl != nil {
		_ = l.fl.Unlock()
	}
}

// moveAside renames a broken file to <name>.broken-<timestamp>, adding -2,
// -3... when that name is taken, so an earlier copy is never overwritten.
// Callers hold the locks of the folder.
func moveAside(path string, now time.Time) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	base := fmt.Sprintf("%s.broken-%s", path, now.UTC().Format("20060102T150405Z"))
	dest := base
	for n := 2; ; n++ {
		if _, err := os.Lstat(dest); errors.Is(err, fs.ErrNotExist) {
			break
		}
		dest = fmt.Sprintf("%s-%d", base, n)
	}
	if err := os.Rename(path, dest); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return dest, nil
}
