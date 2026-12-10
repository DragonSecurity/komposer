package stacks

import (
	"strings"
	"testing"

	"github.com/DragonSecurity/komposer/internal/compose"
)

func TestBackupPlan(t *testing.T) {
	p := backupPlan("/d/bao", []compose.Export{{Service: "web"}}, []compose.Mount{
		{Service: "web", Source: "/d/bao/data", Bind: true},
		{Service: "cache", Source: "vol", Target: "/c"},
		{Service: "cache", Source: "/srv/x", Target: "/x", Bind: true},
	})
	if strings.Join(p.Skipped, " ") != "data" || len(p.Uncovered) != 2 {
		t.Errorf("%+v", p)
	}
	for _, src := range []string{"/d", "/d/bao"} {
		if p := backupPlan("/d/bao", nil, []compose.Mount{{Source: src, Bind: true}}); strings.Join(p.Skipped, " ") != "." {
			t.Errorf("%s: %+v", src, p)
		}
	}
}
