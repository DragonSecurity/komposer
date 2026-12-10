package stacks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/store"
)

func newService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	// "false" makes any docker call fail loudly; these tests must not need it.
	svc, err := New(context.Background(), Config{DB: db, Runner: &compose.Runner{Docker: "false"}, DataDir: dir, Network: "komposer-test"})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestRootStackSeeded(t *testing.T) {
	svc := newService(t)
	root, err := svc.Get(context.Background(), RootName)
	if err != nil {
		t.Fatal(err)
	}
	if !root.Root || root.Compose == "" {
		t.Fatalf("root = %+v", root.Stack)
	}
}

func TestStackNamesCannotEscapeDataDir(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	for _, name := range []string{"../evil", "a/b", "..", "", "-flag", "UPPER", "root"} {
		_, err := svc.Create(ctx, CreateInput{Name: name, Compose: "services: {}"})
		if err == nil {
			t.Errorf("Create(%q) succeeded", name)
		}
		if _, err := svc.Get(ctx, name); err == nil && name != RootName {
			t.Errorf("Get(%q) succeeded", name)
		}
	}
	if _, err := os.Stat(filepath.Join(svc.dataDir, "evil")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a file was written outside the stacks directory")
	}
}

func TestCreateUpdateFiles(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, CreateInput{Name: "blog", Compose: "services: {}\n", Env: "A=1\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateInput{Name: "blog", Compose: "services: {}\n"}); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate create: err = %v", err)
	}
	info, err := os.Stat(filepath.Join(svc.dir("blog"), envFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf(".env mode = %v, want 0600", info.Mode().Perm())
	}

	bad := "services: [unclosed"
	if _, err := svc.Update(ctx, "blog", UpdateInput{Compose: &bad}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid YAML: err = %v", err)
	}
	got, _ := svc.Get(ctx, "blog")
	if got.Compose != "services: {}\n" {
		t.Errorf("rejected update still changed the file: %q", got.Compose)
	}
}

func TestRunRejectsUnknownAction(t *testing.T) {
	svc := newService(t)
	if _, err := svc.Run(context.Background(), RootName, "rm -rf"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}
