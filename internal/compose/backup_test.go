package compose

import "testing"

func TestExports(t *testing.T) {
	parse := func(entry string) (Extension, error) {
		return ParseExtension([]byte("x-komposer:\n  backup:\n    - " + entry + "\n"))
	}
	x, err := parse(`{name: pg.dump, service: pg, command: "pg_dump $$DB", env: [A_B]}`)
	if err != nil || x.Backup[0].Command != "pg_dump $DB" {
		t.Fatal(x, err)
	}
	x, err = parse(`{name: pg.dump, service: pg, command: x, ready: "pg_isready -U $$U", restore: "pg_restore -d $$DB"}`)
	if err != nil || x.Backup[0].Ready != "pg_isready -U $U" || x.Backup[0].Restore != "pg_restore -d $DB" {
		t.Fatal(x, err)
	}
	for _, bad := range []string{
		`{name: ../../etc/cron.d/x, service: pg, command: x}`,
		`{name: files.tar, service: pg, command: x}`,
		`{name: a.partial, service: pg, command: x}`,
		`{name: a, command: x}`,
		`{name: a, service: pg}`,
		`{name: a, service: pg, command: x, env: ["A=B"]}`,
		`{name: a, service: pg, command: x, ready: "true"}`,
	} {
		if _, err := parse(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestHostPaths(t *testing.T) {
	normalized := `{"services": {
		"bao": {"volumes": [
			{"type": "bind", "source": "/etc/openbao/unseal.key", "target": "/k", "read_only": true},
			{"type": "bind", "source": "/d/bao/config", "target": "/config"},
			{"type": "bind", "source": "/d/bao", "target": "/all"},
			{"type": "bind", "source": "/d/bao-other/x", "target": "/other"},
			{"type": "bind", "source": "/var/run/docker.sock", "target": "/s"},
			{"type": "volume", "source": "data", "target": "/data"}
		]}}}`
	got, err := HostPaths([]byte(normalized), "/d/bao")
	if err != nil {
		t.Fatal(err)
	}
	want := []HostPath{{"bao", "/etc/openbao/unseal.key", "/k"}, {"bao", "/d/bao-other/x", "/other"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %v, want %v", got, want)
	}
}
