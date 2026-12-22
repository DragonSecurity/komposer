package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stacks"
	"github.com/DragonSecurity/komposer/internal/store"
)

type fakeSource struct {
	out string
	err error
}

func (f *fakeSource) StackNames(context.Context) ([]string, error) { return []string{"kc"}, nil }
func (f *fakeSource) BackupPlan(context.Context, string) (stacks.BackupPlan, error) {
	return stacks.BackupPlan{Exports: []compose.Export{{Name: "pg.dump", Service: "pg"}}}, nil
}
func (f *fakeSource) Export(_ context.Context, _ string, _ compose.Export, w io.Writer) error {
	io.WriteString(w, f.out)
	return f.err
}
func (f *fakeSource) ArchiveFiles(_ context.Context, _ string, _ []string, w io.Writer) error {
	_, err := io.WriteString(w, "tar")
	return err
}

type fakeRepo struct {
	ran  []string
	fail map[string]error
}

func (f *fakeRepo) Prepare(context.Context) error { return nil }
func (f *fakeRepo) Run(_ context.Context, _ Settings, args ...string) (string, error) {
	f.ran = append(f.ran, args[0])
	return "", f.fail[args[0]]
}

func setup(t *testing.T) (*Service, *fakeSource, *fakeRepo) {
	t.Helper()
	data := t.TempDir()
	db, err := store.Open(filepath.Join(data, "komposer.db"))
	if err != nil {
		t.Fatal(err)
	}
	src, repo := &fakeSource{out: "good"}, &fakeRepo{fail: map[string]error{}}
	s, err := New(context.Background(), Config{DB: db, Source: src, DataDir: data, Dir: filepath.Join(t.TempDir(), "backups"),
		Server: ServerSettings{Listen: "172.17.0.1:8080", Data: "/var/lib/komposer", Network: "komposer"}})
	if err != nil {
		t.Fatal(err)
	}
	s.repo = repo
	return s, src, repo
}

func good() Settings {
	st := defaultSettings()
	st.Repository, st.AccessKeyID, st.SecretAccessKey, st.Password = "s3:https://s3.example.com/b/k", "id", "secret", strings.Repeat("x", 16)
	return st
}

func runOnce(t *testing.T, s *Service) BackupRun {
	t.Helper()
	if _, err := s.Start(context.Background(), "manual"); err != nil {
		t.Fatal(err)
	}
	s.Wait()
	runs, err := s.Runs(context.Background(), 1)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	return runs[0]
}

func TestRun(t *testing.T) {
	s, src, repo := setup(t)
	if _, err := s.Start(context.Background(), "manual"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ran without settings: %v", err)
	}
	if err := s.SaveSettings(good()); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(s.cfg.Dir, "stacks", "kc", "pg.dump")
	if r := runOnce(t, s); r.Status != Succeeded || !r.Uploaded || r.FinishedAt == nil {
		t.Fatalf("%+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.Dir, "komposer", "komposer.db")); !strings.HasPrefix(string(b), "SQLite format 3") {
		t.Error("the database copy is not a database")
	}
	var m Manifest
	if b, err := os.ReadFile(filepath.Join(s.cfg.Dir, ManifestPath)); err != nil || json.Unmarshal(b, &m) != nil {
		t.Fatalf("manifest: %s, %v", b, err)
	}
	if m.Format != ManifestFormat || m.Listen != "172.17.0.1:8080" || m.Data != "/var/lib/komposer" || m.Time.IsZero() {
		t.Errorf("manifest: %+v", m)
	}

	// A failed or empty export fails the run but keeps the last good copy,
	// and what did work still goes off-site.
	for _, c := range []fakeSource{{out: "half", err: errors.New("boom")}, {out: ""}} {
		*src = c
		repo.ran = nil
		r := runOnce(t, s)
		b, _ := os.ReadFile(dump)
		if r.Status != Failed || !r.Uploaded || string(b) != "good" || strings.Join(repo.ran, " ") != "unlock backup forget check" {
			t.Errorf("%+v: %+v, dump %q, ran %v", c, r, b, repo.ran)
		}
	}
	if fi, _ := os.Stat(dump); fi.Mode().Perm() != 0o600 {
		t.Error("dump is readable by others")
	}

	// Never delete old backups when the new one did not arrive.
	*src = fakeSource{out: "good"}
	repo.fail["backup"], repo.ran = errors.New("offline"), nil
	if r := runOnce(t, s); r.Status != Failed || r.Uploaded || strings.Join(repo.ran, " ") != "unlock backup" {
		t.Errorf("%+v, ran %v", r, repo.ran)
	}
}

func TestSchedule(t *testing.T) {
	s, _, _ := setup(t)
	day := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, time.UTC) }
	s.now = func() time.Time { return day(14, 0) }
	st := good()
	st.Enabled = true
	if err := s.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	st, _ = s.loadSettings()
	check := func(now time.Time, want bool) {
		t.Helper()
		s.now = func() time.Time { return now }
		if got, err := s.due(st); err != nil || got != want {
			t.Errorf("%s: due=%v, %v", now, got, err)
		}
	}
	check(day(15, 0), false)    // enabled after today's time
	check(day(24+2, 29), false) // not yet
	check(day(24+2, 30), true)  // on time
	check(day(24*3+9, 0), true) // host was off: catch up
	s.now = func() time.Time { return day(24*3+9, 0) }
	runOnce(t, s)
	check(day(24*3+9, 1), false)
	check(day(24*4+2, 30), true)
}

func TestSettings(t *testing.T) {
	s, _, _ := setup(t)
	if err := s.SaveSettings(good()); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(s.settingsPath()); fi.Mode().Perm() != 0o600 {
		t.Error("settings are readable by others")
	}
	st := good()
	st.SecretAccessKey, st.Password = "", ""
	if err := s.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.loadSettings(); got.SecretAccessKey != "secret" || got.Password == "" {
		t.Error("saving without secrets lost them")
	}
	for name, f := range map[string]func(*Settings){
		"local path":  func(s *Settings) { s.Repository = "/etc" },
		"other kind":  func(s *Settings) { s.Repository = "rclone:x" },
		"no bucket":   func(s *Settings) { s.Repository = "s3:https://h" },
		"time":        func(s *Settings) { s.Time = "24:00" },
		"keep none":   func(s *Settings) { s.KeepDaily = 0 },
		"short pass":  func(s *Settings) { s.Password = "x" },
		"newline key": func(s *Settings) { s.AccessKeyID = "a\nB=c" },
	} {
		st := good()
		f(&st)
		if err := s.SaveSettings(st); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestConnectOnlyCreatesWhenAsked(t *testing.T) {
	s, _, repo := setup(t)
	s.SaveSettings(good())
	repo.fail["cat"] = &resticError{code: exitNoRepository}
	if c, err := s.Connect(context.Background(), false); err != nil || c.Status != "missing" || len(repo.ran) != 1 {
		t.Fatal(c, err, repo.ran)
	}
	if c, err := s.Connect(context.Background(), true); err != nil || c.Status != "ready" {
		t.Fatal(c, err)
	}
	repo.fail["cat"], repo.ran = &resticError{code: exitWrongPassword}, nil
	if _, err := s.Connect(context.Background(), true); err == nil || len(repo.ran) != 1 {
		t.Fatal("created over a repository it could not open")
	}
}

func TestPickSnapshot(t *testing.T) {
	at := func(d int) time.Time { return time.Date(2026, 12, d, 2, 30, 0, 0, time.UTC) }
	all := []Snapshot{{"aa11", at(20)}, {"ab22", at(21)}, {"cc33", at(19)}}
	for id, want := range map[string]string{"latest": "ab22", "": "ab22", "cc": "cc33", "aa11": "aa11"} {
		if got, err := pickSnapshot(all, id); err != nil || got.ID != want {
			t.Errorf("%q: got %v, %v; want %s", id, got.ID, err, want)
		}
	}
	for _, id := range []string{"a", "zz"} {
		if _, err := pickSnapshot(all, id); err == nil {
			t.Errorf("%q: picked one", id)
		}
	}
	if _, err := pickSnapshot(nil, "latest"); err == nil {
		t.Error("picked from nothing")
	}
}

func TestUsable(t *testing.T) {
	if err := good().Usable(); err != nil {
		t.Error(err)
	}
	st := good()
	st.Repository = "/local/path"
	if st.Usable() == nil {
		t.Error("accepted a repository that is not s3:https://")
	}
	st = good()
	st.Password = ""
	if st.Usable() == nil {
		t.Error("accepted no password")
	}
}
