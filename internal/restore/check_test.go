package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DragonSecurity/komposer/internal/backup"
	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stackfs"
	"github.com/DragonSecurity/komposer/internal/store"
)

var snapTime = time.Date(2026, 12, 21, 2, 30, 0, 0, time.UTC)

// fakeFetcher writes a backup the way komposer lays one out.
type fakeFetcher struct {
	t        *testing.T
	manifest *backup.Manifest
	stacks   []string // in the database
	files    map[string]map[string]string
	exports  map[string]time.Time // stacks/<stack>/<export> → time
	tars     map[string][]byte    // replaces a stack's files.tar
	extra    []string             // folders that are not stacks
	err      error
}

func (f *fakeFetcher) Snapshot(context.Context, string) (backup.Snapshot, error) {
	return backup.Snapshot{ID: "0123456789abcdef", Time: snapTime}, f.err
}

func (f *fakeFetcher) Size(context.Context, backup.Snapshot) (uint64, error) { return 5 << 20, nil }

func (f *fakeFetcher) Restore(_ context.Context, _ backup.Snapshot, target string) error {
	t := f.t
	base := filepath.Join(target, "backups")
	os.MkdirAll(filepath.Join(base, "komposer"), 0o700)
	if f.manifest != nil {
		b, _ := json.Marshal(f.manifest)
		os.WriteFile(filepath.Join(base, backup.ManifestPath), b, 0o600)
	}

	// As a backup makes it: a live database, copied with VACUUM INTO.
	live := filepath.Join(t.TempDir(), "komposer.db")
	db, err := store.Open(live)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range f.stacks {
		if err := db.Create(&store.Stack{Name: name, Root: i == 0}).Error; err != nil {
			t.Fatal(err)
		}
	}
	db.Exec("CREATE TABLE firewall_applies (id integer primary key, status text)")
	db.Exec("INSERT INTO firewall_applies (status) VALUES ('confirmed'), ('rolled_back'), ('confirmed')")
	if err := db.Exec("VACUUM INTO ?", filepath.Join(base, "komposer", "komposer.db")).Error; err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.Close()
	}

	for name, files := range f.files {
		dir := filepath.Join(base, "stacks", name)
		os.MkdirAll(dir, 0o700)
		tarball, ok := f.tars[name]
		if !ok {
			src := t.TempDir()
			for p, content := range files {
				os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
				os.WriteFile(filepath.Join(src, p), []byte(content), 0o600)
			}
			var b bytes.Buffer
			if err := stackfs.Archive(src, nil, &b); err != nil {
				t.Fatal(err)
			}
			tarball = b.Bytes()
		}
		os.WriteFile(filepath.Join(dir, compose.ArchiveName), tarball, 0o600)
	}
	for p, at := range f.exports {
		p = filepath.Join(base, "stacks", filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("dump"), 0o600)
		os.Chtimes(p, at, at)
	}
	for _, d := range f.extra {
		os.MkdirAll(filepath.Join(base, "stacks", d), 0o700)
	}
	return nil
}

const blogCompose = `services:
  db: {image: postgres}
x-komposer:
  backup:
    - {name: pg.dump, service: db, command: pg_dump, ready: pg_isready, restore: pg_restore}
    - {name: old.dump, service: db, command: pg_dump}
    - {name: gone.dump, service: db, command: pg_dump, restore: pg_restore}
`

func goodFetcher(t *testing.T) *fakeFetcher {
	return &fakeFetcher{
		t:        t,
		manifest: &backup.Manifest{Format: backup.ManifestFormat, Time: snapTime, ServerSettings: backup.ServerSettings{Data: "/var/lib/komposer"}},
		stacks:   []string{"root", "blog"},
		files: map[string]map[string]string{
			"root": {"compose.yaml": "services: {proxy: {image: traefik}}", ".env": ""},
			"blog": {"compose.yaml": blogCompose, ".env": "A=1", "config/app.json": "{}"},
		},
		exports: map[string]time.Time{
			"blog/pg.dump":  snapTime.Add(-time.Minute),
			"blog/old.dump": snapTime.Add(-3 * 24 * time.Hour),
		},
		extra: []string{"deleted"},
	}
}

// fakeConfig answers for compose: blog mounts three paths from the host.
func fakeConfig(_ context.Context, t compose.Target) ([]byte, error) {
	if t.Project != "komposer-blog" {
		return []byte(`{"services": {}}`), nil
	}
	if _, err := os.Stat(filepath.Join(t.Dir, "config", "app.json")); err != nil {
		return nil, errors.New("not unpacked into the target folder")
	}
	return []byte(`{"services": {"db": {"volumes": [
		{"type": "bind", "source": "/etc/blog/unseal.key", "target": "/k"},
		{"type": "bind", "source": "/etc/blog/present", "target": "/p"},
		{"type": "bind", "source": "/var/lib/komposer/stacks/other/x", "target": "/o"},
		{"type": "bind", "source": "` + filepath.Join(t.Dir, "config") + `", "target": "/c"}
	]}}}`), nil
}

func check(t *testing.T, f *fakeFetcher) (Report, string) {
	t.Helper()
	tmp := t.TempDir()
	rep, err := Check(context.Background(), Options{
		Fetcher: f, Snapshot: "latest", Config: fakeConfig, TempDir: tmp,
		Exists: func(p string) bool { return p == "/etc/blog/present" },
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep, tmp
}

func has(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestCheck(t *testing.T) {
	rep, tmp := check(t, goodFetcher(t))

	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Errorf("left the copy behind: %v", entries)
	}
	if rep.Manifest == nil || rep.Snapshot.ID != "0123456789abcdef" || rep.FirewallApplies != 2 {
		t.Errorf("manifest %v, snapshot %v, firewall %d", rep.Manifest, rep.Snapshot, rep.FirewallApplies)
	}
	if len(rep.Stacks) != 2 || rep.Stacks[0].Name != "root" || rep.Stacks[1].Name != "blog" {
		t.Fatalf("stacks: %+v", rep.Stacks)
	}
	if strings.Join(rep.Ignored, " ") != "deleted" {
		t.Errorf("ignored: %v", rep.Ignored)
	}

	ex := rep.Stacks[1].Exports
	if len(ex) != 3 || !ex[0].Restore || ex[0].Stale || ex[1].Restore || !ex[1].Stale || !ex[2].Time.IsZero() {
		t.Errorf("exports: %+v", ex)
	}

	// Only the files outside every stack's folder; one of them is missing.
	if len(rep.HostFiles) != 2 || rep.HostFiles[0].Source != "/etc/blog/unseal.key" || rep.HostFiles[0].Present || !rep.HostFiles[1].Present {
		t.Errorf("host files: %+v", rep.HostFiles)
	}

	for _, p := range []string{"gone.dump is not in the backup", "/etc/blog/unseal.key"} {
		if !has(rep.Problems, p) {
			t.Errorf("no problem about %q in %q", p, rep.Problems)
		}
	}
	if len(rep.Problems) != 2 {
		t.Errorf("problems: %q", rep.Problems)
	}
	for _, w := range []string{"old.dump is from", "old.dump has no restore command"} {
		if !has(rep.Warnings, w) {
			t.Errorf("no warning about %q in %q", w, rep.Warnings)
		}
	}
}

func TestCheckManifest(t *testing.T) {
	f := goodFetcher(t)
	f.manifest = nil
	if rep, _ := check(t, f); !has(rep.Warnings, "no manifest") {
		t.Errorf("warnings: %q", rep.Warnings)
	}
	f = goodFetcher(t)
	f.manifest.Format = backup.ManifestFormat + 1
	if rep, _ := check(t, f); !has(rep.Problems, "a newer komposer") {
		t.Errorf("problems: %q", rep.Problems)
	}
}

func TestCheckBrokenStacks(t *testing.T) {
	var evil bytes.Buffer
	tw := tar.NewWriter(&evil)
	tw.WriteHeader(&tar.Header{Name: "../../escape", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()

	f := goodFetcher(t)
	f.stacks = append(f.stacks, "evil", "nofiles", "Bad_Name")
	f.files["evil"] = map[string]string{}
	f.tars = map[string][]byte{"evil": evil.Bytes()}
	rep, tmp := check(t, f)
	for _, p := range []string{"evil: its files cannot be restored", "nofiles: its files are not in the backup", `named "Bad_Name"`} {
		if !has(rep.Problems, p) {
			t.Errorf("no problem about %q in %q", p, rep.Problems)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "escape")); err == nil {
		t.Error("the archive wrote outside the stack's folder")
	}
}

func TestCheckRefusesWithoutSpace(t *testing.T) {
	tmp := t.TempDir()
	_, err := Check(context.Background(), Options{
		Fetcher: goodFetcher(t), TempDir: tmp,
		Free: func(string) (uint64, error) { return Headroom + 4<<20, nil }, // 1 MiB short
	})
	if err == nil || !strings.Contains(err.Error(), "-temp") {
		t.Fatalf("got %v", err)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Errorf("fetched anyway: %v", entries)
	}
}

func TestCheckFetchFails(t *testing.T) {
	f := goodFetcher(t)
	f.err = errors.New("wrong password")
	if _, err := Check(context.Background(), Options{Fetcher: f, TempDir: t.TempDir()}); err == nil {
		t.Error("no error")
	}
}
