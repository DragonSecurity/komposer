package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeNetworkDocker answers `docker network inspect|create` from a state file,
// the way the daemon does, and logs each create. Its mode decides how create
// behaves:
//
//	ok      create succeeds unless the network exists ("already exists")
//	raced   another process creates the network just before this create
//	broken  create fails and no network appears
const fakeNetworkDocker = `#!/bin/sh
state="$FAKE_DIR/network"
case "$1 $2" in
"network inspect")
  [ -e "$state" ] && exit 0
  echo "Error response from daemon: network $3 not found" >&2; exit 1 ;;
"network create")
  echo create >> "$FAKE_DIR/creates"
  case "$FAKE_MODE" in
  raced) : > "$state" ;;
  broken) echo "Error response from daemon: permission denied" >&2; exit 1 ;;
  esac
  if [ -e "$state" ]; then
    echo "Error response from daemon: network with name komposer already exists" >&2; exit 1
  fi
  sleep 0.1
  : > "$state" ;;
*) echo "unexpected: $*" >&2; exit 2 ;;
esac
`

func fakeNetworkRunner(t *testing.T, mode string) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(fakeNetworkDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("FAKE_MODE", mode)
	return &Runner{Docker: bin}, dir
}

func creates(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "creates"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "create")
}

// Stacks starting at once on a new host all find the network missing.
func TestEnsureNetworkConcurrent(t *testing.T) {
	r, dir := fakeNetworkRunner(t, "ok")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- r.EnsureNetwork(context.Background(), "komposer") })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("EnsureNetwork: %v", err)
		}
	}
	if n := creates(t, dir); n != 1 {
		t.Errorf("created the network %d times, want once", n)
	}
}

// Another process (a second komposer, or someone at a shell) wins the race.
func TestEnsureNetworkCreatedMeanwhile(t *testing.T) {
	r, _ := fakeNetworkRunner(t, "raced")
	if err := r.EnsureNetwork(context.Background(), "komposer"); err != nil {
		t.Errorf("EnsureNetwork: %v; the network exists, so this is success", err)
	}
}

func TestEnsureNetworkFails(t *testing.T) {
	r, _ := fakeNetworkRunner(t, "broken")
	err := r.EnsureNetwork(context.Background(), "komposer")
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("EnsureNetwork = %v; want the create error", err)
	}
}

func TestEnsureNetworkExists(t *testing.T) {
	r, dir := fakeNetworkRunner(t, "ok")
	if err := os.WriteFile(filepath.Join(dir, "network"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.EnsureNetwork(context.Background(), "komposer"); err != nil {
		t.Fatal(err)
	}
	if n := creates(t, dir); n != 0 {
		t.Errorf("created an existing network %d times", n)
	}
}
