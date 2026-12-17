package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxBinarySize limits the extracted executable.
const MaxBinarySize = 200 << 20

// ExtractBinary copies the file called name at the root of the archive
// (tar.gz, or zip when the archive name ends in .zip) to w. Every other
// entry is ignored; an entry with that name that is not a regular file, or
// larger than limit, is an error.
func ExtractBinary(archiveName string, data []byte, name string, w io.Writer, limit int64) error {
	if strings.HasSuffix(archiveName, ".zip") {
		return extractZip(data, name, w, limit)
	}
	return extractTarGz(data, name, w, limit)
}

var errNotFound = errors.New("not found")

func extractTarGz(data []byte, name string, w io.Writer, limit int64) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("the archive is not a valid tar.gz: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("the archive does not contain %s: %w", name, errNotFound)
		}
		if err != nil {
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		if entryName(h.Name) != name {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s in the archive is not a regular file", name)
		}
		return copyLimited(w, tr, h.Size, limit)
	}
}

func extractZip(data []byte, name string, w io.Writer, limit int64) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("the archive is not a valid zip: %w", err)
	}
	for _, f := range zr.File {
		if entryName(f.Name) != name {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("%s in the archive is not a regular file", name)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		defer rc.Close()
		return copyLimited(w, rc, int64(f.UncompressedSize64), limit)
	}
	return fmt.Errorf("the archive does not contain %s: %w", name, errNotFound)
}

// entryName normalizes "./fic" to "fic". Anything with a directory part,
// "..", or an absolute path never matches a bare file name.
func entryName(n string) string {
	return strings.TrimPrefix(n, "./")
}

func copyLimited(w io.Writer, r io.Reader, declared, limit int64) error {
	if declared > limit {
		return fmt.Errorf("the executable in the archive is too large (%d bytes)", declared)
	}
	n, err := io.Copy(w, io.LimitReader(r, limit+1))
	if err != nil {
		return fmt.Errorf("could not extract the executable: %w", err)
	}
	if n > limit {
		return fmt.Errorf("the executable in the archive is too large")
	}
	return nil
}
