package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	resticImage     = "restic/restic:0.20.0"
	resticContainer = "komposer-restic"
	// restic retries for 15 minutes, even on a wrong key. Fine at night, but
	// not while somebody waits for a connection test.
	connectTimeout = 25 * time.Second
)

// Exit codes restic documents.
const (
	exitNoRepository  = 10
	exitWrongPassword = 12
)

type resticError struct {
	code int
	out  string
	err  error
}

func (e *resticError) Error() string {
	if e.out == "" {
		return e.err.Error()
	}
	return e.out
}
func (e *resticError) Unwrap() error { return e.err }

// repository runs restic against the configured repository.
type repository interface {
	Run(ctx context.Context, st Settings, args ...string) (string, error)
	// Prepare fetches restic, if needed.
	Prepare(ctx context.Context) error
}

// dockerRestic runs restic in a container: docker is all the host needs, and
// the version is pinned.
type dockerRestic struct{ docker, dir string }

func (d dockerRestic) Prepare(ctx context.Context) error {
	if exec.CommandContext(ctx, d.docker, "image", "inspect", resticImage).Run() == nil {
		return nil
	}
	if out, err := exec.CommandContext(ctx, d.docker, "pull", "-q", resticImage).CombinedOutput(); err != nil {
		return fmt.Errorf("pull %s: %s", resticImage, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d dockerRestic) remove() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, d.docker, "rm", "-f", resticContainer).Run()
}

func (d dockerRestic) Run(ctx context.Context, st Settings, args ...string) (string, error) {
	d.remove() // left behind by a crash
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return "", err
	}
	// A fixed hostname, so restic sees every run as the same machine. Secrets
	// go by name, so they never show in the host's process list.
	cmd := exec.CommandContext(ctx, d.docker, append([]string{"run", "--rm", "--name", resticContainer, "--hostname", "komposer",
		"--mount", "type=bind,src=" + d.dir + ",dst=/backups,readonly",
		"--mount", "type=volume,src=komposer-restic-cache,dst=/root/.cache/restic",
		"-e", "RESTIC_REPOSITORY", "-e", "RESTIC_PASSWORD", "-e", "AWS_ACCESS_KEY_ID", "-e", "AWS_SECRET_ACCESS_KEY", "-e", "AWS_DEFAULT_REGION",
		resticImage}, args...)...)
	cmd.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+st.Repository, "RESTIC_PASSWORD="+st.Password,
		"AWS_ACCESS_KEY_ID="+st.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+st.SecretAccessKey, "AWS_DEFAULT_REGION="+st.Region)
	// Let restic remove its lock before it goes.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	b, err := cmd.CombinedOutput()
	out := tidy(string(b))
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		d.remove()
		return out, &resticError{code: -1, out: out, err: ctx.Err()}
	}
	re := &resticError{code: -1, out: out, err: err}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		re.code = ee.ExitCode()
	}
	return out, re
}

var retryRe = regexp.MustCompile(`^.* returned error, retrying after [^:]+: (?:Stat: )?`)

// tidy keeps the last few distinct lines of restic's output.
func tidy(s string) string {
	var lines []string
	for l := range strings.SplitSeq(s, "\n") {
		l = strings.TrimSpace(retryRe.ReplaceAllString(l, ""))
		if l != "" && (len(lines) == 0 || lines[len(lines)-1] != l) {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines[max(0, len(lines)-8):], "\n")
}

// Connection is the result of testing the repository.
type Connection struct {
	Status string `json:"status" enum:"ready,missing" doc:"missing: the bucket answers, but there is no repository in it yet"`
}

// Connect tests the saved settings. With create it also creates the
// repository. Nothing else ever does, so a typo in its path is noticed rather
// than quietly starting a second, empty history.
func (s *Service) Connect(ctx context.Context, create bool) (Connection, error) {
	st, err := s.loadSettings()
	if err != nil {
		return Connection{}, err
	}
	if err := st.connectable(); err != nil {
		return Connection{}, err
	}
	if !s.busy.TryLock() {
		return Connection{}, ErrBusy
	}
	defer s.busy.Unlock()
	if err := s.repo.Prepare(ctx); err != nil {
		return Connection{}, invalid("%v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	_, err = s.repo.Run(ctx, st, "cat", "config")
	var re *resticError
	if errors.As(err, &re) {
		switch {
		case re.code == exitNoRepository && !create:
			return Connection{Status: "missing"}, nil
		case re.code == exitNoRepository:
			_, err = s.repo.Run(ctx, st, "init")
		case re.code == exitWrongPassword:
			return Connection{}, invalid("a repository is there, but this encryption password does not open it")
		}
	}
	if err != nil {
		return Connection{}, invalid("could not reach the repository: %v", err)
	}
	return Connection{Status: "ready"}, nil
}
