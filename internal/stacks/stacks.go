// Package stacks is komposer's domain layer: it owns the stack files on disk,
// their metadata in the database, and the compose operations run on them.
package stacks

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/store"
)

// RootName is the name of the root stack.
const RootName = "root"

const (
	composeFile   = "compose.yaml"
	envFile       = ".env"
	overlayFile   = ".komposer.override.yaml"
	projectPrefix = "komposer-"
	maxFileBytes  = 1 << 20
)

// NamePattern constrains stack names. Names become directory names and
// compose project names, so this is also the path-traversal guard.
const NamePattern = `^[a-z0-9][a-z0-9-]{0,62}$`

var nameRe = regexp.MustCompile(NamePattern)

// ServicePattern constrains compose service names passed on the command line.
const ServicePattern = `^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`

var serviceRe = regexp.MustCompile(ServicePattern)

// Errors the API maps to HTTP statuses.
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrBusy     = errors.New("another operation is running on this stack")
	ErrInvalid  = errors.New("invalid")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Actions that can be run on a stack.
const (
	ActionUp      = "up"
	ActionDown    = "down"
	ActionPull    = "pull"
	ActionRestart = "restart"
)

// Service manages stacks.
type Service struct {
	db      *gorm.DB
	runner  *compose.Runner
	dataDir string
	network string
	hashKey []byte // keys the config-hash label; see compose.ConfigHashLabel
	// opTimeout bounds a single compose action.
	opTimeout time.Duration

	mu      sync.Mutex
	busy    map[string]uint      // stack name -> running operation id
	running map[uint]*syncBuffer // operation id -> live output
	baseCtx context.Context      // cancelled on shutdown
	wg      sync.WaitGroup
}

// Config configures a Service.
type Config struct {
	DB        *gorm.DB
	Runner    *compose.Runner
	DataDir   string
	Network   string
	OpTimeout time.Duration
}

// New creates the service and makes sure the root stack exists.
func New(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.OpTimeout == 0 {
		cfg.OpTimeout = 30 * time.Minute
	}
	s := &Service{
		db:        cfg.DB,
		runner:    cfg.Runner,
		dataDir:   cfg.DataDir,
		network:   cfg.Network,
		opTimeout: cfg.OpTimeout,
		busy:      map[string]uint{},
		running:   map[uint]*syncBuffer{},
		baseCtx:   ctx,
	}
	if err := os.MkdirAll(filepath.Join(s.dataDir, "stacks"), 0o750); err != nil {
		return nil, err
	}
	key, err := loadOrCreateKey(filepath.Join(s.dataDir, "config-hash.key"))
	if err != nil {
		return nil, fmt.Errorf("config hash key: %w", err)
	}
	s.hashKey = key
	if err := s.ensureRoot(); err != nil {
		return nil, fmt.Errorf("create root stack: %w", err)
	}
	return s, nil
}

// Wait blocks until running operations have finished.
func (s *Service) Wait() { s.wg.Wait() }

// Network is the shared network name.
func (s *Service) Network() string { return s.network }

// DataDir is the data directory.
func (s *Service) DataDir() string { return s.dataDir }

func (s *Service) dir(name string) string { return filepath.Join(s.dataDir, "stacks", name) }

// ProjectName is the compose project name for a stack.
func ProjectName(name string) string { return projectPrefix + name }

func validName(name string) error {
	if !nameRe.MatchString(name) {
		return invalid("stack name must match %s", NamePattern)
	}
	return nil
}

// validateCompose does a cheap syntax check; full validation needs docker
// and happens in Validate and on deploy.
func validateCompose(content string) error {
	if len(content) > maxFileBytes {
		return invalid("compose file is larger than %d bytes", maxFileBytes)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return invalid("compose file is not valid YAML: %v", err)
	}
	if _, err := compose.ParseExtension([]byte(content)); err != nil {
		return invalid("x-komposer: %v", err)
	}
	return nil
}

func validateEnv(content string) error {
	if len(content) > maxFileBytes {
		return invalid(".env is larger than %d bytes", maxFileBytes)
	}
	return nil
}

// Stack is a stack with its files.
type Stack struct {
	store.Stack
	Compose string
	Env     string
}

// Summary is a stack in a listing, with its live status.
type Summary struct {
	store.Stack
	// Status is docker compose's status for the project, e.g. "running(2)",
	// or empty if the project has no containers.
	Status string
}

// List returns all stacks, root first. Status lookup failures (docker down)
// are returned alongside the list rather than failing it.
func (s *Service) List(ctx context.Context) (stacks []Summary, dockerErr error, err error) {
	var rows []store.Stack
	if err := s.db.WithContext(ctx).Order("root DESC, name ASC").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	status := map[string]string{}
	projects, statusErr := s.runner.Ls(ctx)
	for _, p := range projects {
		status[p.Name] = p.Status
	}
	out := make([]Summary, len(rows))
	for i, r := range rows {
		out[i] = Summary{Stack: r, Status: status[ProjectName(r.Name)]}
	}
	return out, statusErr, nil
}

func (s *Service) row(ctx context.Context, name string) (store.Stack, error) {
	if err := validName(name); err != nil {
		return store.Stack{}, err
	}
	var row store.Stack
	err := s.db.WithContext(ctx).Where("name = ?", name).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, fmt.Errorf("stack %q: %w", name, ErrNotFound)
	}
	return row, err
}

// Get returns a stack and its files.
func (s *Service) Get(ctx context.Context, name string) (Stack, error) {
	row, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	c, err := readOptional(filepath.Join(s.dir(name), composeFile))
	if err != nil {
		return Stack{}, err
	}
	e, err := readOptional(filepath.Join(s.dir(name), envFile))
	if err != nil {
		return Stack{}, err
	}
	return Stack{Stack: row, Compose: c, Env: e}, nil
}

func readOptional(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// CreateInput is what a new stack is made from.
type CreateInput struct {
	Name        string
	Description string
	Compose     string
	Env         string
}

// Create writes a new stack's files and records it.
func (s *Service) Create(ctx context.Context, in CreateInput) (Stack, error) {
	if err := validName(in.Name); err != nil {
		return Stack{}, err
	}
	if in.Name == RootName {
		return Stack{}, fmt.Errorf("stack %q: %w", in.Name, ErrExists)
	}
	if err := validateCompose(in.Compose); err != nil {
		return Stack{}, err
	}
	if err := validateEnv(in.Env); err != nil {
		return Stack{}, err
	}
	row := store.Stack{Name: in.Name, Description: in.Description}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&store.Stack{}).Where("name = ?", in.Name).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("stack %q: %w", in.Name, ErrExists)
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		// Writing files inside the transaction rolls the row back if they fail.
		return s.writeFiles(in.Name, &in.Compose, &in.Env)
	})
	if err != nil {
		return Stack{}, err
	}
	return Stack{Stack: row, Compose: in.Compose, Env: in.Env}, nil
}

// UpdateInput changes a stack. Nil fields are left as they are.
type UpdateInput struct {
	Description *string
	Compose     *string
	Env         *string
}

// Update changes a stack's description and files. Changes take effect on the
// next deploy.
func (s *Service) Update(ctx context.Context, name string, in UpdateInput) (Stack, error) {
	row, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	if in.Compose != nil {
		if err := validateCompose(*in.Compose); err != nil {
			return Stack{}, err
		}
	}
	if in.Env != nil {
		if err := validateEnv(*in.Env); err != nil {
			return Stack{}, err
		}
	}
	if err := s.writeFiles(name, in.Compose, in.Env); err != nil {
		return Stack{}, err
	}
	updates := map[string]any{"updated_at": time.Now()}
	if in.Description != nil {
		updates["description"] = *in.Description
	}
	if err := s.db.WithContext(ctx).Model(&row).Updates(updates).Error; err != nil {
		return Stack{}, err
	}
	return s.Get(ctx, name)
}

func (s *Service) writeFiles(name string, composeContent, env *string) error {
	dir := s.dir(name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if composeContent != nil {
		if err := writeAtomic(filepath.Join(dir, composeFile), []byte(*composeContent), 0o640); err != nil {
			return err
		}
	}
	if env != nil {
		// .env routinely holds secrets.
		if err := writeAtomic(filepath.Join(dir, envFile), []byte(*env), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Delete removes a stack. It refuses while the stack still has containers:
// bring it down first, so nothing keeps running unmanaged.
func (s *Service) Delete(ctx context.Context, name string) error {
	row, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	if row.Root {
		return invalid("the root stack cannot be deleted")
	}
	s.mu.Lock()
	_, busy := s.busy[name]
	s.mu.Unlock()
	if busy {
		return ErrBusy
	}
	cs, err := s.runner.Ps(ctx, ProjectName(name))
	if err != nil {
		return fmt.Errorf("check containers: %w", err)
	}
	if len(cs) > 0 {
		return invalid("stack %q still has %d container(s); run down first", name, len(cs))
	}
	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("stack_name = ?", name).Delete(&store.Operation{}).Error; err != nil {
			return err
		}
		return tx.Delete(&row).Error
	}); err != nil {
		return err
	}
	return os.RemoveAll(s.dir(name))
}

func (s *Service) target(name string, withOverlay bool) compose.Target {
	dir := s.dir(name)
	t := compose.Target{Project: ProjectName(name), Dir: dir, Files: []string{filepath.Join(dir, composeFile)}}
	if withOverlay {
		t.Files = append(t.Files, filepath.Join(dir, overlayFile))
	}
	return t
}

// Validate runs full compose validation, including the x-komposer block and
// Traefik name collisions. Warnings do not make a stack invalid but are worth
// reading: an unset variable, for one, silently becomes an empty string.
func (s *Service) Validate(ctx context.Context, name string) ([]string, error) {
	if _, err := s.row(ctx, name); err != nil {
		return nil, err
	}
	_, warnings, err := s.prepare(ctx, name)
	return warnings, err
}

// prepare validates the stack and writes its overlay, returning the target
// to deploy and any warnings.
func (s *Service) prepare(ctx context.Context, name string) (compose.Target, []string, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir(name), composeFile))
	if err != nil {
		return compose.Target{}, nil, fmt.Errorf("read compose file: %w", err)
	}
	ext, err := compose.ParseExtension(raw)
	if err != nil {
		return compose.Target{}, nil, invalid("%v", err)
	}
	base := s.target(name, false)
	normalized, warnings, err := s.runner.Config(ctx, base)
	if err != nil {
		return compose.Target{}, nil, invalid("%v", err)
	}
	traefikWarnings, err := s.checkTraefik(ctx, name, normalized)
	if err != nil {
		return compose.Target{}, nil, err
	}
	warnings = append(warnings, traefikWarnings...)

	// Absolute, to match the bind sources in compose's output.
	dir, err := filepath.Abs(s.dir(name))
	if err != nil {
		return compose.Target{}, nil, err
	}
	overlay, err := compose.Overlay(compose.OverlayOptions{Ext: ext, Network: s.network, HashKey: s.hashKey, Dir: dir}, normalized)
	if err != nil {
		return compose.Target{}, nil, invalid("%v", err)
	}
	path := filepath.Join(s.dir(name), overlayFile)
	if overlay == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return compose.Target{}, nil, err
		}
		return base, warnings, nil
	}
	header := []byte("# Generated by komposer at deploy time (x-komposer, config hashes). Do not edit.\n")
	if err := writeAtomic(path, append(header, overlay...), 0o640); err != nil {
		return compose.Target{}, nil, err
	}
	return s.target(name, true), warnings, nil
}

// checkTraefik refuses router, service and middleware names that another
// running service already uses. This stack's own running containers are left
// out: `up` is about to replace them.
func (s *Service) checkTraefik(ctx context.Context, name string, normalized []byte) ([]string, error) {
	labels, err := compose.ServiceLabels(normalized)
	if err != nil {
		return nil, err
	}
	project := ProjectName(name)
	var ours []compose.TraefikName
	var ourRules []compose.TraefikRule
	var lint []string
	for svc, l := range labels {
		n, r := compose.TraefikClaims(project+"/"+svc, l)
		ours = append(ours, n...)
		ourRules = append(ourRules, r...)
		lint = append(lint, compose.TraefikLint(svc, l)...)
	}
	sort.Strings(lint)
	if len(ours) == 0 {
		return lint, nil
	}
	running, err := s.runner.TraefikContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list traefik-enabled containers: %w", err)
	}
	var others []compose.TraefikName
	var otherRules []compose.TraefikRule
	for _, c := range running {
		if c.Project == project {
			continue
		}
		n, r := compose.TraefikClaims(c.Owner(), c.Labels)
		others = append(others, n...)
		otherRules = append(otherRules, r...)
	}
	conflicts, warnings := compose.TraefikConflicts(ours, others, ourRules, otherRules)
	if len(conflicts) > 0 {
		return nil, invalid("%s (rename it, e.g. prefix it with %q)", strings.Join(conflicts, "; "), name+"-")
	}
	return append(lint, warnings...), nil
}

// Containers lists a stack's containers.
func (s *Service) Containers(ctx context.Context, name string) ([]compose.Container, error) {
	if _, err := s.row(ctx, name); err != nil {
		return nil, err
	}
	return s.runner.Ps(ctx, ProjectName(name))
}

// Logs returns recent logs for a stack, optionally for one service.
func (s *Service) Logs(ctx context.Context, name string, tail int, service string) (string, error) {
	if _, err := s.row(ctx, name); err != nil {
		return "", err
	}
	if service != "" && !serviceRe.MatchString(service) {
		return "", invalid("service name must match %s", ServicePattern)
	}
	return s.runner.Logs(ctx, ProjectName(name), tail, service)
}

// Operations lists a stack's most recent operations, newest first, without
// their output.
func (s *Service) Operations(ctx context.Context, name string, limit int) ([]store.Operation, error) {
	if _, err := s.row(ctx, name); err != nil {
		return nil, err
	}
	var ops []store.Operation
	err := s.db.WithContext(ctx).
		Omit("output").
		Where("stack_name = ?", name).
		Order("id DESC").Limit(limit).
		Find(&ops).Error
	return ops, err
}

// Operation returns one operation, with live output if it is still running.
func (s *Service) Operation(ctx context.Context, id uint) (store.Operation, error) {
	var op store.Operation
	err := s.db.WithContext(ctx).First(&op, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return op, fmt.Errorf("operation %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return op, err
	}
	s.mu.Lock()
	buf := s.running[id]
	s.mu.Unlock()
	if buf != nil && op.Status == store.StatusRunning {
		op.Output = buf.String()
	}
	return op, nil
}

// Run starts an action on a stack in the background and returns its
// operation. Only one operation runs per stack at a time.
func (s *Service) Run(ctx context.Context, name, action string) (store.Operation, error) {
	row, err := s.row(ctx, name)
	if err != nil {
		return store.Operation{}, err
	}
	switch action {
	case ActionUp, ActionDown, ActionPull, ActionRestart:
	default:
		return store.Operation{}, invalid("unknown action %q", action)
	}

	s.mu.Lock()
	if _, busy := s.busy[name]; busy {
		s.mu.Unlock()
		return store.Operation{}, ErrBusy
	}
	op := store.Operation{StackName: name, Action: action, Status: store.StatusRunning, StartedAt: time.Now()}
	if err := s.db.WithContext(ctx).Create(&op).Error; err != nil {
		s.mu.Unlock()
		return store.Operation{}, err
	}
	buf := &syncBuffer{}
	s.busy[name] = op.ID
	s.running[op.ID] = buf
	s.mu.Unlock()

	s.wg.Go(func() {
		// Detached from the request: the operation outlives it.
		opCtx, cancel := context.WithTimeout(s.baseCtx, s.opTimeout)
		defer cancel()
		runErr := s.execute(opCtx, row, action, buf)
		s.finish(op, buf, runErr)
	})
	return op, nil
}

func (s *Service) execute(ctx context.Context, row store.Stack, action string, w *syncBuffer) error {
	switch action {
	case ActionUp:
		fmt.Fprintf(w, "==> ensuring shared network %q\n", s.network)
		if err := s.runner.EnsureNetwork(ctx, s.network); err != nil {
			return err
		}
		fmt.Fprintln(w, "==> validating compose file")
		t, warnings, err := s.prepare(ctx, row.Name)
		if err != nil {
			return err
		}
		for _, msg := range warnings {
			fmt.Fprintf(w, "warning: %s\n", msg)
		}
		fmt.Fprintln(w, "==> docker compose up")
		return s.runner.Up(ctx, t, w)
	case ActionDown:
		return s.runner.Down(ctx, s.target(row.Name, false), w)
	case ActionPull:
		return s.runner.Pull(ctx, s.target(row.Name, false), w)
	case ActionRestart:
		return s.runner.Restart(ctx, s.target(row.Name, false), w)
	}
	return invalid("unknown action %q", action)
}

func (s *Service) finish(op store.Operation, buf *syncBuffer, runErr error) {
	now := time.Now()
	updates := map[string]any{
		"status":      store.StatusSucceeded,
		"output":      buf.String(),
		"finished_at": &now,
	}
	if runErr != nil {
		updates["status"] = store.StatusFailed
		updates["error"] = runErr.Error()
	}
	// A fresh context: the operation's own may have been cancelled, and the
	// result must still be recorded.
	if err := s.db.Model(&store.Operation{ID: op.ID}).Updates(updates).Error; err != nil {
		fmt.Fprintf(os.Stderr, "komposer: record operation %d: %v\n", op.ID, err)
	}
	s.mu.Lock()
	delete(s.busy, op.StackName)
	delete(s.running, op.ID)
	s.mu.Unlock()
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (s *Service) ensureRoot() error {
	var n int64
	if err := s.db.Model(&store.Stack{}).Where("name = ?", RootName).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if err := s.db.Create(&store.Stack{
		Name:        RootName,
		Description: "Shared infrastructure: the reverse proxy and anything every stack relies on.",
		Root:        true,
	}).Error; err != nil {
		return err
	}
	// Never clobber a root compose file the user already has on disk.
	if _, err := os.Stat(filepath.Join(s.dir(RootName), composeFile)); err == nil {
		return nil
	}
	content := strings.ReplaceAll(defaultRootCompose, "{{network}}", s.network)
	env := ""
	return s.writeFiles(RootName, &content, &env)
}

const defaultRootCompose = `# Root stack: shared infrastructure for every komposer stack.
#
# Stacks join the shared network "{{network}}" by listing services under
# x-komposer.expose. This proxy then routes to them using Traefik labels, e.g.
#
#   services:
#     web:
#       image: nginx
#       labels:
#         - traefik.enable=true
#         - traefik.http.routers.web.rule=Host(` + "`web.localhost`" + `)
#   x-komposer:
#     expose: [web]

services:
  proxy:
    image: traefik:v3
    restart: unless-stopped
    command:
      - --providers.docker=true
      - --providers.docker.exposedbydefault=false
      - --providers.docker.network={{network}}
      - --entrypoints.web.address=:80
    ports:
      - "80:80"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro

x-komposer:
  expose: [proxy]
`

// loadOrCreateKey returns the 32-byte key at path, creating it (0600) on
// first use.
func loadOrCreateKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("%s must hold 32 bytes", path)
		}
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	b = make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, writeAtomic(path, b, 0o600)
}
