package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/DragonSecurity/komposer/internal/compose"
)

// fakeScript stands in for `docker exec -it … sh -c wrapper`: it prints the
// wrapper's marker with the session ID it is given, then answers lines.
const fakeScript = `printf '\033]5379;%s\007' "$1"
echo READY
while IFS= read -r line; do
  case $line in
    size) stty size ;;
    exit*) exit ${line#exit } ;;
    *) printf 'got:%s\n' "$line" ;;
  esac
done`

// fakeNoMarker is a container without sh, or a command that never started.
const fakeNoMarker = `echo READY
while IFS= read -r line; do printf 'got:%s\n' "$line"; done`

type fakeDocker struct {
	mu       sync.Mutex
	shell    string
	shellErr error
	script   string
	argvs    [][]string
	reaps    []string
	bySID    map[int]*exec.Cmd
	next     int
}

func newFake() *fakeDocker {
	return &fakeDocker{shell: "bash", script: fakeScript, bySID: map[int]*exec.Cmd{}, next: 4242}
}

func (f *fakeDocker) Shell(context.Context, string) (string, error) { return f.shell, f.shellErr }

func (f *fakeDocker) ConsoleCmd(container string, env []string, argv ...string) *exec.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.argvs = append(f.argvs, argv)
	sid := f.next
	f.next++
	cmd := exec.Command("sh", "-c", f.script, "sh", strconv.Itoa(sid))
	f.bySID[sid] = cmd
	return cmd
}

// Reap ends the fake console the way SIGHUP ends a real session.
func (f *fakeDocker) Reap(_ context.Context, _ string, sid int, sig string) (int, error) {
	f.mu.Lock()
	f.reaps = append(f.reaps, fmt.Sprintf("%d %s", sid, sig))
	cmd := f.bySID[sid]
	f.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return 0, nil
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		return 0, nil // already gone
	}
	return 1, nil
}

func (f *fakeDocker) reaped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reaps)
}

func (f *fakeDocker) lastArgv() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.argvs[len(f.argvs)-1]
}

var testContainers = []compose.Container{
	{Name: "komposer-blog-web-1", Service: "web", State: "running"},
	{Name: "komposer-blog-old-1", Service: "old", State: "exited"},
}

func newManager(t *testing.T, f *fakeDocker, tweak func(*Config)) (*Manager, *httptest.Server) {
	t.Helper()
	cfg := Config{
		Docker: f,
		Containers: func(_ context.Context, stack string) ([]compose.Container, error) {
			if stack != "blog" {
				return nil, errors.New("no such stack")
			}
			return testContainers, nil
		},
		Grace: 10 * time.Millisecond,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	m := New(cfg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/console", func(w http.ResponseWriter, r *http.Request) { m.ServeWS(w, r, "test-client") })
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.CloseAll(ctx)
		srv.Close()
	})
	return m, srv
}

func mint(t *testing.T, m *Manager, command string) Ticket {
	t.Helper()
	tk, err := m.Mint(context.Background(), Request{Stack: "blog", Container: "komposer-blog-web-1", Command: command, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	return tk
}

func dial(srv *httptest.Server, ticket, origin string) (*websocket.Conn, *http.Response, error) {
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/console"
	if origin == "" {
		origin = srv.URL
	}
	protos := []string{Subprotocol}
	if ticket != "" {
		protos = append(protos, ticketPrefix+ticket)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, u, &websocket.DialOptions{
		Subprotocols: protos,
		HTTPHeader:   http.Header{"Origin": {origin}},
	})
}

func open(t *testing.T, srv *httptest.Server, ticket string) *client {
	t.Helper()
	c, _, err := dial(srv, ticket, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cl := &client{c: c}
	cl.expect(t, "READY")
	return cl
}

// client reads a console's output and control messages.
type client struct {
	c    *websocket.Conn
	out  bytes.Buffer
	ctrl []message
	err  error
}

func (cl *client) send(t *testing.T, s string) {
	t.Helper()
	if err := cl.c.Write(context.Background(), websocket.MessageBinary, []byte(s)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func (cl *client) control(t *testing.T, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := cl.c.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatalf("write control: %v", err)
	}
}

// read takes one message; false once the connection has ended.
func (cl *client) read(ctx context.Context) bool {
	typ, data, err := cl.c.Read(ctx)
	if err != nil {
		cl.err = err
		return false
	}
	if typ == websocket.MessageBinary {
		cl.out.Write(data)
	} else {
		var msg message
		_ = json.Unmarshal(data, &msg)
		cl.ctrl = append(cl.ctrl, msg)
	}
	return true
}

func (cl *client) expect(t *testing.T, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for !strings.Contains(cl.out.String(), want) {
		if !cl.read(ctx) {
			t.Fatalf("connection ended (%v) before %q; output so far %q", cl.err, want, cl.out.String())
		}
	}
}

// drain reads until the server closes the connection.
func (cl *client) drain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for cl.read(ctx) {
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestConsoleRoundTrip(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, nil)
	tk := mint(t, m, "")
	if tk.Shell != "bash" || !tk.Cleanup {
		t.Fatalf("ticket = %+v; want bash with cleanup", tk)
	}
	if len(f.argvs) != 0 {
		t.Fatalf("docker ran before the connection: %v", f.argvs)
	}

	cl := open(t, srv, tk.Value)
	if got := f.lastArgv(); !slices.Equal(got, []string{"sh", "-c", wrapper, "sh", "bash"}) {
		t.Errorf("argv = %q", got)
	}
	cl.send(t, "hello\n")
	cl.expect(t, "got:hello")

	cl.control(t, message{Type: "resize", Cols: 100, Rows: 30})
	cl.send(t, "size\n")
	cl.expect(t, "30 100")

	cl.send(t, "exit 3\n")
	cl.drain(t)
	if s := cl.out.String(); strings.Contains(s, "\x1b]5379") || strings.Contains(s, "4242") {
		t.Errorf("the marker reached the terminal: %q", s)
	}
	if len(cl.ctrl) != 1 || cl.ctrl[0].Type != "exit" || cl.ctrl[0].Code == nil || *cl.ctrl[0].Code != 3 {
		t.Errorf("control messages = %+v; want exit code 3", cl.ctrl)
	}
	if websocket.CloseStatus(cl.err) != websocket.StatusNormalClosure {
		t.Errorf("close = %v; want a normal closure", cl.err)
	}
	// Even after a normal exit, background jobs are ended.
	waitFor(t, "the session to be reaped", func() bool { return slices.Contains(f.reaped(), "4242 HUP") })
	waitFor(t, "the slot to be released", func() bool { return m.Open() == 0 })
}

func TestConsoleCommandRunsInContainerShell(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, nil)
	tk := mint(t, m, `psql -U "$POSTGRES_USER"; touch /tmp/pwned`)
	cl := open(t, srv, tk.Value)
	defer cl.c.CloseNow()
	// The whole command is one argument for the container's sh -c: no shell
	// on the host ever parses it.
	want := []string{"sh", "-c", wrapper, "sh", "sh", "-c", `psql -U "$POSTGRES_USER"; touch /tmp/pwned`}
	if got := f.lastArgv(); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestConsoleRefusals(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, func(c *Config) { c.TicketTTL = 300 * time.Millisecond })

	status := func(ticket, origin string) int {
		t.Helper()
		c, resp, err := dial(srv, ticket, origin)
		if err == nil {
			c.CloseNow()
			return http.StatusSwitchingProtocols
		}
		if resp == nil {
			t.Fatalf("dial: %v", err)
		}
		return resp.StatusCode
	}

	if got := status("", ""); got != http.StatusUnauthorized {
		t.Errorf("no ticket: %d, want 401", got)
	}
	if got := status(strings.Repeat("ab", 32), ""); got != http.StatusUnauthorized {
		t.Errorf("made-up ticket: %d, want 401", got)
	}

	tk := mint(t, m, "")
	if got := status(tk.Value, "https://evil.example"); got != http.StatusForbidden {
		t.Errorf("foreign origin: %d, want 403", got)
	}
	cl := open(t, srv, tk.Value) // the refused origin did not use the ticket up
	cl.c.CloseNow()
	if got := status(tk.Value, ""); got != http.StatusUnauthorized {
		t.Errorf("used ticket: %d, want 401", got)
	}

	old := mint(t, m, "")
	time.Sleep(400 * time.Millisecond)
	if got := status(old.Value, ""); got != http.StatusUnauthorized {
		t.Errorf("expired ticket: %d, want 401", got)
	}
}

func TestMintRefusals(t *testing.T) {
	f := newFake()
	m, _ := newManager(t, f, nil)
	ctx := context.Background()
	cases := []struct {
		name string
		req  Request
		want error
	}{
		{"other stack", Request{Stack: "other", Container: "komposer-blog-web-1", Cols: 80, Rows: 24}, nil},
		{"not in stack", Request{Stack: "blog", Container: "komposer-restic", Cols: 80, Rows: 24}, ErrNotFound},
		{"container id", Request{Stack: "blog", Container: "4f2a9c1e7b3d", Cols: 80, Rows: 24}, ErrNotFound},
		{"stopped", Request{Stack: "blog", Container: "komposer-blog-old-1", Cols: 80, Rows: 24}, ErrNotRunning},
		{"too wide", Request{Stack: "blog", Container: "komposer-blog-web-1", Cols: 1001, Rows: 24}, ErrInvalid},
		{"no rows", Request{Stack: "blog", Container: "komposer-blog-web-1", Cols: 80, Rows: 0}, ErrInvalid},
		{"NUL", Request{Stack: "blog", Container: "komposer-blog-web-1", Command: "a\x00b", Cols: 80, Rows: 24}, ErrInvalid},
		{"too long", Request{Stack: "blog", Container: "komposer-blog-web-1", Command: strings.Repeat("x", MaxCommand+1), Cols: 80, Rows: 24}, ErrInvalid},
	}
	for _, c := range cases {
		_, err := m.Mint(ctx, c.req)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	if len(f.argvs) != 0 {
		t.Errorf("a refused request ran docker: %v", f.argvs)
	}
}

func TestConsoleNoShell(t *testing.T) {
	f := newFake()
	f.shell, f.shellErr, f.script = "", compose.ErrNoShell, fakeNoMarker
	m, srv := newManager(t, f, nil)

	if _, err := m.Mint(context.Background(), Request{Stack: "blog", Container: "komposer-blog-web-1", Cols: 80, Rows: 24}); !errors.Is(err, ErrNoShell) {
		t.Fatalf("no command: err = %v, want ErrNoShell", err)
	}
	if _, err := m.Mint(context.Background(), Request{Stack: "blog", Container: "komposer-blog-web-1", Command: `/app "unclosed`, Cols: 80, Rows: 24}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad quoting: err = %v, want ErrInvalid", err)
	}
	tk := mint(t, m, `/app migrate --name 'a b' $HOME`)
	if tk.Cleanup || tk.Shell != "" {
		t.Fatalf("ticket = %+v; want no shell and no cleanup", tk)
	}
	cl := open(t, srv, tk.Value)
	if got, want := f.lastArgv(), []string{"/app", "migrate", "--name", "a b", "$HOME"}; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	cl.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "the slot to be released", func() bool { return m.Open() == 0 })
	if r := f.reaped(); len(r) != 0 {
		t.Errorf("reaped %v without a session ID", r)
	}
}

func TestConsoleNeverStarted(t *testing.T) {
	f := newFake()
	f.script = `echo 'OCI runtime exec failed: exec failed: unable to start container process: exec: "sh": permission denied'; exit 126`
	m, srv := newManager(t, f, nil)
	c, _, err := dial(srv, mint(t, m, "").Value, "")
	if err != nil {
		t.Fatal(err)
	}
	cl := &client{c: c}
	cl.drain(t)
	if len(cl.ctrl) != 1 || cl.ctrl[0].Type != "error" || !strings.Contains(cl.ctrl[0].Message, "OCI runtime exec failed") {
		t.Errorf("control = %+v; want docker's error", cl.ctrl)
	}
}

func TestConsoleBrowserCloseEndsSession(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, nil)
	cl := open(t, srv, mint(t, m, "").Value)
	cl.c.Close(websocket.StatusGoingAway, "tab closed")
	waitFor(t, "the session to be reaped", func() bool { return slices.Contains(f.reaped(), "4242 HUP") })
	waitFor(t, "the slot to be released", func() bool { return m.Open() == 0 })
}

func TestConsoleUnansweredPings(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, func(c *Config) { c.Ping = 100 * time.Millisecond })
	cl := open(t, srv, mint(t, m, "").Value)
	defer cl.c.CloseNow()
	// A client that never reads never answers a ping, like a sleeping laptop.
	waitFor(t, "the session to be reaped", func() bool { return slices.Contains(f.reaped(), "4242 HUP") })
	waitFor(t, "the slot to be released", func() bool { return m.Open() == 0 })
}

func TestConsoleIdle(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, func(c *Config) { c.Idle = 300 * time.Millisecond })
	cl := open(t, srv, mint(t, m, "").Value)
	cl.drain(t)
	if len(cl.ctrl) != 1 || !strings.Contains(cl.ctrl[0].Message, "without input") {
		t.Errorf("control = %+v; want the idle message", cl.ctrl)
	}
	waitFor(t, "the session to be reaped", func() bool { return slices.Contains(f.reaped(), "4242 HUP") })
}

func TestConsoleLimits(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, func(c *Config) { c.Max = 1; c.Tickets = 3 })
	spare := mint(t, m, "")
	cl := open(t, srv, mint(t, m, "").Value)
	defer cl.c.CloseNow()

	if _, err := m.Mint(context.Background(), Request{Stack: "blog", Container: "komposer-blog-web-1", Cols: 80, Rows: 24}); !errors.Is(err, ErrBusy) {
		t.Errorf("mint while full: err = %v, want ErrBusy", err)
	}
	if _, resp, err := dial(srv, spare.Value, ""); err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("connect while full: %v; want 429", err)
	}

	// Unused tickets are capped: the oldest goes.
	cl.c.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "the slot to be released", func() bool { return m.Open() == 0 })
	first := mint(t, m, "")
	for range 3 {
		mint(t, m, "")
	}
	if _, resp, err := dial(srv, first.Value, ""); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("oldest ticket past the cap: %v; want 401", err)
	}
}

func TestConsoleMessageTooBig(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, func(c *Config) { c.Max = 2 })
	big := open(t, srv, mint(t, m, "").Value)
	other := open(t, srv, mint(t, m, "").Value)
	defer other.c.CloseNow()

	_ = big.c.Write(context.Background(), websocket.MessageBinary, bytes.Repeat([]byte("x"), readLimit+1))
	big.drain(t)
	if websocket.CloseStatus(big.err) != websocket.StatusMessageTooBig {
		t.Errorf("close = %v; want message too big", big.err)
	}
	waitFor(t, "the big session to be reaped", func() bool { return slices.Contains(f.reaped(), "4242 HUP") })

	// An oversized resize is ignored, and the other console carries on.
	other.control(t, message{Type: "resize", Cols: MaxCols + 1, Rows: 30})
	other.send(t, "size\n")
	other.expect(t, "24 80")
	other.send(t, "still here\n")
	other.expect(t, "got:still here")
}

func TestConsoleShutdown(t *testing.T) {
	f := newFake()
	m, srv := newManager(t, f, nil)
	cl := open(t, srv, mint(t, m, "").Value)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.CloseAll(ctx); err != nil {
		t.Fatal(err)
	}
	if r := f.reaped(); !slices.Contains(r, "4242 HUP") {
		t.Errorf("reaped %v; want the session ended before CloseAll returned", r)
	}
	cl.drain(t)
	if len(cl.ctrl) != 1 || !strings.Contains(cl.ctrl[0].Message, "shutting down") {
		t.Errorf("control = %+v", cl.ctrl)
	}
}

func TestConsoleLogsProgramNotArguments(t *testing.T) {
	var buf syncBuf
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	f := newFake()
	m, srv := newManager(t, f, nil)
	cl := open(t, srv, mint(t, m, `PGPASSWORD=hunter2 psql -U app "postgres://app:s3cret@db/app"`).Value)
	cl.send(t, "typed-secret\n")
	cl.expect(t, "got:typed-secret")
	cl.send(t, "exit 0\n")
	cl.drain(t)
	waitFor(t, "the close to be logged", func() bool { return strings.Contains(buf.String(), "console closed") })

	log := buf.String()
	if !strings.Contains(log, "program=psql") || !strings.Contains(log, "console opened") {
		t.Errorf("log lacks the open line with the program:\n%s", log)
	}
	for _, secret := range []string{"hunter2", "s3cret", "typed-secret", "-U"} {
		if strings.Contains(log, secret) {
			t.Errorf("log contains %q:\n%s", secret, log)
		}
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
