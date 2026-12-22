package stacks

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stackfs"
)

// BackupPlan is what a backup of a stack takes, and what it does not.
type BackupPlan struct {
	Exports []compose.Export
	// Skipped are paths in the stack's folder that containers can write to,
	// so copying them would not be safe.
	Skipped []string
	// Uncovered is data in services that have no export.
	Uncovered []compose.Mount
	// HostPaths are files and folders mounted from outside the stack's
	// folder, such as a key. They are not backed up.
	HostPaths []compose.HostPath
}

// StackNames lists every stack, root first.
func (s *Service) StackNames(ctx context.Context) ([]string, error) {
	var names []string
	err := s.db.WithContext(ctx).Table("stacks").Order("root DESC, name ASC").Pluck("name", &names).Error
	return names, err
}

// BackupPlan works out what to back up in a stack.
func (s *Service) BackupPlan(ctx context.Context, name string) (BackupPlan, error) {
	st, err := s.Get(ctx, name)
	if err != nil {
		return BackupPlan{}, err
	}
	ext, err := compose.ParseExtension([]byte(st.Compose))
	if err != nil {
		return BackupPlan{}, invalid("%v", err)
	}
	normalized, _, err := s.runner.Config(ctx, s.target(name, false))
	if err != nil {
		return BackupPlan{}, err
	}
	mounts, err := compose.DataMounts(normalized)
	if err != nil {
		return BackupPlan{}, err
	}
	dir, err := filepath.Abs(s.dir(name))
	if err != nil {
		return BackupPlan{}, err
	}
	p := backupPlan(dir, ext.Backup, mounts)
	if p.HostPaths, err = compose.HostPaths(normalized, dir); err != nil {
		return BackupPlan{}, err
	}
	return p, nil
}

func backupPlan(dir string, exports []compose.Export, mounts []compose.Mount) BackupPlan {
	p := BackupPlan{Exports: exports}
	covered := map[string]bool{}
	for _, e := range exports {
		covered[e.Service] = true
	}
	skipped := map[string]bool{}
	for _, m := range mounts {
		if m.Bind {
			rel, err := filepath.Rel(dir, m.Source)
			switch {
			case err == nil && filepath.IsLocal(rel):
				skipped[filepath.ToSlash(rel)] = true
			case err == nil && filepath.IsLocal(must(filepath.Rel(m.Source, dir))):
				skipped["."] = true // the mount contains the whole folder
			}
		}
		if !covered[m.Service] {
			p.Uncovered = append(p.Uncovered, m)
		}
	}
	for s := range skipped {
		p.Skipped = append(p.Skipped, s)
	}
	sort.Strings(p.Skipped)
	sort.Slice(p.Uncovered, func(i, j int) bool {
		a, b := p.Uncovered[i], p.Uncovered[j]
		return a.Service+"\x00"+a.Target < b.Service+"\x00"+b.Target
	})
	return p
}

func must(s string, _ error) string { return s }

// Export runs one of a stack's exports, copying the result to w.
func (s *Service) Export(ctx context.Context, name string, e compose.Export, w io.Writer) error {
	cs, err := s.runner.Ps(ctx, ProjectName(name))
	if err != nil {
		return err
	}
	container := ""
	for _, c := range cs {
		if c.Service == e.Service && c.State == "running" {
			container = c.Name
			break
		}
	}
	if container == "" {
		return invalid("service %q is not running", e.Service)
	}
	env := map[string]string{}
	if len(e.Env) > 0 {
		all, err := s.runner.Environment(ctx, s.target(name, false))
		if err != nil {
			return err
		}
		for _, k := range e.Env {
			if all[k] == "" {
				return invalid("%s is not set in the stack's .env", k)
			}
			env[k] = all[k]
		}
	}
	return s.runner.Exec(ctx, container, env, e.Command, w)
}

// ArchiveFiles writes a stack's folder to w as a tar, without skipped paths.
func (s *Service) ArchiveFiles(ctx context.Context, name string, skip []string, w io.Writer) error {
	if _, err := s.row(ctx, name); err != nil {
		return err
	}
	if err := stackfs.Archive(s.dir(name), skip, w); err != nil {
		return fmt.Errorf("archive files: %w", err)
	}
	return nil
}
