package backup

import (
	"context"
	"encoding/json"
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

func removeContainer(docker, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, docker, "rm", "-f", name).Run()
}

// resticCmd runs restic in a container named name. Secrets go by name, so
// they never show in the host's process list. A fixed hostname makes restic
// see every run as the same machine.
func resticCmd(ctx context.Context, docker, name string, mounts []string, st Settings, args ...string) *exec.Cmd {
	a := []string{"run", "--rm", "--name", name, "--hostname", "komposer"}
	for _, m := range mounts {
		a = append(a, "--mount", m)
	}
	a = append(a, "-e", "RESTIC_REPOSITORY", "-e", "RESTIC_PASSWORD", "-e", "AWS_ACCESS_KEY_ID", "-e", "AWS_SECRET_ACCESS_KEY", "-e", "AWS_DEFAULT_REGION", resticImage)
	cmd := exec.CommandContext(ctx, docker, append(a, args...)...)
	cmd.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+st.Repository, "RESTIC_PASSWORD="+st.Password,
		"AWS_ACCESS_KEY_ID="+st.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+st.SecretAccessKey, "AWS_DEFAULT_REGION="+st.Region)
	// Let restic remove its lock before it goes.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func resticErr(ctx context.Context, out string, err error) error {
	re := &resticError{code: -1, out: out, err: err}
	if ctx.Err() != nil {
		re.err = ctx.Err()
		return re
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		re.code = ee.ExitCode()
	}
	return re
}

func (d dockerRestic) Run(ctx context.Context, st Settings, args ...string) (string, error) {
	removeContainer(d.docker, resticContainer) // left behind by a crash
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return "", err
	}
	cmd := resticCmd(ctx, d.docker, resticContainer, []string{
		"type=bind,src=" + d.dir + ",dst=/backups,readonly",
		"type=volume,src=komposer-restic-cache,dst=/root/.cache/restic",
	}, st, args...)
	b, err := cmd.CombinedOutput()
	out := tidy(string(b))
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		removeContainer(d.docker, resticContainer)
	}
	return out, resticErr(ctx, out, err)
}

// Snapshot is one backup in the repository.
type Snapshot struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
}

// Fetcher reads backups from the repository without touching the backup
// folder. Its container has its own name and cache, so a backup running at
// the same time is not disturbed.
type Fetcher struct {
	Docker   string
	Settings Settings
}

const fetchContainer = "komposer-restic-fetch"

func (f Fetcher) run(ctx context.Context, mounts []string, args ...string) ([]byte, error) {
	removeContainer(f.Docker, fetchContainer)
	if exec.CommandContext(ctx, f.Docker, "image", "inspect", resticImage).Run() != nil {
		if out, err := exec.CommandContext(ctx, f.Docker, "pull", "-q", resticImage).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("pull %s: %s", resticImage, strings.TrimSpace(string(out)))
		}
	}
	mounts = append(mounts, "type=volume,src=komposer-restic-fetch-cache,dst=/root/.cache/restic")
	cmd := resticCmd(ctx, f.Docker, fetchContainer, mounts, f.Settings, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			removeContainer(f.Docker, fetchContainer)
		}
		re := resticErr(ctx, tidy(stderr.String()), err).(*resticError)
		switch re.code {
		case exitNoRepository:
			return nil, errors.New("there is no repository at that address")
		case exitWrongPassword:
			return nil, errors.New("this encryption password does not open the repository")
		}
		// With --json, restic reports errors as JSON too.
		var j struct{ Message string }
		if json.Unmarshal([]byte(re.out), &j) == nil && j.Message != "" {
			re.out = j.Message
		}
		return nil, re
	}
	return []byte(stdout.String()), nil
}

// Snapshot finds a backup by ID, or the newest one for "latest".
func (f Fetcher) Snapshot(ctx context.Context, id string) (Snapshot, error) {
	out, err := f.run(ctx, nil, "snapshots", "--json", "--tag", "komposer")
	if err != nil {
		return Snapshot{}, err
	}
	var all []Snapshot
	if err := json.Unmarshal(out, &all); err != nil {
		return Snapshot{}, fmt.Errorf("read the list of backups: %w", err)
	}
	return pickSnapshot(all, id)
}

func pickSnapshot(all []Snapshot, id string) (Snapshot, error) {
	if len(all) == 0 {
		return Snapshot{}, errors.New("the repository has no komposer backups")
	}
	if id == "" || id == "latest" {
		best := all[0]
		for _, s := range all[1:] {
			if s.Time.After(best.Time) {
				best = s
			}
		}
		return best, nil
	}
	var found []Snapshot
	for _, s := range all {
		if strings.HasPrefix(s.ID, id) {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 0:
		return Snapshot{}, fmt.Errorf("no backup has the ID %q", id)
	case 1:
		return found[0], nil
	}
	return Snapshot{}, fmt.Errorf("more than one backup starts with %q; give more of the ID", id)
}

// Size is how many bytes restoring a backup writes.
func (f Fetcher) Size(ctx context.Context, s Snapshot) (uint64, error) {
	out, err := f.run(ctx, nil, "stats", "--json", "--mode", "restore-size", s.ID)
	if err != nil {
		return 0, err
	}
	var st struct {
		TotalSize uint64 `json:"total_size"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return 0, fmt.Errorf("read the size of the backup: %w", err)
	}
	return st.TotalSize, nil
}

// Restore copies a backup into target. Its files land under target/backups.
func (f Fetcher) Restore(ctx context.Context, s Snapshot, target string) error {
	_, err := f.run(ctx, []string{"type=bind,src=" + target + ",dst=/restore"}, "restore", s.ID, "--target", "/restore")
	return err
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
