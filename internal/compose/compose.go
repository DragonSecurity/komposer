// Package compose drives the docker compose CLI.
//
// komposer shells out to `docker compose` rather than embedding the compose
// Go SDK: the CLI is what users already run by hand, it is stable, and it
// keeps komposer's behaviour identical to theirs.
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Runner executes docker and docker compose commands. Use it by pointer.
type Runner struct {
	// Docker is the docker binary, "docker" by default.
	Docker string

	netMu sync.Mutex // serialises EnsureNetwork
}

// Target identifies one compose project on disk.
type Target struct {
	// Project is the compose project name (-p).
	Project string
	// Dir is the project directory: relative paths and .env resolve here.
	Dir string
	// Files are the compose files, in merge order.
	Files []string
}

func (r *Runner) docker() string {
	if r.Docker == "" {
		return "docker"
	}
	return r.Docker
}

func (t Target) args(sub ...string) []string {
	a := []string{"compose", "-p", t.Project}
	if t.Dir != "" {
		a = append(a, "--project-directory", t.Dir)
	}
	for _, f := range t.Files {
		a = append(a, "-f", f)
	}
	return append(a, sub...)
}

// CommandError carries the output of a failed command.
type CommandError struct {
	Args   []string
	Output string
	Err    error
}

func (e *CommandError) Error() string {
	out := strings.TrimSpace(e.Output)
	if out == "" {
		return fmt.Sprintf("docker %s: %v", strings.Join(e.Args, " "), e.Err)
	}
	return fmt.Sprintf("docker %s: %v: %s", strings.Join(e.Args, " "), e.Err, out)
}

func (e *CommandError) Unwrap() error { return e.Err }

// stream runs docker with args, copying combined output to w.
func (r *Runner) stream(ctx context.Context, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, r.docker(), args...)
	var tail bytes.Buffer
	mw := io.MultiWriter(w, &tail)
	cmd.Stdout = mw
	cmd.Stderr = mw
	if err := cmd.Run(); err != nil {
		return &CommandError{Args: args, Output: lastLines(tail.String(), 20), Err: err}
	}
	return nil
}

// output runs docker with args and returns stdout; stderr goes into the error.
func (r *Runner) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.docker(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, &CommandError{Args: args, Output: stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Version returns the docker compose version string.
func (r *Runner) Version(ctx context.Context) (string, error) {
	out, err := r.output(ctx, "compose", "version", "--short")
	return strings.TrimSpace(string(out)), err
}

// EnsureNetwork creates the named bridge network if it does not exist.
//
// Two stacks starting at once used to race here: both found the network
// missing, both created it, and the second `up` failed with "already
// exists". Calls are serialised within komposer, and a create that fails
// because something else made the network meanwhile counts as success.
func (r *Runner) EnsureNetwork(ctx context.Context, name string) error {
	r.netMu.Lock()
	defer r.netMu.Unlock()
	if _, err := r.output(ctx, "network", "inspect", name); err == nil {
		return nil
	}
	_, err := r.output(ctx, "network", "create", "--label", "dev.komposer.managed=true", name)
	if err == nil {
		return nil
	}
	if _, ierr := r.output(ctx, "network", "inspect", name); ierr == nil {
		return nil
	}
	return err
}

// Config validates and normalizes the project, returning the JSON model and
// any warnings compose printed. Compose only warns about some real problems,
// such as an unset variable silently becoming an empty string.
func (r *Runner) Config(ctx context.Context, t Target) ([]byte, []string, error) {
	args := t.args("config", "--format", "json")
	cmd := exec.CommandContext(ctx, r.docker(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, nil, &CommandError{Args: args, Output: stderr.String(), Err: err}
	}
	return stdout.Bytes(), parseWarnings(stderr.String()), nil
}

var logfmtMsg = regexp.MustCompile(`level=warn(?:ing)?\s+msg=("(?:[^"\\]|\\.)*")`)

// parseWarnings extracts messages from compose's stderr, which uses logrus
// logfmt lines (time="..." level=warning msg="...").
func parseWarnings(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := logfmtMsg.FindStringSubmatch(line); m != nil {
			if msg, err := strconv.Unquote(m[1]); err == nil {
				out = append(out, msg)
				continue
			}
		}
		out = append(out, line)
	}
	return out
}

// Up creates and starts the project in the background.
func (r *Runner) Up(ctx context.Context, t Target, w io.Writer) error {
	return r.stream(ctx, w, t.args("up", "--detach", "--remove-orphans")...)
}

// Down stops and removes the project's containers and its own networks.
// Volumes are kept.
func (r *Runner) Down(ctx context.Context, t Target, w io.Writer) error {
	return r.stream(ctx, w, t.args("down", "--remove-orphans")...)
}

// Pull pulls the project's images.
func (r *Runner) Pull(ctx context.Context, t Target, w io.Writer) error {
	return r.stream(ctx, w, t.args("pull")...)
}

// Restart restarts the project's containers.
func (r *Runner) Restart(ctx context.Context, t Target, w io.Writer) error {
	return r.stream(ctx, w, t.args("restart")...)
}

// Container is one row of `docker compose ps`.
type Container struct {
	Name       string      `json:"name"`
	Service    string      `json:"service"`
	Image      string      `json:"image"`
	State      string      `json:"state"`
	Status     string      `json:"status"`
	Health     string      `json:"health"`
	Publishers []Publisher `json:"publishers"`
}

// Publisher is a published port.
type Publisher struct {
	URL           string `json:"url"`
	TargetPort    int    `json:"targetPort"`
	PublishedPort int    `json:"publishedPort"`
	Protocol      string `json:"protocol"`
}

type rawContainer struct {
	Name       string
	Service    string
	Image      string
	State      string
	Status     string
	Health     string
	Publishers []struct {
		URL           string
		TargetPort    int
		PublishedPort int
		Protocol      string
	}
}

// Ps lists the project's containers, including stopped ones. It looks the
// project up by name only, so it works even if the compose file is broken.
func (r *Runner) Ps(ctx context.Context, project string) ([]Container, error) {
	out, err := r.output(ctx, "compose", "-p", project, "ps", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	raws, err := decodeJSONRows[rawContainer](out)
	if err != nil {
		return nil, fmt.Errorf("decode compose ps: %w", err)
	}
	cs := make([]Container, 0, len(raws))
	for _, rc := range raws {
		c := Container{Name: rc.Name, Service: rc.Service, Image: rc.Image, State: rc.State, Status: rc.Status, Health: rc.Health, Publishers: []Publisher{}}
		// Docker reports a port once per address family (0.0.0.0 and ::);
		// show each mapping once.
		seen := map[Publisher]bool{}
		for _, p := range rc.Publishers {
			key := Publisher{TargetPort: p.TargetPort, PublishedPort: p.PublishedPort, Protocol: p.Protocol}
			if p.PublishedPort == 0 || seen[key] {
				continue
			}
			seen[key] = true
			c.Publishers = append(c.Publishers, Publisher{URL: p.URL, TargetPort: p.TargetPort, PublishedPort: p.PublishedPort, Protocol: p.Protocol})
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// ProjectStatus is one row of `docker compose ls`.
type ProjectStatus struct {
	Name   string
	Status string
}

// Ls lists every compose project docker knows about, running or not.
func (r *Runner) Ls(ctx context.Context) ([]ProjectStatus, error) {
	out, err := r.output(ctx, "compose", "ls", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	return decodeJSONRows[ProjectStatus](out)
}

// Logs returns the last tail lines of the project's logs, optionally for one
// service.
func (r *Runner) Logs(ctx context.Context, project string, tail int, service string) (string, error) {
	args := []string{"compose", "-p", project, "logs", "--no-color", "--timestamps", "--tail", fmt.Sprint(tail)}
	if service != "" {
		args = append(args, "--", service)
	}
	cmd := exec.CommandContext(ctx, r.docker(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", &CommandError{Args: args, Output: string(out), Err: err}
	}
	return string(out), nil
}

// decodeJSONRows accepts either a JSON array or newline-delimited JSON
// objects: docker compose has emitted both over its lifetime.
func decodeJSONRows[T any](data []byte) ([]T, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, nil
	}
	if data[0] == '[' {
		var rows []T
		err := json.Unmarshal(data, &rows)
		return rows, err
	}
	var rows []T
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var row T
		if err := dec.Decode(&row); err != nil {
			if errors.Is(err, io.EOF) {
				return rows, nil
			}
			return nil, err
		}
		rows = append(rows, row)
	}
}
