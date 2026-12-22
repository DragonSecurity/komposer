package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// ErrNoShell means a container has no sh, so it can only run a command
// directly.
var ErrNoShell = errors.New("this container has no shell (sh)")

// Shell reports which interactive shell a running container has: "bash" if
// it has bash, else "sh". It returns ErrNoShell when the container has no sh.
func (r *Runner) Shell(ctx context.Context, container string) (string, error) {
	args := []string{"exec", container, "sh", "-c", "if command -v bash >/dev/null 2>&1; then echo bash; else echo sh; fi"}
	cmd := exec.CommandContext(ctx, r.docker(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// Without a terminal, docker prints the OCI error on stdout. The
		// script itself always exits 0, so 126 or 127 means sh itself could
		// not be run.
		all := stdout.String() + stderr.String()
		if ee, ok := errors.AsType[*exec.ExitError](err); (ok && (ee.ExitCode() == 126 || ee.ExitCode() == 127)) || missingShell(all) {
			return "", ErrNoShell
		}
		return "", &CommandError{Args: args, Output: all, Err: err}
	}
	switch s := strings.TrimSpace(stdout.String()); s {
	case "bash", "sh":
		return s, nil
	default:
		return "", fmt.Errorf("unexpected answer from the container's shell: %q", s)
	}
}

// missingShell recognises docker's error for exec'ing sh where there is none:
// exec: "sh": executable file not found in $PATH.
func missingShell(out string) bool {
	return strings.Contains(out, `"sh"`) &&
		(strings.Contains(out, "not found") || strings.Contains(out, "no such file or directory"))
}

// ConsoleCmd builds `docker exec -it` for an interactive console. argv runs in
// the container as given: it never passes through a shell on the host. Each
// entry of env is KEY=value.
func (r *Runner) ConsoleCmd(container string, env []string, argv ...string) *exec.Cmd {
	args := []string{"exec", "-i", "-t"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, container)
	args = append(args, argv...)
	return exec.Command(r.docker(), args...)
}

// reapScript signals every process in one session, using only sh built-ins so
// it runs in any container that has sh. Field 6 of /proc/<pid>/stat is the
// session ID; the command name before it is in parentheses and may contain
// spaces, so the fields are counted from after its closing ") ".
const reapScript = `sid=$1 sig=$2 n=0
for d in /proc/[0-9]*; do
  IFS= read -r st 2>/dev/null <"$d/stat" || continue
  set -- ${st##*) }
  if [ "$4" = "$sid" ] && kill -"$sig" "${d#/proc/}" 2>/dev/null; then n=$((n+1)); fi
done
echo "$n"`

// Reap sends sig (HUP or KILL) to every process in session sid inside the
// container, and reports how many it signalled. Docker does not stop an exec
// when its client goes away, so this is how a console ends what it started.
func (r *Runner) Reap(ctx context.Context, container string, sid int, sig string) (int, error) {
	if sig != "HUP" && sig != "KILL" {
		return 0, fmt.Errorf("reap: unsupported signal %q", sig)
	}
	if sid <= 1 {
		return 0, fmt.Errorf("reap: refusing session %d", sid)
	}
	out, err := r.output(ctx, "exec", container, "sh", "-c", reapScript, "sh", strconv.Itoa(sid), sig)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("reap: unexpected output %q", out)
	}
	return n, nil
}
