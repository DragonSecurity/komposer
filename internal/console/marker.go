package console

import (
	"bytes"
	"strconv"
)

// wrapper starts every console in a container that has sh. It prints its own
// process ID inside an OSC escape, then becomes the command. `docker exec -t`
// makes that process a session leader, so the ID is also the session ID of
// everything started in the console, which is what Reap needs to end it.
const wrapper = `printf '\033]5379;%s\007' "$$"; exec "$@"`

var markerStart = []byte("\x1b]5379;")

// maxHeld bounds the output held back while waiting for the marker.
const maxHeld = 4096

// markerScanner removes the wrapper's marker from the start of a console's
// output and records the session ID in it. Output before the marker is held
// back, so the marker can be found even when it is split across reads.
type markerScanner struct {
	held []byte
	done bool
	sid  int
}

// feed takes the next output and returns what should reach the terminal.
func (m *markerScanner) feed(p []byte) []byte {
	if m.done {
		return p
	}
	m.held = append(m.held, p...)
	if i := bytes.Index(m.held, markerStart); i >= 0 {
		rest := m.held[i+len(markerStart):]
		if j := bytes.IndexByte(rest, '\a'); j >= 0 {
			if j <= 10 {
				if n, err := strconv.Atoi(string(rest[:j])); err == nil && n > 1 {
					m.sid = n
				}
			}
			out := append(m.held[:i:i], rest[j+1:]...)
			m.held, m.done = nil, true
			return out
		}
	}
	if len(m.held) > maxHeld {
		// No marker: whatever this is, the terminal should show it.
		out := m.held
		m.held, m.done = nil, true
		return out
	}
	return nil
}

// pending returns output still held back because no marker arrived: when the
// command never started, it is docker's explanation.
func (m *markerScanner) pending() []byte {
	out := m.held
	m.held = nil
	return out
}
