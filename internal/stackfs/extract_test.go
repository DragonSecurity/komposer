package stackfs

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExtractRoundTrip(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	put := func(p, content string, mode os.FileMode) {
		p = filepath.Join(src, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), mode)
		os.Chmod(p, mode)
	}
	put("compose.yaml", "services: {}", 0o640)
	put(".env", "A=1", 0o600)
	put("config/a.json", "{}", 0o644)
	put("config/run.sh", "#!/bin/sh", 0o755|os.ModeSetuid)
	os.Chmod(filepath.Join(src, "config"), 0o750)
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(filepath.Join(src, ".env"), old, old)

	var b bytes.Buffer
	if err := Archive(src, nil, &b); err != nil {
		t.Fatal(err)
	}
	if err := Extract(&b, dst); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{
		"compose.yaml": 0o640, ".env": 0o600, "config/a.json": 0o644, "config/run.sh": 0o755, "config": 0o750 | os.ModeDir,
	} {
		fi, err := os.Stat(filepath.Join(dst, p))
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode() & (os.ModePerm | os.ModeDir | os.ModeSetuid); got != want {
			t.Errorf("%s: mode %v, want %v", p, got, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dst, ".env")); string(b) != "A=1" {
		t.Errorf(".env = %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(dst, ".env")); !fi.ModTime().Equal(old) {
		t.Errorf(".env time = %v, want %v", fi.ModTime(), old)
	}
}

func TestExtractRefuses(t *testing.T) {
	file := func(name string) *tar.Header {
		return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}
	}
	for name, headers := range map[string][]*tar.Header{
		"parent":   {file("../x")},
		"nested":   {file("a/../../x")},
		"absolute": {file("/etc/x")},
		"unclean":  {file("a//x")},
		"symlink":  {{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}},
		"hardlink": {{Name: "link", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
		"device":   {{Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}},
		"fifo":     {{Name: "fifo", Typeflag: tar.TypeFifo}},
		"twice":    {file("a"), file("a")},
	} {
		t.Run(name, func(t *testing.T) {
			outside := t.TempDir()
			dst := filepath.Join(outside, "stack")
			os.Mkdir(dst, 0o700)
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			for _, h := range headers {
				tw.WriteHeader(h)
				if h.Size > 0 {
					tw.Write([]byte("x"))
				}
			}
			tw.Close()
			err := Extract(&b, dst)
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("got %v, want a refusal", err)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				t.Errorf("wrote outside the stack's folder: %v", entries)
			}
			if _, err := os.Lstat(filepath.Join(dst, "link")); err == nil {
				t.Error("created the link")
			}
		})
	}
}
