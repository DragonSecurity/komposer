// Package backup exports every stack's data to a folder on the host each
// night, then uploads that folder, encrypted, with restic.
//
// Live data files are never copied: a database says how to export itself in
// its stack's x-komposer.backup.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"gorm.io/gorm"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stacks"
)

// Errors the API maps to HTTP statuses.
var (
	ErrInvalid = errors.New("invalid")
	ErrBusy    = errors.New("a backup is already running")
)

type invalidErr string

func (e invalidErr) Error() string        { return string(e) }
func (e invalidErr) Is(target error) bool { return target == ErrInvalid }

func invalid(format string, a ...any) error { return invalidErr(fmt.Sprintf(format, a...)) }

const (
	exportTimeout = time.Hour
	uploadTimeout = 6 * time.Hour
	// minFree is disk space an export may not eat into: filling the host's
	// disk would take every stack down.
	minFree = 1 << 30
)

// Status values of runs and steps.
const (
	Running   = "running"
	Succeeded = "succeeded"
	Failed    = "failed"
)

// BackupStep is one part of a run.
type BackupStep struct {
	Name    string `json:"name"`
	Status  string `json:"status" enum:"running,succeeded,failed"`
	Detail  string `json:"detail,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	Seconds int    `json:"seconds"`
}

// BackupRun is one backup. It succeeded only if every step did.
type BackupRun struct {
	ID         uint         `json:"id" gorm:"primaryKey"`
	Trigger    string       `json:"trigger" enum:"schedule,manual"`
	Status     string       `json:"status" enum:"running,succeeded,failed"`
	Uploaded   bool         `json:"uploaded" doc:"What was exported reached the repository"`
	StartedAt  time.Time    `json:"startedAt"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
	Steps      []BackupStep `json:"steps" gorm:"serializer:json"`
}

// Source is what gets backed up; *stacks.Service.
type Source interface {
	StackNames(ctx context.Context) ([]string, error)
	BackupPlan(ctx context.Context, name string) (stacks.BackupPlan, error)
	Export(ctx context.Context, name string, e compose.Export, w io.Writer) error
	ArchiveFiles(ctx context.Context, name string, skip []string, w io.Writer) error
}

// Config configures a Service.
type Config struct {
	DB      *gorm.DB
	Source  Source
	Docker  string
	DataDir string
	Dir     string // exports go here
	// Server and Version are written into every backup's manifest.
	Server  ServerSettings
	Version string
}

// ManifestFormat is the version of the backup layout this komposer writes.
// A restore refuses a backup with a newer one.
const ManifestFormat = 1

// ManifestPath is where the manifest is, relative to the backup folder.
const ManifestPath = "komposer/manifest.json"

// ServerSettings are the flags komposer ran with, which a restore needs.
type ServerSettings struct {
	Listen  string `json:"listen"`
	Data    string `json:"data"`
	Network string `json:"network"`
}

// Manifest describes a backup.
type Manifest struct {
	Format  int       `json:"format"`
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	ServerSettings
}

// Service runs backups.
type Service struct {
	cfg  Config
	repo repository
	now  func() time.Time
	ctx  context.Context

	settingsMu sync.Mutex
	busy       sync.Mutex // held while restic or a run is active
	wg         sync.WaitGroup
}

// New returns the service. Cancelling ctx stops a running backup.
func New(ctx context.Context, cfg Config) (*Service, error) {
	if err := cfg.DB.AutoMigrate(&BackupRun{}); err != nil {
		return nil, fmt.Errorf("migrate backup tables: %w", err)
	}
	// Runs still marked running were cut off by a restart.
	now := time.Now()
	if err := cfg.DB.Model(&BackupRun{}).Where("status = ?", Running).
		Updates(map[string]any{"status": Failed, "finished_at": &now}).Error; err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, ctx: ctx, now: time.Now, repo: dockerRestic{cfg.Docker, cfg.Dir}}, nil
}

// Wait blocks until a running backup has stopped.
func (s *Service) Wait() { s.wg.Wait() }

// lastDue is the latest time at or before now that a nightly backup was due.
func lastDue(now time.Time, hhmm string) time.Time {
	h, _ := strconv.Atoi(hhmm[:2])
	m, _ := strconv.Atoi(hhmm[3:])
	y, mo, d := now.Date()
	t := time.Date(y, mo, d, h, m, 0, 0, now.Location())
	if t.After(now) {
		t = time.Date(y, mo, d-1, h, m, 0, 0, now.Location())
	}
	return t
}

func (s *Service) due(st Settings) (bool, error) {
	if !st.Enabled {
		return false, nil
	}
	due := lastDue(s.now(), st.Time)
	if st.SavedAt.After(due) {
		return false, nil
	}
	var n int64
	err := s.cfg.DB.Model(&BackupRun{}).Where("started_at >= ?", due).Count(&n).Error
	return n == 0, err
}

// Schedule starts the nightly backups until ctx ends. One missed because the
// host was off runs as soon as komposer is back.
func (s *Service) Schedule(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		st, err := s.loadSettings()
		ok := false
		if err == nil {
			ok, err = s.due(st)
		}
		if err == nil && ok {
			_, err = s.Start(ctx, "schedule")
		}
		if err != nil && !errors.Is(err, ErrBusy) {
			slog.Error("scheduled backup", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Start begins a backup in the background.
func (s *Service) Start(ctx context.Context, trigger string) (BackupRun, error) {
	st, err := s.loadSettings()
	if err != nil {
		return BackupRun{}, err
	}
	if err := st.connectable(); err != nil {
		return BackupRun{}, err
	}
	if !s.busy.TryLock() {
		return BackupRun{}, ErrBusy
	}
	run := BackupRun{Trigger: trigger, Status: Running, StartedAt: s.now(), Steps: []BackupStep{}}
	if err := s.cfg.DB.WithContext(ctx).Create(&run).Error; err != nil {
		s.busy.Unlock()
		return BackupRun{}, err
	}
	started := run
	s.wg.Go(func() {
		defer s.busy.Unlock()
		s.execute(&run, st)
	})
	return started, nil
}

func (s *Service) save(run *BackupRun) {
	if err := s.cfg.DB.Save(run).Error; err != nil {
		slog.Error("record backup", "run", run.ID, "err", err)
	}
}

// step runs fn as a recorded step and reports whether it succeeded.
func (s *Service) step(run *BackupRun, timeout time.Duration, name string, fn func(ctx context.Context, st *BackupStep) error) bool {
	run.Steps = append(run.Steps, BackupStep{Name: name, Status: Running})
	st := &run.Steps[len(run.Steps)-1]
	s.save(run)
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	start := time.Now()
	err := fn(ctx, st)
	st.Seconds = int(time.Since(start).Seconds())
	st.Status = Succeeded
	if err != nil {
		st.Status, st.Detail = Failed, err.Error()
		if s.ctx.Err() != nil {
			st.Detail = "komposer was stopped"
		} else if ctx.Err() != nil {
			st.Detail = fmt.Sprintf("took longer than %s", timeout)
		}
		slog.Error("backup step failed", "step", name, "err", st.Detail)
	}
	s.save(run)
	return err == nil
}

func (s *Service) execute(run *BackupRun, st Settings) {
	ok := s.export(run)
	// Upload even after a failed export: the others are new, and the failed
	// one still has its previous copy.
	if s.ctx.Err() == nil {
		run.Uploaded = s.step(run, uploadTimeout, "Upload", func(ctx context.Context, step *BackupStep) error {
			if err := s.repo.Prepare(ctx); err != nil {
				return err
			}
			if _, err := s.repo.Run(ctx, st, "unlock"); err != nil { // stale locks only
				return err
			}
			out, err := s.repo.Run(ctx, st, "backup", "--tag", "komposer", "--exclude", "*.partial", "/backups/stacks", "/backups/komposer")
			if err == nil {
				step.Detail = out
			}
			return err
		})
		ok = run.Uploaded && ok
	}
	if run.Uploaded {
		ok = s.step(run, uploadTimeout, "Remove old backups", func(ctx context.Context, _ *BackupStep) error {
			_, err := s.repo.Run(ctx, st, "forget", "--tag", "komposer", "--group-by", "host", "--prune",
				"--keep-daily", strconv.Itoa(st.KeepDaily), "--keep-weekly", strconv.Itoa(st.KeepWeekly), "--keep-monthly", strconv.Itoa(st.KeepMonthly))
			return err
		}) && ok
		ok = s.step(run, uploadTimeout, "Check repository", func(ctx context.Context, _ *BackupStep) error {
			_, err := s.repo.Run(ctx, st, "check")
			return err
		}) && ok
	}
	run.Status = Failed
	if ok {
		run.Status = Succeeded
	}
	now := s.now()
	run.FinishedAt = &now
	s.save(run)
	slog.Info("backup finished", "run", run.ID, "status", run.Status, "uploaded", run.Uploaded)
}

// export writes everything to the backup folder.
func (s *Service) export(run *BackupRun) bool {
	ok := s.step(run, time.Minute, "komposer database", func(ctx context.Context, st *BackupStep) error {
		return s.write(filepath.Join("komposer", "komposer.db"), st, func(f io.Writer, path string) error {
			// A consistent copy, which copying the live file would not be. It
			// wants to create the file itself, or find it empty.
			return s.cfg.DB.WithContext(ctx).Exec("VACUUM INTO ?", path).Error
		})
	})
	ok = s.step(run, time.Minute, "Manifest", func(ctx context.Context, st *BackupStep) error {
		m := Manifest{Format: ManifestFormat, Version: s.cfg.Version, Time: s.now().UTC(), ServerSettings: s.cfg.Server}
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		return s.write(ManifestPath, st, func(w io.Writer, _ string) error { _, err := w.Write(b); return err })
	}) && ok
	var names []string
	ok = s.step(run, time.Minute, "List stacks", func(ctx context.Context, _ *BackupStep) (err error) {
		names, err = s.cfg.Source.StackNames(ctx)
		return err
	}) && ok
	for _, name := range names {
		var plan stacks.BackupPlan
		planned := s.step(run, exportTimeout, name+": files", func(ctx context.Context, st *BackupStep) error {
			var err error
			plan, err = s.cfg.Source.BackupPlan(ctx, name)
			skip := plan.Skipped
			if err != nil {
				skip = []string{"."} // a broken compose file: still save it and .env
			}
			werr := s.write(filepath.Join("stacks", name, compose.ArchiveName), st, func(w io.Writer, _ string) error {
				return s.cfg.Source.ArchiveFiles(ctx, name, skip, w)
			})
			return errors.Join(err, werr)
		})
		ok = planned && ok
		for _, e := range plan.Exports {
			ok = s.step(run, exportTimeout, name+": "+e.Name, func(ctx context.Context, st *BackupStep) error {
				return s.write(filepath.Join("stacks", name, e.Name), st, func(w io.Writer, _ string) error {
					return s.cfg.Source.Export(ctx, name, e, w)
				})
			}) && ok
		}
	}
	return ok
}

// write replaces a file in the backup folder with what fn writes, if it works.
func (s *Service) write(rel string, st *BackupStep, fn func(w io.Writer, path string) error) error {
	path := filepath.Join(s.cfg.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFile(path, func(f *os.File) error {
		w := &spaceGuard{w: f, dir: s.cfg.Dir}
		err := fn(w, f.Name())
		if w.err != nil {
			return w.err // the cause; fn's error is its consequence
		}
		if err != nil {
			return err
		}
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if st.Bytes = fi.Size(); st.Bytes == 0 {
			return errors.New("it produced nothing")
		}
		return nil
	})
}

// spaceGuard stops writing before the disk is full.
type spaceGuard struct {
	w       io.Writer
	dir     string
	unseen  int
	checked bool
	err     error
}

func (g *spaceGuard) Write(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	if g.unseen += len(p); !g.checked || g.unseen > 32<<20 {
		g.checked, g.unseen = true, 0
		var fs syscall.Statfs_t
		if err := syscall.Statfs(g.dir, &fs); err == nil && uint64(fs.Bavail)*uint64(fs.Bsize) < minFree {
			g.err = errors.New("stopped: less than 1 GiB of disk space is left")
			return 0, g.err
		}
	}
	n, err := g.w.Write(p)
	if err != nil {
		g.err = err
	}
	return n, err
}

// Status is the current state of backups.
type Status struct {
	Settings    Settings
	Running     bool
	LastSuccess *time.Time
	LastUpload  *time.Time
	Next        *time.Time
	// Overdue: nightly backups are on, but none has fully worked for a day.
	Overdue bool
}

func (s *Service) finished(ctx context.Context, where string, arg any) (*time.Time, error) {
	var runs []BackupRun
	err := s.cfg.DB.WithContext(ctx).Where(where, arg).Order("id DESC").Limit(1).Find(&runs).Error
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return runs[0].FinishedAt, nil
}

// Status returns the current state.
func (s *Service) Status(ctx context.Context) (Status, error) {
	st, err := s.loadSettings()
	if err != nil {
		return Status{}, err
	}
	out := Status{Settings: st}
	var n int64
	if err := s.cfg.DB.WithContext(ctx).Model(&BackupRun{}).Where("status = ?", Running).Count(&n).Error; err != nil {
		return out, err
	}
	out.Running = n > 0
	if out.LastSuccess, err = s.finished(ctx, "status = ?", Succeeded); err != nil {
		return out, err
	}
	if out.LastUpload, err = s.finished(ctx, "finished_at IS NOT NULL AND uploaded = ?", true); err != nil {
		return out, err
	}
	if st.Enabled {
		y, m, d := lastDue(s.now(), st.Time).Date()
		due := lastDue(s.now(), st.Time)
		next := time.Date(y, m, d+1, due.Hour(), due.Minute(), 0, 0, due.Location())
		out.Next = &next
		since := st.SavedAt
		if out.LastSuccess != nil && out.LastSuccess.After(since) {
			since = *out.LastSuccess
		}
		out.Overdue = s.now().Sub(since) > 26*time.Hour
	}
	return out, nil
}

// Runs lists recent runs, newest first.
func (s *Service) Runs(ctx context.Context, limit int) ([]BackupRun, error) {
	runs := []BackupRun{}
	err := s.cfg.DB.WithContext(ctx).Order("id DESC").Limit(limit).Find(&runs).Error
	return runs, err
}

// Coverage is what a backup takes from one stack.
type Coverage struct {
	Stack string
	Plan  stacks.BackupPlan
	Err   error
}

// Coverage reports, for every stack, what is backed up and what is not.
func (s *Service) Coverage(ctx context.Context) ([]Coverage, error) {
	names, err := s.cfg.Source.StackNames(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Coverage, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			p, err := s.cfg.Source.BackupPlan(ctx, n)
			out[i] = Coverage{Stack: n, Plan: p, Err: err}
		})
	}
	wg.Wait()
	return out, nil
}

// Dir is where exports go on the host.
func (s *Service) Dir() string { return s.cfg.Dir }
