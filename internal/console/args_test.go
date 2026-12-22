package console

import (
	"slices"
	"testing"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"/app migrate", []string{"/app", "migrate"}},
		{"  a\t b\nc  ", []string{"a", "b", "c"}},
		{`psql -c 'select 1;'`, []string{"psql", "-c", "select 1;"}},
		{`echo "a \"b\" c"`, []string{"echo", `a "b" c`}},
		{`a\ b`, []string{"a b"}},
		{`x '' y`, []string{"x", "", "y"}},
		{`$HOME;ls|wc`, []string{"$HOME;ls|wc"}},
	}
	for _, c := range cases {
		got, err := Split(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("Split(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "   ", `"open`, `'open`, `trailing\`} {
		if got, err := Split(bad); err == nil {
			t.Errorf("Split(%q) = %q; want an error", bad, got)
		}
	}
}

func TestProgram(t *testing.T) {
	cases := map[string]string{
		"psql -U app":                  "psql",
		"PGPASSWORD=x psql -U app":     "psql",
		"/app/bin/migrate up":          "/app/bin/migrate",
		"postgres://u:p@db/app":        "(command)",
		"$(cat /run/secrets/x) --flag": "(command)",
		"A=1 B=2":                      "(command)",
	}
	for in, want := range cases {
		if got := program(in); got != want {
			t.Errorf("program(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkerScanner(t *testing.T) {
	var m markerScanner
	var out []byte
	for _, chunk := range []string{"\x1b]53", "79;12", "3\aprompt$ ", "more"} {
		out = append(out, m.feed([]byte(chunk))...)
	}
	if m.sid != 123 || string(out) != "prompt$ more" {
		t.Errorf("sid %d, out %q", m.sid, out)
	}

	// A wrong ID is dropped, not trusted.
	var bad markerScanner
	if got := bad.feed([]byte("\x1b]5379;1\ahi")); bad.sid != 0 || string(got) != "hi" {
		t.Errorf("sid %d, out %q; pid 1 must not be a session to reap", bad.sid, got)
	}

	// No marker: held back, then shown once it is clearly not coming.
	var none markerScanner
	if got := none.feed([]byte("OCI runtime exec failed")); got != nil {
		t.Errorf("forwarded %q before the marker", got)
	}
	if got := string(none.pending()); got != "OCI runtime exec failed" {
		t.Errorf("pending = %q", got)
	}
	var flood markerScanner
	if got := flood.feed(make([]byte, maxHeld+1)); len(got) != maxHeld+1 || !flood.done {
		t.Errorf("flood: forwarded %d bytes, done %v", len(got), flood.done)
	}
}
