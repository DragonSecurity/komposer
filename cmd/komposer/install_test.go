package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitRoundTrip(t *testing.T) {
	cfg := serverFlags{
		listen:  "172.17.0.1:8080",
		dataDir: "/var/lib/komposer data", // a space
		network: "komposer",
		docker:  "docker",
		nft:     `sudo -n nft`, // spaces: must stay one argument
		backups: "/backups",
	}
	unit := renderUnit("/usr/local/bin/komposer", cfg)
	if !strings.Contains(unit, `"-nft" "sudo -n nft"`) {
		t.Fatalf("nft not quoted as one argument:\n%s", unit)
	}
	got, err := flagsFromUnit(unit)
	if err != nil {
		t.Fatal(err)
	}
	if got != cfg {
		t.Fatalf("round trip: got %+v, want %+v", got, cfg)
	}
}

func TestSystemdQuoteEscapes(t *testing.T) {
	for _, s := range []string{`a"b`, `back\slash`, `100%`, `$HOME`, `%h`} {
		words, err := systemdSplit(systemdQuote(s))
		if err != nil || len(words) != 1 || words[0] != s {
			t.Errorf("%q: got %q, %v", s, words, err)
		}
	}
	// systemd would expand these if left bare; quoting must neutralise them.
	if q := systemdQuote("$HOME %h"); !strings.Contains(q, "$$HOME") || !strings.Contains(q, "%%h") {
		t.Errorf("specifiers not escaped: %s", q)
	}
}

// An upgrade must not silently move to a new data dir or listen address.
func TestUpgradeKeepsUnsetFlags(t *testing.T) {
	prev := serverFlags{listen: "172.17.0.1:8080", dataDir: "/srv/komposer", network: "komposer", docker: "docker", nft: "nft"}
	given := serverFlags{listen: "127.0.0.1:8080", dataDir: "/var/lib/komposer", network: "komposer", docker: "docker", nft: "sudo -n nft"}
	got := mergeFlags(prev, given, map[string]bool{"nft": true})
	want := serverFlags{listen: "172.17.0.1:8080", dataDir: "/srv/komposer", network: "komposer", docker: "docker", nft: "sudo -n nft"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestHealthHost(t *testing.T) {
	for in, want := range map[string]string{
		"0.0.0.0:8080":    "127.0.0.1:8080",
		":8080":           "127.0.0.1:8080",
		"[::]:8080":       "[::1]:8080",
		"172.17.0.1:8080": "172.17.0.1:8080",
	} {
		if got := healthHost(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestCheckDataDir(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "data")
	os.MkdirAll(real, 0o755)
	os.WriteFile(filepath.Join(real, "komposer.db"), nil, 0o600)
	other := filepath.Join(t.TempDir(), "elsewhere")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "komposer.db"), nil, 0o600)
	empty := t.TempDir()

	// The incident: -data /opt/komposer when the data lives in /opt/komposer/data.
	if _, err := checkDataDir(root, ""); err == nil || !strings.Contains(err.Error(), "did you mean -data "+real) {
		t.Errorf("parent of the real dir: err = %v", err)
	}
	// Upgrade onto an empty dir while the current one has data.
	if _, err := checkDataDir(empty, real); err == nil || !strings.Contains(err.Error(), "start komposer empty") {
		t.Errorf("empty target on upgrade: err = %v", err)
	}
	// A deliberate move between two real data dirs is allowed, with a notice.
	if n, err := checkDataDir(other, real); err != nil || !strings.Contains(n, "changes from") {
		t.Errorf("move: notice=%q err=%v", n, err)
	}
	if n, err := checkDataDir(real, real); err != nil || n != "" {
		t.Errorf("same dir: notice=%q err=%v", n, err)
	}
	if n, err := checkDataDir(empty, ""); err != nil || n != "" {
		t.Errorf("fresh install: notice=%q err=%v", n, err)
	}
}
