package firewall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
)

// Nft runs nftables commands.
type Nft interface {
	// Available reports why nft cannot be used here, or nil.
	Available(ctx context.Context) error
	// Check parses and validates a script without applying it (nft -c).
	Check(ctx context.Context, script string) error
	// Apply loads a script atomically (nft -f).
	Apply(ctx context.Context, script string) error
	// ListTable returns komposer's table as nft prints it, or "" if absent.
	ListTable(ctx context.Context) (string, error)
	// ListTables lists every table on the host, e.g. "inet komposer".
	ListTables(ctx context.Context) ([]string, error)
}

// ErrUnavailable means nftables cannot be used on this host.
var ErrUnavailable = errors.New("nftables is not available")

// Exec drives the nft binary. Command is the argv prefix, e.g. ["nft"] or
// ["sudo", "-n", "nft"].
type Exec struct {
	Command []string
}

func (e *Exec) run(ctx context.Context, stdin string, args ...string) (string, error) {
	cmdline := append(append([]string{}, e.Command[1:]...), args...)
	// exec, never a shell: the script goes in on stdin (spec R2).
	cmd := exec.CommandContext(ctx, e.Command[0], cmdline...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s %s: %s", e.Command[0], strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func (e *Exec) Available(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%w: nftables is Linux-only and this is %s", ErrUnavailable, runtime.GOOS)
	}
	if len(e.Command) == 0 {
		return fmt.Errorf("%w: no nft command configured", ErrUnavailable)
	}
	if _, err := exec.LookPath(e.Command[0]); err != nil {
		return fmt.Errorf("%w: %s not found; install the nftables package", ErrUnavailable, e.Command[0])
	}
	if _, err := e.run(ctx, "", "list", "tables"); err != nil {
		return fmt.Errorf("%w: %v (komposer needs CAP_NET_ADMIN: run it as root or set -nft \"sudo -n nft\")", ErrUnavailable, err)
	}
	return nil
}

func (e *Exec) Check(ctx context.Context, script string) error {
	_, err := e.run(ctx, script, "-c", "-f", "-")
	return err
}

func (e *Exec) Apply(ctx context.Context, script string) error {
	_, err := e.run(ctx, script, "-f", "-")
	return err
}

func (e *Exec) ListTable(ctx context.Context) (string, error) {
	tables, err := e.ListTables(ctx)
	if err != nil {
		return "", err
	}
	if slices.Contains(tables, "inet "+TableName) {
		return e.run(ctx, "", "list", "table", "inet", TableName)
	}
	return "", nil
}

func (e *Exec) ListTables(ctx context.Context) ([]string, error) {
	out, err := e.run(ctx, "", "list", "tables")
	if err != nil {
		return nil, err
	}
	var tables []string
	for line := range strings.SplitSeq(out, "\n") {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "table "); ok {
			tables = append(tables, t)
		}
	}
	return tables, nil
}
