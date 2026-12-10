package stackfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCleanRefusesEscapesAndReserved(t *testing.T) {
	for _, p := range []string{"", ".", "..", "../x", "a/../../x", "a/../b", "/etc/passwd", "a//b", "a\x00b", "a\nb", `a\b`,
		"compose.yaml", "./compose.yaml", "Compose.YAML", ".env", ".env/x", ".komposer.override.yaml", strings.Repeat("a/", 20) + "x"} {
		if got, err := Clean(p); !errors.Is(err, ErrRefused) {
			t.Errorf("Clean(%q) = %q, %v", p, got, err)
		}
	}
	for in, want := range map[string]string{"./openbao/config/config.json": "openbao/config/config.json", "data/": "data", "sub/.env": "sub/.env", "..a": "..a"} {
		if got, err := Clean(in); err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v", in, got, err)
		}
	}
}

func TestWriteReadEditDelete(t *testing.T) {
	dir := t.TempDir()
	p := "openbao/config/config.json"
	if err := Write(dir, p, "{}", Options{Create: true, Mode: "0600"}); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, p, "clobber", Options{Create: true}); !errors.Is(err, ErrRefused) {
		t.Fatalf("create over existing: %v", err)
	}
	if err := Write(dir, p, `{"ui":true}`, Options{}); err != nil {
		t.Fatal(err)
	}
	c, e, err := Read(dir, p)
	if err != nil || c != `{"ui":true}` || e.Mode != "0600" {
		t.Fatalf("got %q %+v %v (an edit must keep the mode)", c, e, err)
	}
	if err := Write(dir, p, "", Options{Mode: "4755"}); !errors.Is(err, ErrRefused) {
		t.Errorf("setuid mode: %v", err)
	}
	if err := Remove(dir, "openbao"); !errors.Is(err, ErrRefused) {
		t.Errorf("removing a full folder: %v", err)
	}
	es, _, err := List(dir)
	if err != nil || len(es) != 3 {
		t.Fatalf("list %+v %v", es, err)
	}
	if err := Remove(dir, p); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir, "openbao/config"); err != nil {
		t.Fatal(err)
	}
}

// What a compromised container can do with a folder it has mounted.
func TestPlantedSymlinksCannotReachTheHost(t *testing.T) {
	dir, host := t.TempDir(), t.TempDir()
	secret := filepath.Join(host, "secret")
	if err := os.WriteFile(secret, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel, _ := filepath.Rel(dir, host)
	for name, target := range map[string]string{"abs": host, "rel": rel, "file": secret} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"abs/secret", "rel/secret", "file"} {
		if c, _, err := Read(dir, p); err == nil {
			t.Errorf("read %s: %q", p, c)
		}
		if err := Write(dir, p, "owned", Options{}); err == nil {
			t.Errorf("wrote %s", p)
		}
		if Snapshot(dir, p, func(n string, _ []byte) { t.Errorf("snapshot read %s", n) }) && p != "file" {
			t.Errorf("snapshot followed %s", p)
		}
	}
	for _, p := range []string{"abs/new", "rel/new"} {
		if Write(dir, p, "x", Options{}) == nil || Mkdir(dir, p+"/d", Options{}) == nil || Remove(dir, "abs/secret") == nil {
			t.Errorf("%s escaped", p)
		}
	}
	es, _, _ := List(dir)
	if len(es) != 3 {
		t.Errorf("list descended through a link: %+v", es)
	}
	// Deleting a link removes the link, not what it points at.
	if err := Remove(dir, "file"); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "host" {
		t.Fatalf("host file now %q", b)
	}
	if des, _ := os.ReadDir(host); len(des) != 1 {
		t.Fatalf("host folder changed: %v", des)
	}
}

func TestFIFODoesNotHang(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, _, err := Read(dir, "pipe"); !errors.Is(err, ErrRefused) {
			t.Errorf("read: %v", err)
		}
		if err := Write(dir, "pipe", "x", Options{}); !errors.Is(err, ErrRefused) {
			t.Errorf("write: %v", err)
		}
		List(dir)
		Snapshot(dir, "pipe", func(string, []byte) {})
		// As if swapped in between the check and the open.
		if r, err := os.OpenRoot(dir); err == nil {
			if f, err := openDir(r, "pipe"); err == nil {
				t.Error("opened a pipe as a folder")
				f.Close()
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

func TestLimits(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, "big", strings.Repeat("x", MaxFileBytes+1), Options{}); !errors.Is(err, ErrRefused) {
		t.Errorf("big write: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "bin"), []byte{0, 1, 0xff}, 0o644)
	if _, _, err := Read(dir, "bin"); !errors.Is(err, ErrRefused) {
		t.Errorf("binary read: %v", err)
	}
	os.Mkdir(filepath.Join(dir, "adata"), 0o755)
	for i := range maxEntries + 50 {
		os.WriteFile(filepath.Join(dir, "adata", fmt.Sprint(i)), nil, 0o644)
	}
	es, truncated, err := List(dir)
	if err != nil || !truncated || len(es) != maxEntries {
		t.Fatalf("%d entries, truncated=%v, %v", len(es), truncated, err)
	}
	var found bool
	for _, e := range es {
		found = found || e.Path == "bin"
	}
	if !found {
		t.Error("a huge folder hid its sibling")
	}
}

func TestOwner(t *testing.T) {
	dir := t.TempDir()
	for _, o := range []string{"root", "1", "-1:0", "1:4294967295", "1:2:3"} {
		if err := Mkdir(dir, "d", Options{Owner: o}); !errors.Is(err, ErrRefused) {
			t.Errorf("owner %q: %v", o, err)
		}
	}
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	if err := Mkdir(dir, "d/e", Options{Owner: me}); err != nil {
		t.Error(err)
	}
}
