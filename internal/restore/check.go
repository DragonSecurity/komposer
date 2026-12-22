// Package restore rebuilds a host from a backup. So far it only checks that a
// backup could: see docs/specs/2026-12-15-spec-restore.md.
package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/DragonSecurity/komposer/internal/backup"
	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stackfs"
	"github.com/DragonSecurity/komposer/internal/stacks"
)

// StaleAfter is how much older than its backup an export may be before the
// check points it out. A failed export leaves its previous copy in place.
const StaleAfter = 24 * time.Hour

// Fetcher gets backups from the repository; *backup.Fetcher.
type Fetcher interface {
	Snapshot(ctx context.Context, id string) (backup.Snapshot, error)
	// Size is how many bytes Restore writes.
	Size(ctx context.Context, s backup.Snapshot) (uint64, error)
	// Restore copies a backup into target, under target/backups.
	Restore(ctx context.Context, s backup.Snapshot, target string) error
}

// Options configure Check.
type Options struct {
	Fetcher  Fetcher
	Snapshot string // an ID, or "latest"
	// Config returns compose's normalized model of a project. Production
	// passes the compose runner's.
	Config func(ctx context.Context, t compose.Target) ([]byte, error)
	// Exists reports whether a path exists on this host. os.Lstat by default.
	Exists func(path string) bool
	// TempDir holds the copy while the check runs; the system's by default.
	TempDir string
	// Free reports the bytes available in a folder; statfs by default.
	Free     func(dir string) (uint64, error)
	Progress io.Writer
}

// Headroom is space the copy must leave free, so a check never fills the
// disk that live apps write to. /tmp is often in memory, too.
const Headroom = 1 << 30

func statfsFree(dir string) (uint64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0, err
	}
	return uint64(fs.Bavail) * uint64(fs.Bsize), nil
}

// Report is what a check found. Problems would stop a restore; warnings
// would not.
type Report struct {
	Snapshot  backup.Snapshot
	Manifest  *backup.Manifest
	Stacks    []Stack
	Ignored   []string // folders in the backup that are not stacks
	HostFiles []HostFile
	// FirewallApplies is how many rulesets were applied on the old host. A
	// restore brings the policy back as a draft only.
	FirewallApplies int
	Problems        []string
	Warnings        []string
}

// Stack is one stack in the backup.
type Stack struct {
	Name    string
	Exports []Export
}

// Export is one of a stack's exports.
type Export struct {
	Name    string
	Service string
	Time    time.Time // zero when it is not in the backup
	Restore bool      // has a restore command
	Stale   bool
}

// HostFile is a file or folder a stack mounts from outside its folder, which
// backups do not include.
type HostFile struct {
	Stack   string
	Service string
	Source  string
	Present bool
}

func (r *Report) problem(format string, a ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, a...))
}
func (r *Report) warn(format string, a ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, a...))
}

// Check fetches a backup into a private temporary folder and reports whether
// it holds what a restore needs. It changes nothing else, and deletes the copy
// before it returns. An error means the backup could not be fetched at all.
func Check(ctx context.Context, o Options) (Report, error) {
	if o.Free == nil {
		o.Free = statfsFree
	}
	if o.Exists == nil {
		o.Exists = func(p string) bool { _, err := os.Lstat(p); return err == nil }
	}
	progress := func(format string, a ...any) {
		if o.Progress != nil {
			fmt.Fprintf(o.Progress, format+"\n", a...)
		}
	}

	var rep Report
	snap, err := o.Fetcher.Snapshot(ctx, o.Snapshot)
	if err != nil {
		return rep, err
	}
	rep.Snapshot = snap

	tmp, err := os.MkdirTemp(o.TempDir, "komposer-restore-check-")
	if err != nil {
		return rep, err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o700); err != nil {
		return rep, err
	}
	// Docker resolves bind sources itself; give it the real path.
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		return rep, err
	}
	size, err := o.Fetcher.Size(ctx, snap)
	if err != nil {
		return rep, err
	}
	free, err := o.Free(tmp)
	if err != nil {
		return rep, err
	}
	if size+Headroom > free {
		return rep, fmt.Errorf("the backup needs %s, and %s has %s free; keep %s spare, or pick another folder with -temp",
			mib(size), filepath.Dir(tmp), mib(free), mib(Headroom))
	}
	progress("Fetching backup %s from %s (%s)…", short(snap.ID), snap.Time.Local().Format(time.DateTime), mib(size))
	if err := o.Fetcher.Restore(ctx, snap, tmp); err != nil {
		return rep, fmt.Errorf("fetch the backup: %w", err)
	}
	base := filepath.Join(tmp, "backups")

	rep.Manifest = readManifest(&rep, filepath.Join(base, filepath.FromSlash(backup.ManifestPath)))
	names := readDatabase(&rep, filepath.Join(base, "komposer", "komposer.db"))

	folders, err := os.ReadDir(filepath.Join(base, "stacks"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return rep, err
	}
	for _, f := range folders {
		if !slices.Contains(names, f.Name()) {
			rep.Ignored = append(rep.Ignored, f.Name())
		}
	}

	nameRe := regexp.MustCompile(stacks.NamePattern)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if !nameRe.MatchString(name) {
			rep.problem("the database has a stack named %q, which is not a valid name", name)
			continue
		}
		progress("Checking %s…", name)
		checkStack(ctx, &rep, o, name, filepath.Join(base, "stacks", name), filepath.Join(tmp, "stacks", name))
	}
	return rep, nil
}

func short(id string) string { return id[:min(8, len(id))] }

func mib(n uint64) string { return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20)) }

func readManifest(rep *Report, path string) *backup.Manifest {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		rep.warn("the backup has no manifest: an older komposer made it. A restore will need -listen, -data and -network")
		return nil
	}
	var m backup.Manifest
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	switch {
	case err != nil:
		rep.problem("the manifest cannot be read: %v", err)
		return nil
	case m.Format > backup.ManifestFormat:
		rep.problem("a newer komposer made this backup (format %d; this one reads up to %d). Restore with that version", m.Format, backup.ManifestFormat)
	}
	return &m
}

// readDatabase lists the stacks in the backed-up database, root first.
func readDatabase(rep *Report, path string) []string {
	if _, err := os.Stat(path); err != nil {
		rep.problem("the backup has no komposer database: %v", err)
		return nil
	}
	db, err := gorm.Open(sqlite.Open("file:"+path+"?mode=ro"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		rep.problem("the komposer database cannot be opened: %v", err)
		return nil
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}
	var names []string
	if err := db.Table("stacks").Order("root DESC, name ASC").Pluck("name", &names).Error; err != nil {
		rep.problem("the komposer database cannot be read: %v", err)
		return nil
	}
	var applies int64
	// The table is missing if the firewall was never used.
	if db.Table("firewall_applies").Where("status = ?", "confirmed").Count(&applies).Error == nil {
		rep.FirewallApplies = int(applies)
	}
	return names
}

func checkStack(ctx context.Context, rep *Report, o Options, name, saved, unpacked string) {
	st := Stack{Name: name, Exports: []Export{}}
	defer func() { rep.Stacks = append(rep.Stacks, st) }()

	f, err := os.Open(filepath.Join(saved, compose.ArchiveName))
	if err != nil {
		rep.problem("%s: its files are not in the backup", name)
		return
	}
	defer f.Close()
	if err := os.MkdirAll(unpacked, 0o700); err != nil {
		rep.problem("%s: %v", name, err)
		return
	}
	if err := stackfs.Extract(f, unpacked); err != nil {
		rep.problem("%s: its files cannot be restored: %v", name, err)
		return
	}
	composePath := filepath.Join(unpacked, "compose.yaml")
	raw, err := os.ReadFile(composePath)
	if err != nil {
		rep.problem("%s: the backup has no compose file", name)
		return
	}
	ext, err := compose.ParseExtension(raw)
	if err != nil {
		rep.problem("%s: %v", name, err)
		return
	}

	for _, e := range ext.Backup {
		x := Export{Name: e.Name, Service: e.Service, Restore: strings.TrimSpace(e.Restore) != ""}
		fi, err := os.Stat(filepath.Join(saved, e.Name))
		switch {
		case err != nil:
			rep.problem("%s: %s is not in the backup", name, e.Name)
		default:
			x.Time = fi.ModTime()
			if rep.Snapshot.Time.Sub(x.Time) > StaleAfter {
				x.Stale = true
				rep.warn("%s: %s is from %s, older than the backup: its export has been failing", name, e.Name, x.Time.Local().Format(time.DateTime))
			}
		}
		if !x.Restore {
			rep.warn("%s: %s has no restore command, so it would have to be loaded by hand", name, e.Name)
		}
		st.Exports = append(st.Exports, x)
	}

	if o.Config == nil {
		return
	}
	normalized, err := o.Config(ctx, compose.Target{Project: stacks.ProjectName(name), Dir: unpacked, Files: []string{composePath}})
	if err != nil {
		rep.warn("%s: compose cannot read it, so its files from the host are unknown: %v", name, firstLine(err))
		return
	}
	paths, err := compose.HostPaths(normalized, unpacked)
	if err != nil {
		rep.warn("%s: %v", name, err)
		return
	}
	for _, p := range paths {
		// Another stack's folder is restored with that stack.
		if rep.Manifest != nil && rep.Manifest.Data != "" {
			if rel, err := filepath.Rel(filepath.Join(rep.Manifest.Data, "stacks"), p.Source); err == nil && filepath.IsLocal(rel) {
				continue
			}
		}
		h := HostFile{Stack: name, Service: p.Service, Source: p.Source, Present: o.Exists(p.Source)}
		if !h.Present {
			rep.problem("%s: %s mounts %s from the host, and it is not on this host. Docker would create an empty folder in its place", name, p.Service, p.Source)
		}
		rep.HostFiles = append(rep.HostFiles, h)
	}
}

func firstLine(err error) string {
	s := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}
