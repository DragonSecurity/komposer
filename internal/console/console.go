// Package console runs interactive terminals in a stack's containers, relayed
// to the browser over a WebSocket.
//
// The browser first mints a ticket with the API token, then connects with the
// ticket: browsers cannot put the token on a WebSocket. The ticket fixes the
// container and command; komposer runs `docker exec -it` under a
// pseudo-terminal and, when the console closes, ends every process the console
// started, since Docker leaves them running otherwise.
package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/DragonSecurity/komposer/internal/compose"
)

// Docker is the part of compose.Runner a console uses.
type Docker interface {
	Shell(ctx context.Context, container string) (string, error)
	ConsoleCmd(container string, env []string, argv ...string) *exec.Cmd
	Reap(ctx context.Context, container string, sid int, sig string) (int, error)
}

// Config sets up a Manager. Zero durations and counts take the defaults.
type Config struct {
	Docker Docker
	// Containers lists a stack's containers; stacks.Service.Containers.
	Containers func(ctx context.Context, stack string) ([]compose.Container, error)

	Max       int           // consoles open at once (5)
	Tickets   int           // unused tickets held (32)
	TicketTTL time.Duration // how long a ticket is good for (30s)
	Idle      time.Duration // closes a console without input (30m)
	Ping      time.Duration // ping interval, and how long a pong may take (30s)
	Grace     time.Duration // between SIGHUP and SIGKILL when closing (2s)
}

// Limits on what the browser may send.
const (
	MaxCommand = 4096
	MaxCols    = 1000
	MaxRows    = 500
	readLimit  = 64 << 10
)

var (
	ErrNotFound   = errors.New("that container is not part of this stack")
	ErrNotRunning = errors.New("that container is not running")
	ErrBusy       = errors.New("too many consoles are open; close one first")
	ErrInvalid    = errors.New("invalid console request")
	// ErrNoShell is returned for a container without sh when no command was
	// given.
	ErrNoShell = errors.New("this container has no shell (sh). Enter a command to run instead, such as /app migrate. " +
		"Without a shell, komposer can't stop the command if you close the console, so it runs until it ends")
)

// Manager mints tickets and runs consoles.
type Manager struct {
	cfg  Config
	base context.Context
	stop context.CancelFunc

	mu      sync.Mutex
	tickets map[string]*ticket
	open    map[string]*session
	closing bool
	wg      sync.WaitGroup
}

// New returns a Manager.
func New(cfg Config) *Manager {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	if cfg.Max <= 0 {
		cfg.Max = 5
	}
	if cfg.Tickets <= 0 {
		cfg.Tickets = 32
	}
	def(&cfg.TicketTTL, 30*time.Second)
	def(&cfg.Idle, 30*time.Minute)
	def(&cfg.Ping, 30*time.Second)
	def(&cfg.Grace, 2*time.Second)
	base, stop := context.WithCancel(context.Background())
	return &Manager{cfg: cfg, base: base, stop: stop, tickets: map[string]*ticket{}, open: map[string]*session{}}
}

// Request asks for a console.
type Request struct {
	Stack     string
	Container string
	Command   string // empty for the container's shell
	Cols      int
	Rows      int
	Client    string // who asked, for the log
}

// Ticket lets one WebSocket connection open the console it was minted for.
type Ticket struct {
	Value   string
	Expires time.Time
	// Shell is "bash" or "sh", or empty when the container has no sh.
	Shell string
	// Cleanup is false when komposer cannot end the command when the console
	// closes, because the container has no sh.
	Cleanup bool
}

type ticket struct {
	Ticket
	req     Request
	argv    []string
	created time.Time
}

// Mint checks a request and returns a ticket for it.
func (m *Manager) Mint(ctx context.Context, req Request) (Ticket, error) {
	if req.Cols < 1 || req.Cols > MaxCols || req.Rows < 1 || req.Rows > MaxRows {
		return Ticket{}, fmt.Errorf("%w: the size must be 1-%d columns and 1-%d rows", ErrInvalid, MaxCols, MaxRows)
	}
	if len(req.Command) > MaxCommand {
		return Ticket{}, fmt.Errorf("%w: the command is longer than %d bytes", ErrInvalid, MaxCommand)
	}
	if strings.ContainsRune(req.Command, 0) {
		return Ticket{}, fmt.Errorf("%w: the command contains a NUL byte", ErrInvalid)
	}
	req.Command = strings.TrimSpace(req.Command)
	if m.busy() {
		return Ticket{}, ErrBusy
	}

	cs, err := m.cfg.Containers(ctx, req.Stack)
	if err != nil {
		return Ticket{}, err
	}
	var found *compose.Container
	for i := range cs {
		if cs[i].Name == req.Container {
			found = &cs[i]
			break
		}
	}
	if found == nil {
		return Ticket{}, ErrNotFound
	}
	if found.State != "running" {
		return Ticket{}, ErrNotRunning
	}

	t := ticket{req: req}
	shell, err := m.cfg.Docker.Shell(ctx, req.Container)
	switch {
	case err == nil:
		inner := []string{shell}
		if req.Command != "" {
			inner = []string{"sh", "-c", req.Command}
		}
		t.argv = append([]string{"sh", "-c", wrapper, "sh"}, inner...)
		t.Shell, t.Cleanup = shell, true
	case errors.Is(err, compose.ErrNoShell):
		if req.Command == "" {
			return Ticket{}, ErrNoShell
		}
		argv, err := Split(req.Command)
		if err != nil {
			return Ticket{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		t.argv = argv
	default:
		return Ticket{}, err
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Ticket{}, err
	}
	now := time.Now()
	t.Value = hex.EncodeToString(raw)
	t.created = now
	t.Expires = now.Add(m.cfg.TicketTTL)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	for len(m.tickets) >= m.cfg.Tickets {
		var oldest *ticket
		for _, o := range m.tickets {
			if oldest == nil || o.created.Before(oldest.created) {
				oldest = o
			}
		}
		delete(m.tickets, oldest.Value)
	}
	m.tickets[t.Value] = &t
	return t.Ticket, nil
}

func (m *Manager) busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.open) >= m.cfg.Max
}

func (m *Manager) pruneLocked(now time.Time) {
	for k, t := range m.tickets {
		if !now.Before(t.Expires) {
			delete(m.tickets, k)
		}
	}
}

// take removes and returns a ticket that is still good.
func (m *Manager) take(value string) (*ticket, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tickets[value]
	if !ok {
		return nil, false
	}
	delete(m.tickets, value)
	if !time.Now().Before(t.Expires) {
		return nil, false
	}
	return t, true
}

// errClosing and errFull are why a connection with a good ticket is refused.
var (
	errClosing = errors.New("komposer is shutting down")
	errFull    = ErrBusy
)

// reserve claims a slot for a console about to open.
func (m *Manager) reserve(s *session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return errClosing
	}
	if len(m.open) >= m.cfg.Max {
		return errFull
	}
	m.open[s.id] = s
	m.wg.Add(1)
	return nil
}

func (m *Manager) release(s *session) {
	m.mu.Lock()
	delete(m.open, s.id)
	m.mu.Unlock()
	m.wg.Done()
}

// Open reports how many consoles are open.
func (m *Manager) Open() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.open)
}

// CloseAll closes every console, ending what each started, and refuses new
// ones. It returns when all have finished or ctx ends.
func (m *Manager) CloseAll(ctx context.Context) error {
	m.mu.Lock()
	m.closing = true
	m.tickets = map[string]*ticket{}
	m.mu.Unlock()
	m.stop()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
