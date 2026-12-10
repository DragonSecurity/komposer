package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestReadOnlyBindMountsAreHashed(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(dir, "config"), 0o755)
	file := filepath.Join(dir, "config", "config.json")
	hash := func(source string, ro bool) string {
		t.Helper()
		n := fmt.Sprintf(`{"services":{"web":{"volumes":[{"type":"bind","source":%q,"target":"/c","read_only":%v}]}}}`, source, ro)
		out, err := Overlay(OverlayOptions{Dir: dir, HashKey: []byte("k")}, []byte(n))
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	os.WriteFile(file, []byte("1"), 0o644)
	a := hash(filepath.Join(dir, "config"), true)
	if a == "" || a != hash(filepath.Join(dir, "config"), true) {
		t.Fatal("not hashed, or not stable")
	}
	os.WriteFile(file, []byte("2"), 0o644)
	if a == hash(filepath.Join(dir, "config"), true) {
		t.Error("an edit did not change the hash")
	}
	for _, src := range []string{outside, dir, filepath.Join(dir, "missing")} {
		if h := hash(src, true); h != "" {
			t.Errorf("%s was hashed", src)
		}
	}
	if h := hash(filepath.Join(dir, "config"), false); h != "" {
		t.Error("a writable mount was hashed")
	}
}
