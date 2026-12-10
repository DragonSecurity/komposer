package firewall

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// --- A1: injection --------------------------------------------------------

func TestNormalizeRejectsInjection(t *testing.T) {
	base := DefaultPolicy()
	for name, mutate := range map[string]func(*Rule){
		"quote in description":  func(r *Rule) { r.Description = `x" ; flush ruleset ; "` },
		"semicolon":             func(r *Rule) { r.Description = "a; b" },
		"brace":                 func(r *Rule) { r.Description = "a } b" },
		"newline":               func(r *Rule) { r.Description = "a\nflush ruleset" },
		"dollar":                func(r *Rule) { r.Description = "$x" },
		"too long":              func(r *Rule) { r.Description = strings.Repeat("a", 65) },
		"source with statement": func(r *Rule) { r.Sources = []string{"1.2.3.4; flush ruleset"} },
		"source set breakout":   func(r *Rule) { r.Sources = []string{"1.2.3.4 } accept"} },
		"zoned source":          func(r *Rule) { r.Sources = []string{"fe80::1%eth0"} },
		"protocol not enum":     func(r *Rule) { r.Protocol = "tcp accept" },
		"action not enum":       func(r *Rule) { r.Action = "accept; drop" },
		"port zero":             func(r *Rule) { r.PortFrom = 0 },
		"port too high":         func(r *Rule) { r.PortFrom = 70000 },
		"range backwards":       func(r *Rule) { r.PortFrom, r.PortTo = 100, 50 },
	} {
		p := base
		p.Rules = append([]Rule(nil), base.Rules...)
		mutate(&p.Rules[0])
		if _, err := Normalize(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestRenderOnlyEmitsValidatedValues(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = true
	p.Rules = append(p.Rules, Rule{
		Description: "Office (VPN)", Protocol: ProtoBoth, PortFrom: 5000, PortTo: 5010,
		Sources: []string{"10.1.2.3", "10.1.0.0/16", "2001:db8::/32"}, Action: Accept, Enabled: true,
	})
	n, err := Normalize(p)
	if err != nil {
		t.Fatal(err)
	}
	script := Render(n)
	// Sources are re-rendered from parsed values: 10.1.2.3 became /32.
	for _, want := range []string{
		`ip saddr { 10.1.2.3/32, 10.1.0.0/16 } meta l4proto { tcp, udp } th dport 5000-5010 accept comment "Office (VPN)"`,
		`ip6 saddr { 2001:db8::/32 } meta l4proto { tcp, udp } th dport 5000-5010 accept`,
		`meta l4proto tcp ct original proto-dst 443 accept comment "HTTPS"`,
		"policy drop;",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q\n%s", want, script)
		}
	}
}

// --- A5: only komposer's table ---------------------------------------------

func TestRenderOnlyTouchesOwnTable(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = true
	for _, script := range []string{Render(p), RemoveScript} {
		if strings.Contains(script, "flush") {
			t.Errorf("script flushes:\n%s", script)
		}
		for _, m := range regexp.MustCompile(`(?m)^\s*(?:delete\s+)?table\s+(\S+\s+\S+)`).FindAllStringSubmatch(script, -1) {
			if m[1] != "inet komposer" && m[1] != "inet komposer {" {
				t.Errorf("script references table %q", m[1])
			}
		}
	}
}

func TestDisabledRemovesTable(t *testing.T) {
	if got := Render(DefaultPolicy()); got != RemoveScript {
		t.Fatalf("disabled policy rendered rules:\n%s", got)
	}
}

func TestFilterPublishedOff(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled, p.FilterPublished = true, false
	if strings.Contains(Render(p), "hook forward") {
		t.Fatal("forward chain rendered with filterPublished off")
	}
}

// --- A9: size limits ------------------------------------------------------

func TestLimits(t *testing.T) {
	p := DefaultPolicy()
	p.Rules = make([]Rule, MaxRules+1)
	for i := range p.Rules {
		p.Rules[i] = Rule{Protocol: ProtoTCP, PortFrom: 1, Action: Accept}
	}
	if _, err := Normalize(p); !errors.Is(err, ErrInvalid) {
		t.Errorf("%d rules: err = %v", MaxRules+1, err)
	}
	p = DefaultPolicy()
	for i := range MaxSourcesPerRule + 1 {
		p.Rules[0].Sources = append(p.Rules[0].Sources, "10.0.0."+string(rune('0'+i%10)))
	}
	if _, err := Normalize(p); !errors.Is(err, ErrInvalid) {
		t.Errorf("%d sources: err = %v", MaxSourcesPerRule+1, err)
	}
}

// --- A2: lockout guard ----------------------------------------------------

func TestGuard(t *testing.T) {
	ssh := []GuardPort{{Port: 22, Label: "SSH"}}
	enabled := func(rules ...Rule) Policy {
		p := DefaultPolicy()
		p.Enabled, p.Rules = true, rules
		return p
	}
	accept22 := Rule{Protocol: ProtoTCP, PortFrom: 22, Action: Accept, Enabled: true}
	drop22 := Rule{Protocol: ProtoTCP, PortFrom: 22, Action: Drop, Enabled: true}
	office22 := Rule{Protocol: ProtoTCP, PortFrom: 22, Action: Accept, Enabled: true, Sources: []string{"10.0.0.0/8"}}
	allTCP := Rule{Protocol: ProtoBoth, PortFrom: 1, PortTo: 65535, Action: Accept, Enabled: true}

	cases := []struct {
		name string
		p    Policy
		want string // "", Block or Warn
	}{
		{"allowed", enabled(accept22), ""},
		{"range covers ssh", enabled(allTCP), ""},
		{"no ssh rule, default drop", enabled(), Block},
		{"drop placed above accept", enabled(drop22, accept22), Block},
		{"disabled accept rule", enabled(Rule{Protocol: ProtoTCP, PortFrom: 22, Action: Accept}), Block},
		{"source-limited only", enabled(office22), Warn},
		{"udp rule does not count", enabled(Rule{Protocol: ProtoUDP, PortFrom: 22, Action: Accept, Enabled: true}), Block},
		{"firewall disabled", DefaultPolicy(), ""},
	}
	accepting := enabled()
	accepting.DefaultPolicy = Accept
	cases = append(cases, struct {
		name string
		p    Policy
		want string
	}{"default accept", accepting, ""})

	for _, c := range cases {
		fs := Check(c.p, ssh)
		got := ""
		if len(fs) > 0 {
			got = fs[0].Severity
		}
		if got != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.name, got, fs, c.want)
		}
	}
}

// --- service: trial, confirm, rollback, recovery --------------------------

type fakeNft struct {
	mu      sync.Mutex
	applied []string
	failOn  string
}

func (f *fakeNft) Available(context.Context) error           { return nil }
func (f *fakeNft) Check(context.Context, string) error       { return nil }
func (f *fakeNft) ListTable(context.Context) (string, error) { return f.last(), nil }
func (f *fakeNft) ListTables(context.Context) ([]string, error) {
	return []string{"ip nat", "inet komposer"}, nil
}
func (f *fakeNft) Apply(_ context.Context, s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn != "" && strings.Contains(s, f.failOn) {
		return errors.New("boom")
	}
	f.applied = append(f.applied, s)
	return nil
}
func (f *fakeNft) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applied) == 0 {
		return ""
	}
	return f.applied[len(f.applied)-1]
}

func newTestService(t *testing.T, window time.Duration) (*Service, *fakeNft, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fw.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	nft := &fakeNft{}
	s, err := New(db, nft, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.window = func(Policy) time.Duration { return window }
	p := DefaultPolicy()
	p.Enabled = true
	if _, err := s.SavePolicy(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return s, nft, db
}

func TestApplyConfirm(t *testing.T) {
	s, nft, _ := newTestService(t, time.Hour)
	ctx := context.Background()
	rec, err := s.Apply(ctx, false, "10.0.0.5:1234")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != StatusPending || !strings.Contains(nft.last(), "hook input") {
		t.Fatalf("rec=%+v last=%q", rec, nft.last())
	}
	conf, err := s.Confirm(ctx, "10.0.0.5:9999")
	if err != nil || conf.Status != StatusConfirmed || conf.FinishedBy != "10.0.0.5:9999" {
		t.Fatalf("confirm = %+v, %v", conf, err)
	}
	if _, err := s.Confirm(ctx, ""); !errors.Is(err, ErrNoPending) {
		t.Fatalf("second confirm: %v", err)
	}
}

func TestApplyTimesOutAndRollsBack(t *testing.T) {
	s, nft, db := newTestService(t, 50*time.Millisecond)
	rec, err := s.Apply(context.Background(), false, "c")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var got ApplyRecord
		db.First(&got, rec.ID)
		if got.Status == StatusRolledBack {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status = %s, want rolled_back", got.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if nft.last() != RemoveScript {
		t.Fatalf("rollback applied %q, want the previous (empty) state", nft.last())
	}
}

// A7
func TestSecondApplyWhilePendingIsBusy(t *testing.T) {
	s, _, _ := newTestService(t, time.Hour)
	if _, err := s.Apply(context.Background(), false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(context.Background(), false, ""); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
}

// A2
func TestApplyRefusesLockoutUnlessForced(t *testing.T) {
	s, nft, _ := newTestService(t, time.Hour)
	ctx := context.Background()
	p, _ := s.Policy(ctx)
	p.Rules = p.Rules[1:] // drop the SSH rule
	if _, err := s.SavePolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, false, ""); !errors.Is(err, ErrLockout) {
		t.Fatalf("err = %v, want ErrLockout", err)
	}
	if nft.last() != "" {
		t.Fatal("a refused apply touched nft")
	}
	rec, err := s.Apply(ctx, true, "")
	if err != nil || !rec.Forced {
		t.Fatalf("forced apply = %+v, %v", rec, err)
	}
}

// A3
func TestRecoverRollsBackStaleTrial(t *testing.T) {
	s, nft, db := newTestService(t, time.Hour)
	ctx := context.Background()
	if _, err := s.Apply(ctx, false, ""); err != nil {
		t.Fatal(err)
	}
	confirmed := nft.last()
	if _, err := s.Confirm(ctx, ""); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Policy(ctx)
	p.AllowPing = false
	s.SavePolicy(ctx, p)
	if _, err := s.Apply(ctx, false, ""); err != nil {
		t.Fatal(err)
	}

	// Simulate a restart: a fresh service over the same database.
	s2, err := New(db, nft, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	var pending int64
	db.Model(&ApplyRecord{}).Where("status = ?", StatusPending).Count(&pending)
	if pending != 0 {
		t.Fatalf("%d trials still pending after recovery", pending)
	}
	if nft.last() != confirmed {
		t.Fatal("recovery did not reload the last confirmed ruleset")
	}
}

func TestRecoverWithNoHistoryLeavesHostAlone(t *testing.T) {
	s, nft, _ := newTestService(t, time.Hour)
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(nft.applied) != 0 {
		t.Fatal("recovery touched a host komposer never managed")
	}
}

func TestFailedApplyIsRecordedAndNotPending(t *testing.T) {
	s, nft, _ := newTestService(t, time.Hour)
	nft.failOn = "hook input"
	if _, err := s.Apply(context.Background(), false, ""); err == nil {
		t.Fatal("apply succeeded")
	}
	nft.failOn = ""
	if _, err := s.Apply(context.Background(), false, ""); err != nil {
		t.Fatalf("a failed apply left the service busy: %v", err)
	}
}

func TestListenGuard(t *testing.T) {
	ifaces := map[string]string{"172.17.0.1": "docker0", "172.18.0.1": "br-3f2a9c", "203.0.113.7": "eth0"}
	ifaceOf := func(a netip.Addr) string { return ifaces[a.String()] }
	for listen, guarded := range map[string]bool{
		"127.0.0.1:8080":   false, // loopback
		"[::1]:8080":       false,
		"localhost:8080":   false,
		"172.17.0.1:8080":  false, // docker0: behind the root proxy
		"172.18.0.1:8080":  false, // a compose network's bridge
		"203.0.113.7:8080": true,  // public interface
		"0.0.0.0:8080":     true,  // every interface, including public ones
		":8080":            true,
	} {
		if got := len(ListenGuard(listen, ifaceOf)) > 0; got != guarded {
			t.Errorf("%s: guarded = %v, want %v", listen, got, guarded)
		}
	}
}

func TestRenderedBridgesMatchGuard(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = true
	script := Render(p)
	for _, i := range ContainerIfaces {
		if !strings.Contains(script, `iifname "`+i+`" accept`) {
			t.Errorf("ruleset does not accept %s, but the guard assumes it does", i)
		}
	}
}
