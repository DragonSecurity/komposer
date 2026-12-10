package stackfs

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestArchive(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	put := func(base, p string) {
		p = filepath.Join(base, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o600)
	}
	put(outside, "secret")
	for _, p := range []string{"compose.yaml", ".env", "config/a.json", "data/vault.db", "database.txt"} {
		put(dir, p)
	}
	os.Symlink(outside, filepath.Join(dir, "config", "escape"))
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "config", "file"))
	syscall.Mkfifo(filepath.Join(dir, "config", "fifo"), 0o600)

	list := func(skip ...string) string {
		var b bytes.Buffer
		if err := Archive(dir, skip, &b); err != nil {
			t.Fatal(err)
		}
		var names []string
		for r := tar.NewReader(&b); ; {
			h, err := r.Next()
			if err == io.EOF {
				return strings.Join(names, " ")
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, h.Name)
		}
	}
	if got, want := list("data"), ".env compose.yaml config/ config/a.json data/ database.txt"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got, want := list("."), ".env compose.yaml config/ data/"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
