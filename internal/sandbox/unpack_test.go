package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// entry is one item to put in a test archive.
type entry struct {
	name, body, link string
	typ              byte
}

// makeTarball builds a gzipped tar archive like GitHub's.
func makeTarball(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestUnpackGitHubLayout(t *testing.T) {
	dir := t.TempDir()
	archive := makeTarball(t,
		entry{name: "o-r-abc/", typ: tar.TypeDir},
		entry{name: "o-r-abc/go.mod", body: "module x\n"},
		entry{name: "o-r-abc/pkg/a.go", body: "package pkg\n"},
		entry{name: "o-r-abc/evil", link: "/etc/passwd", typ: tar.TypeSymlink},
	)
	if err := Unpack(archive, dir, UnpackLimits{}); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "pkg", "a.go")); string(b) != "package pkg\n" {
		t.Errorf("pkg/a.go = %q", b)
	}
	if _, err := os.Lstat(filepath.Join(dir, "evil")); !os.IsNotExist(err) {
		t.Errorf("symlink was created (err %v)", err)
	}
}

func TestUnpackRejectsEscapes(t *testing.T) {
	for _, name := range []string{"o-r-abc/../../outside.txt", "o-r-abc/a/../../../x"} {
		archive := makeTarball(t, entry{name: name, body: "x"})
		if err := Unpack(archive, t.TempDir(), UnpackLimits{}); !errors.Is(err, ErrUnsafeArchive) {
			t.Errorf("%s: got %v, want ErrUnsafeArchive", name, err)
		}
	}
}

func TestUnpackLimits(t *testing.T) {
	archive := makeTarball(t, entry{name: "r/a", body: "12345"}, entry{name: "r/b", body: "67890"})
	if err := Unpack(archive, t.TempDir(), UnpackLimits{MaxFiles: 1}); !errors.Is(err, ErrArchiveTooBig) {
		t.Errorf("file limit: got %v", err)
	}
	if err := Unpack(archive, t.TempDir(), UnpackLimits{MaxBytes: 8}); !errors.Is(err, ErrArchiveTooBig) {
		t.Errorf("size limit: got %v", err)
	}
}
