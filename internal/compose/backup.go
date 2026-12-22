package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Export is one entry of x-komposer.backup: a command, run in a service's
// running container, whose stdout is the backup.
//
//	x-komposer:
//	  backup:
//	    - name: postgres.dump
//	      service: postgres
//	      command: pg_dump -U $$POSTGRES_USER -Fc -Z0 $$POSTGRES_DB
//
// The container's shell expands variables. They are written $$VAR, as in a
// healthcheck, because compose itself interpolates $VAR.
type Export struct {
	Name    string `yaml:"name"` // file name
	Service string `yaml:"service"`
	Command string `yaml:"command"`
	// Env names variables from the stack's .env that only the export gets, so
	// a backup credential need not be in the service's own environment.
	Env []string `yaml:"env"`
	// Restore loads the export back, reading it on stdin. Ready succeeds once
	// Restore can run. Both run like Command, and only `komposer restore`
	// uses them.
	Restore string `yaml:"restore"`
	Ready   string `yaml:"ready"`
}

var (
	exportNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$`)
	envNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ArchiveName is the file a stack's own folder is archived to, beside its exports.
const ArchiveName = "files.tar"

func checkExports(exports []Export) error {
	seen := map[string]bool{ArchiveName: true}
	for i := range exports {
		e := &exports[i]
		key := strings.ToLower(e.Name)
		switch {
		case !exportNameRe.MatchString(e.Name) || strings.HasSuffix(key, ".partial"):
			return fmt.Errorf("backup: name %q must be a plain file name, such as postgres.dump", e.Name)
		case seen[key]:
			return fmt.Errorf("backup: the name %q is already used", e.Name)
		case e.Service == "":
			return fmt.Errorf("backup %s: service is required", e.Name)
		case strings.TrimSpace(e.Command) == "":
			return fmt.Errorf("backup %s: command is required", e.Name)
		case strings.TrimSpace(e.Ready) != "" && strings.TrimSpace(e.Restore) == "":
			return fmt.Errorf("backup %s: ready is only used with restore", e.Name)
		}
		for _, v := range e.Env {
			if !envNameRe.MatchString(v) {
				return fmt.Errorf("backup %s: env %q must be the name of a variable in .env", e.Name, v)
			}
		}
		seen[key] = true
		for _, c := range []*string{&e.Command, &e.Restore, &e.Ready} {
			*c = strings.ReplaceAll(*c, "$$", "$")
		}
	}
	return nil
}

// Mount is somewhere a service keeps data that outlives its container.
type Mount struct {
	Service string
	Source  string // volume name or host path; empty for an anonymous volume
	Target  string
	Bind    bool
}

// DataMounts lists the writable mounts in a normalized project.
func DataMounts(normalized []byte) ([]Mount, error) {
	var p normalizedProject
	if err := json.Unmarshal(normalized, &p); err != nil {
		return nil, fmt.Errorf("decode normalized compose config: %w", err)
	}
	var out []Mount
	for name, s := range p.Services {
		for _, v := range s.Volumes {
			if v.ReadOnly || (v.Type != "bind" && v.Type != "volume") || strings.HasSuffix(v.Source, ".sock") {
				continue
			}
			out = append(out, Mount{Service: name, Source: v.Source, Target: v.Target, Bind: v.Type == "bind"})
		}
	}
	return out, nil
}

// HostPath is a file or folder that a service mounts from the host, from
// outside its stack's folder. Backups do not include it.
type HostPath struct {
	Service string
	Source  string
	Target  string
}

// HostPaths lists the bind mounts in a normalized project whose source is
// outside dir. Sockets are left out: the host provides them, not the operator.
func HostPaths(normalized []byte, dir string) ([]HostPath, error) {
	var p normalizedProject
	if err := json.Unmarshal(normalized, &p); err != nil {
		return nil, fmt.Errorf("decode normalized compose config: %w", err)
	}
	var out []HostPath
	for name, s := range p.Services {
		for _, v := range s.Volumes {
			if v.Type != "bind" || v.Source == "" || strings.HasSuffix(v.Source, ".sock") {
				continue
			}
			if rel, err := filepath.Rel(dir, v.Source); err == nil && (rel == "." || filepath.IsLocal(rel)) {
				continue
			}
			out = append(out, HostPath{Service: name, Source: v.Source, Target: v.Target})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Service+"\x00"+a.Target < b.Service+"\x00"+b.Target
	})
	return out, nil
}

// Environment returns the variables compose interpolates a project with.
func (r *Runner) Environment(ctx context.Context, t Target) (map[string]string, error) {
	out, err := r.output(ctx, t.args("config", "--environment")...)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	return env, nil
}

// Exec runs a shell command in a container, copying its stdout to w.
func (r *Runner) Exec(ctx context.Context, container string, env map[string]string, command string, w io.Writer) error {
	args := []string{"exec"}
	cmd := exec.CommandContext(ctx, r.docker())
	cmd.Env = os.Environ()
	for k, v := range env {
		// By name, so values never show in the host's process list.
		args = append(args, "-e", k)
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	args = append(args, container, "sh", "-c", command)
	cmd.Args = append(cmd.Args, args...)
	stderr := &tailBuffer{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = w, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if msg := strings.TrimSpace(string(stderr.b)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// tailBuffer keeps the last max bytes: a container could write endlessly.
type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}
