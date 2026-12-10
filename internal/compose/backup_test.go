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
	for _, bad := range []string{
		`{name: ../../etc/cron.d/x, service: pg, command: x}`,
		`{name: files.tar, service: pg, command: x}`,
		`{name: a.partial, service: pg, command: x}`,
		`{name: a, command: x}`,
		`{name: a, service: pg}`,
		`{name: a, service: pg, command: x, env: ["A=B"]}`,
	} {
		if _, err := parse(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
