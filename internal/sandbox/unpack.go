package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrUnsafeArchive means the archive tried to write outside its folder.
var ErrUnsafeArchive = errors.New("unsafe archive")

// ErrArchiveTooBig means the archive had too many files or bytes to unpack.
var ErrArchiveTooBig = errors.New("archive too big")

// UnpackLimits cap what an archive may unpack to.
type UnpackLimits struct {
	MaxFiles int   // most files (default 20,000)
	MaxBytes int64 // most bytes in total once unpacked (default 500 MB)
}

// Unpack extracts a GitHub tarball into dir. GitHub puts everything under
// one top folder ("owner-repo-sha/"), which is removed. Only plain files
// and folders are written; links and special files are skipped.
func Unpack(archive []byte, dir string, lim UnpackLimits) error {
	if lim.MaxFiles <= 0 {
		lim.MaxFiles = 20000
	}
	if lim.MaxBytes <= 0 {
		lim.MaxBytes = 500 << 20
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	tr := tar.NewReader(gz)
	var files int
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		// Drop GitHub's top folder.
		name := h.Name
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		} else {
			continue
		}
		if name == "" {
			continue
		}
		target, err := safeJoin(dir, name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			files++
			total += h.Size
			if files > lim.MaxFiles || total > lim.MaxBytes {
				return fmt.Errorf("%w: over %d files or %d bytes", ErrArchiveTooBig, lim.MaxFiles, lim.MaxBytes)
			}
			if err := writeFile(target, tr, h.Size); err != nil {
				return err
			}
		default:
			// Symlinks, hard links and devices could point outside dir; skip them.
		}
	}
}

// safeJoin joins dir and name, refusing names that escape dir (like "../x").
func safeJoin(dir, name string) (string, error) {
	if filepath.IsAbs(name) {
		return "", fmt.Errorf("%w: absolute path %q", ErrUnsafeArchive, name)
	}
	target := filepath.Join(dir, name)
	rel, err := filepath.Rel(dir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path %q leaves the folder", ErrUnsafeArchive, name)
	}
	return target, nil
}

// writeFile copies exactly size bytes from r into a new file at path.
func writeFile(path string, r io.Reader, size int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, size); err != nil {
		f.Close()
		return fmt.Errorf("unpack %s: %w", path, err)
	}
	return f.Close()
}
