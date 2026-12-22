package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
)

// Subprotocol is the WebSocket subprotocol a console speaks. The browser
// offers it together with "ticket.<hex>", which is how the ticket travels: a
// header, so it stays out of URLs and access logs.
const Subprotocol = "komposer-console"

const ticketPrefix = "ticket."

// writeTimeout bounds one write to the browser.
const writeTimeout = 30 * time.Second

type session struct {
	id     string
	t      *ticket
	client string
	m      *Manager
	conn   *websocket.Conn
	log    *slog.Logger

	releaseOnce sync.Once
}

// release frees the console's slot. run calls it as soon as the processes are
// ended, before the close handshake, which waits on the browser: CloseAll
// needs the processes gone, not the connection.
func (s *session) release() { s.releaseOnce.Do(func() { s.m.release(s) }) }

// ServeWS serves one console connection. It is the only /api route that does
// not take the bearer token, so before upgrading it checks the Origin, then
// the ticket, then the number of open consoles.
func (m *Manager) ServeWS(w http.ResponseWriter, r *http.Request, client string) {
	if !sameOrigin(r) {
		http.Error(w, "console connections from another site are refused", http.StatusForbidden)
		return
	}
	value := ticketFrom(r)
	t, ok := m.take(value)
	if value == "" || !ok {
		http.Error(w, "a console needs a ticket from POST /api/stacks/{name}/console; this one is missing, used or expired", http.StatusUnauthorized)
		return
	}
	s := &session{id: newID(), t: t, client: client, m: m}
	s.log = slog.With("session", s.id, "stack", t.req.Stack, "container", t.req.Container)
	if err := m.reserve(s); err != nil {
		code := http.StatusTooManyRequests
		if errors.Is(err, errClosing) {
			code = http.StatusServiceUnavailable
		}
		http.Error(w, err.Error(), code)
		return
	}
	defer s.release()

	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}})
	if err != nil {
		return // Accept has answered
	}
	if c.Subprotocol() != Subprotocol {
		_ = c.Close(websocket.StatusPolicyViolation, "the "+Subprotocol+" subprotocol is required")
		return
	}
	c.SetReadLimit(readLimit)
	s.conn = c
	s.run()
}

// sameOrigin refuses a browser connecting from another site. Browsers always
// send Origin on a WebSocket; a client that sends none is not a browser, has
// no ambient credentials to abuse, and still needs a ticket.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func ticketFrom(r *http.Request) string {
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(h, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), ticketPrefix); ok {
				return v
			}
		}
	}
	return ""
}

// message is a control message, sent as JSON in a text frame.
type message struct {
	Type    string `json:"type"`
	Cols    int    `json:"cols,omitempty"`
	Rows    int    `json:"rows,omitempty"`
	Code    *int   `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

func (s *session) run() {
	m, t := s.m, s.t
	start := time.Now()
	prog := t.Shell
	if t.req.Command != "" {
		prog = program(t.req.Command)
	}

	cmd := m.cfg.Docker.ConsoleCmd(t.req.Container, []string{"TERM=xterm-256color"}, t.argv...)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(t.req.Cols), Rows: uint16(t.req.Rows)})
	if err != nil {
		s.log.Warn("console failed to start", "err", err)
		s.send(message{Type: "error", Message: fmt.Sprintf("could not start docker exec: %v", err)})
		_ = s.conn.Close(websocket.StatusInternalError, "")
		return
	}
	s.log.Info("console opened", "program", prog, "client", s.client, "ticket_from", t.req.Client, "cleanup", t.Cleanup)

	exited := make(chan struct{})
	var code int
	go func() {
		code = exitCode(cmd.Wait())
		close(exited)
	}()

	// Output, pty to browser. In a container with sh, the wrapper's marker
	// comes first and carries the session ID.
	var scan *markerScanner
	if t.Cleanup {
		scan = &markerScanner{}
	}
	var sid atomic.Int64
	outDone := make(chan struct{})
	outErr := make(chan error, 1)
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				p := buf[:n]
				if scan != nil {
					p = scan.feed(p)
					if scan.sid > 0 {
						sid.Store(int64(scan.sid))
					}
				}
				if len(p) > 0 {
					ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
					werr := s.conn.Write(ctx, websocket.MessageBinary, p)
					cancel()
					if werr != nil {
						outErr <- werr
						return
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	// docker exec starts watching for size changes only after its first
	// resize call, so a resize just after it starts is lost (tested: one in
	// the first ~100ms). Signalling the CLI again a while after each resize
	// makes it read the size afresh; a repeat is harmless.
	winch := func() { _ = cmd.Process.Signal(syscall.SIGWINCH) }
	rewinch := []*time.Timer{time.AfterFunc(time.Hour, winch), time.AfterFunc(time.Hour, winch)}
	for _, r := range rewinch {
		r.Stop()
		defer r.Stop()
	}

	// Input, browser to pty. Reads use their own context: cancelling a read
	// closes the connection, and the final message still has to go out.
	idle := time.NewTimer(m.cfg.Idle)
	defer idle.Stop()
	inErr := make(chan error, 1)
	go func() {
		for {
			typ, data, rerr := s.conn.Read(context.Background())
			if rerr != nil {
				inErr <- rerr
				return
			}
			switch typ {
			case websocket.MessageBinary:
				idle.Reset(m.cfg.Idle)
				if _, werr := ptmx.Write(data); werr != nil {
					inErr <- werr
					return
				}
			case websocket.MessageText:
				var c message
				if json.Unmarshal(data, &c) == nil && c.Type == "resize" &&
					c.Cols >= 1 && c.Cols <= MaxCols && c.Rows >= 1 && c.Rows <= MaxRows {
					_ = pty.Setsize(ptmx, &pty.Winsize{Cols: uint16(c.Cols), Rows: uint16(c.Rows)})
					rewinch[0].Reset(time.Second)
					rewinch[1].Reset(5 * time.Second)
				}
			}
		}
	}()

	// A browser that vanished without closing (a sleeping laptop) stops
	// answering pings.
	stopPing := make(chan struct{})
	pingErr := make(chan error, 1)
	go func() {
		tk := time.NewTicker(m.cfg.Ping)
		defer tk.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-tk.C:
				ctx, cancel := context.WithTimeout(context.Background(), m.cfg.Ping)
				perr := s.conn.Ping(ctx)
				cancel()
				if perr != nil {
					pingErr <- perr
					return
				}
			}
		}
	}()

	var reason string
	select {
	case <-exited:
		reason = "exited"
	case err := <-inErr:
		reason = readReason(err)
	case <-outErr:
		reason = "connection lost"
	case <-pingErr:
		reason = "connection lost"
	case <-idle.C:
		reason = "idle"
	case <-m.base.Done():
		reason = "shutdown"
	}
	close(stopPing)
	for _, r := range rewinch {
		r.Stop()
	}

	// End everything the console started, whatever ended it. Docker would
	// leave it running.
	stopped, reapErr := s.reap(int(sid.Load()))
	select {
	case <-exited:
	case <-time.After(m.cfg.Grace + time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
	// Let the last output drain, then stop reading.
	select {
	case <-outDone:
	case <-time.After(500 * time.Millisecond):
	}
	_ = ptmx.Close()
	<-outDone

	attrs := []any{"reason", reason, "duration", time.Since(start).Round(time.Second).String(), "stopped", stopped}
	if reason == "exited" {
		attrs = append(attrs, "exit", code)
	}
	switch {
	case reapErr != nil:
		s.log.Warn("console closed; could not end the processes it started", append(attrs, "err", reapErr)...)
	case !t.Cleanup && reason != "exited":
		s.log.Info("console closed; its command keeps running, since the container has no sh to stop it", attrs...)
	default:
		s.log.Info("console closed", attrs...)
	}

	// Tell the browser why, then free the slot before the close handshake,
	// which waits on the browser: on shutdown, komposer exits once every slot
	// is free, and the message must be out by then.
	var final *message
	status, why := websocket.StatusNormalClosure, ""
	switch reason {
	case "exited":
		final = &message{Type: "exit", Code: &code}
		if scan != nil && scan.sid == 0 {
			// The command never started: what was printed is docker's reason.
			msg := strings.TrimSpace(string(scan.pending()))
			if msg == "" {
				msg = fmt.Sprintf("docker exec ended with code %d before the console started", code)
			}
			final = &message{Type: "error", Message: msg}
		}
	case "idle":
		final, why = &message{Type: "error", Message: fmt.Sprintf("Closed after %s without input.", m.cfg.Idle)}, "idle"
	case "shutdown":
		final, status = &message{Type: "error", Message: "komposer is shutting down."}, websocket.StatusGoingAway
	}
	if final != nil {
		s.send(*final)
	}
	s.release()
	if final != nil {
		_ = s.conn.Close(status, why)
	} else {
		_ = s.conn.CloseNow()
	}
}

// reap ends the console's session: SIGHUP to every process in it, then
// SIGKILL to any still there after the grace period. It returns how many
// processes it signalled.
func (s *session) reap(sid int) (int, error) {
	if sid <= 1 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	d, c := s.m.cfg.Docker, s.t.req.Container
	n, err := d.Reap(ctx, c, sid, "HUP")
	if err != nil {
		if gone(err) {
			return 0, nil
		}
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	time.Sleep(s.m.cfg.Grace)
	if _, err := d.Reap(ctx, c, sid, "KILL"); err != nil && !gone(err) {
		return n, err
	}
	return n, nil
}

// gone reports a container that stopped or was removed: its processes went
// with it.
func gone(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "is not running") || strings.Contains(msg, "No such container")
}

func (s *session) send(v message) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.conn.Write(ctx, websocket.MessageText, b)
}

func readReason(err error) string {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return "closed by the browser"
	}
	if strings.Contains(err.Error(), "read limited") {
		return "message too large"
	}
	return "connection lost"
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	return -1
}
