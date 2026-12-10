package firewall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

// Apply statuses.
const (
	StatusPending    = "pending"
	StatusConfirmed  = "confirmed"
	StatusRolledBack = "rolled_back"
	StatusFailed     = "failed"
)

// Service errors the API maps to statuses.
var (
	ErrBusy      = errors.New("an apply is already waiting for confirmation")
	ErrNoPending = errors.New("no apply is waiting for confirmation")
	ErrLockout   = errors.New("refusing to apply: you would lose access")
)

// configRow holds the draft policy: one row, id 1.
type configRow struct {
	ID        uint   `gorm:"primaryKey"`
	Policy    Policy `gorm:"serializer:json"`
	UpdatedAt time.Time
}

func (configRow) TableName() string { return "firewall_configs" }

// ApplyRecord is the audit log and the pending-trial state (spec R5, R10).
type ApplyRecord struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	Status     string     `gorm:"index;not null" json:"status" enum:"pending,confirmed,rolled_back,failed"`
	Ruleset    string     `json:"ruleset"`
	Previous   string     `json:"-"`
	Client     string     `json:"client" doc:"Address the apply came from"`
	Forced     bool       `json:"forced" doc:"Applied despite a lockout warning"`
	Deadline   time.Time  `json:"deadline"`
	Note       string     `json:"note,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	FinishedBy string     `json:"finishedBy,omitempty" doc:"Address that confirmed or rolled back; empty when automatic"`
}

func (ApplyRecord) TableName() string { return "firewall_applies" }

// Service owns the firewall policy and its application.
type Service struct {
	db      *gorm.DB
	nft     Nft
	guarded []GuardPort // besides SSH, which comes from the policy
	// window overrides the confirm window; tests use it.
	window func(Policy) time.Duration

	mu      sync.Mutex
	pending *pendingTrial
}

type pendingTrial struct {
	id    uint
	timer *time.Timer
}

// New migrates the firewall tables and returns the service. extraGuarded
// lists ports to protect besides SSH, such as komposer's own when it listens
// on a public address.
func New(db *gorm.DB, nft Nft, extraGuarded []GuardPort) (*Service, error) {
	if err := db.AutoMigrate(&configRow{}, &ApplyRecord{}); err != nil {
		return nil, fmt.Errorf("migrate firewall tables: %w", err)
	}
	return &Service{
		db: db, nft: nft, guarded: extraGuarded,
		window: func(p Policy) time.Duration { return time.Duration(p.ConfirmSeconds) * time.Second },
	}, nil
}

// Policy returns the draft policy, or the default if none has been saved.
func (s *Service) Policy(ctx context.Context) (Policy, error) {
	var row configRow
	err := s.db.WithContext(ctx).First(&row, 1).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return DefaultPolicy(), nil
	}
	if row.Policy.Rules == nil {
		row.Policy.Rules = []Rule{}
	}
	return row.Policy, err
}

// SavePolicy validates and stores the draft. Nothing changes on the host
// until Apply.
func (s *Service) SavePolicy(ctx context.Context, p Policy) (Policy, error) {
	n, err := Normalize(p)
	if err != nil {
		return Policy{}, err
	}
	row := configRow{ID: 1, Policy: n}
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		return Policy{}, err
	}
	return n, nil
}

func (s *Service) guardPorts(p Policy) []GuardPort {
	ports := []GuardPort{{Port: p.SSHPort, Label: "SSH"}}
	for _, g := range s.guarded {
		if g.Port != p.SSHPort {
			ports = append(ports, g)
		}
	}
	return ports
}

// Preview is what an apply of the current draft would do.
type Preview struct {
	Ruleset    string    `json:"ruleset"`
	Findings   []Finding `json:"findings"`
	CheckError string    `json:"checkError,omitempty" doc:"nft -c rejected the ruleset, or nft is unavailable"`
	Changed    bool      `json:"changed" doc:"Differs from what is currently applied"`
}

// Preview renders the draft, runs the lockout guard and checks the result
// with nft -c when nft is available.
func (s *Service) Preview(ctx context.Context) (Preview, error) {
	p, err := s.Policy(ctx)
	if err != nil {
		return Preview{}, err
	}
	script := Render(p)
	pv := Preview{Ruleset: script, Findings: Check(p, s.guardPorts(p))}
	if pv.Findings == nil {
		pv.Findings = []Finding{}
	}
	if err := s.nft.Available(ctx); err != nil {
		pv.CheckError = err.Error()
	} else if err := s.nft.Check(ctx, script); err != nil {
		pv.CheckError = err.Error()
	}
	current, err := s.currentRuleset(ctx)
	if err != nil {
		return Preview{}, err
	}
	pv.Changed = current != script
	return pv, nil
}

// currentRuleset is the last confirmed ruleset, or RemoveScript if komposer
// has never had one confirmed.
func (s *Service) currentRuleset(ctx context.Context) (string, error) {
	var rec ApplyRecord
	err := s.db.WithContext(ctx).Where("status = ?", StatusConfirmed).Order("id DESC").First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RemoveScript, nil
	}
	return rec.Ruleset, err
}

// Apply loads the draft as a trial. Unless Confirm is called before the
// deadline, the previous ruleset is put back (spec R4).
func (s *Service) Apply(ctx context.Context, force bool, client string) (ApplyRecord, error) {
	if err := s.nft.Available(ctx); err != nil {
		return ApplyRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		return ApplyRecord{}, ErrBusy // spec R9
	}

	p, err := s.Policy(ctx)
	if err != nil {
		return ApplyRecord{}, err
	}
	p, err = Normalize(p)
	if err != nil {
		return ApplyRecord{}, err
	}
	if blocks := Blocking(Check(p, s.guardPorts(p))); len(blocks) > 0 && !force {
		return ApplyRecord{}, fmt.Errorf("%w: %s", ErrLockout, strings.Join(blocks, "; "))
	}
	script := Render(p)
	if err := s.nft.Check(ctx, script); err != nil { // spec R8
		return ApplyRecord{}, fmt.Errorf("%w: nft rejected the ruleset: %v", ErrInvalid, err)
	}
	previous, err := s.currentRuleset(ctx)
	if err != nil {
		return ApplyRecord{}, err
	}

	// Record the trial before touching the host, so a crash between here and
	// the confirm is recoverable at startup (spec R5).
	window := s.window(p)
	rec := ApplyRecord{
		Status: StatusPending, Ruleset: script, Previous: previous,
		Client: client, Forced: force, Deadline: time.Now().Add(window),
	}
	if err := s.db.WithContext(ctx).Create(&rec).Error; err != nil {
		return ApplyRecord{}, err
	}
	if err := s.nft.Apply(ctx, script); err != nil {
		s.finish(&rec, StatusFailed, "", err.Error())
		return rec, fmt.Errorf("apply ruleset: %w", err)
	}
	id := rec.ID
	s.pending = &pendingTrial{id: id, timer: time.AfterFunc(window, func() {
		if _, err := s.rollback(context.Background(), id, "", "not confirmed before the deadline"); err != nil &&
			!errors.Is(err, ErrNoPending) {
			slog.Error("firewall: automatic rollback failed", "apply", id, "err", err)
		}
	})}
	return rec, nil
}

// Confirm keeps the pending trial. It must be a new request made after the
// rules went live: that it arrives at all shows the API is still reachable.
func (s *Service) Confirm(ctx context.Context, client string) (ApplyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return ApplyRecord{}, ErrNoPending
	}
	var rec ApplyRecord
	if err := s.db.WithContext(ctx).First(&rec, s.pending.id).Error; err != nil {
		return ApplyRecord{}, err
	}
	s.pending.timer.Stop()
	s.pending = nil
	s.finish(&rec, StatusConfirmed, client, "")
	return rec, nil
}

// Rollback puts the previous ruleset back now instead of waiting.
func (s *Service) Rollback(ctx context.Context, client string) (ApplyRecord, error) {
	s.mu.Lock()
	var id uint
	if s.pending != nil {
		id = s.pending.id
	}
	s.mu.Unlock()
	if id == 0 {
		return ApplyRecord{}, ErrNoPending
	}
	return s.rollback(ctx, id, client, "rolled back by request")
}

func (s *Service) rollback(ctx context.Context, id uint, client, note string) (ApplyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The timer and a request can race; whoever is second finds nothing to do.
	if s.pending == nil || s.pending.id != id {
		return ApplyRecord{}, ErrNoPending
	}
	s.pending.timer.Stop()
	s.pending = nil
	var rec ApplyRecord
	if err := s.db.WithContext(ctx).First(&rec, id).Error; err != nil {
		return ApplyRecord{}, err
	}
	if err := s.nft.Apply(ctx, rec.Previous); err != nil {
		s.finish(&rec, StatusFailed, client, "rollback failed: "+err.Error())
		return rec, fmt.Errorf("restore previous ruleset: %w", err)
	}
	s.finish(&rec, StatusRolledBack, client, note)
	return rec, nil
}

func (s *Service) finish(rec *ApplyRecord, status, client, note string) {
	now := time.Now()
	rec.Status, rec.FinishedAt, rec.FinishedBy, rec.Note = status, &now, client, note
	if err := s.db.Save(rec).Error; err != nil {
		slog.Error("firewall: record apply result", "apply", rec.ID, "err", err)
	}
}

// Recover runs at startup. A trial still pending means komposer stopped
// during the confirm window, so it is rolled back. The last confirmed ruleset
// is then loaded again, because nftables rules do not survive a reboot
// (spec R5).
func (s *Service) Recover(ctx context.Context) error {
	var stale []ApplyRecord
	if err := s.db.WithContext(ctx).Where("status = ?", StatusPending).Order("id ASC").Find(&stale).Error; err != nil {
		return err
	}
	for i := range stale {
		s.finish(&stale[i], StatusRolledBack, "", "komposer stopped before this apply was confirmed")
	}

	var last ApplyRecord
	err := s.db.WithContext(ctx).Where("status = ?", StatusConfirmed).Order("id DESC").First(&last).Error
	target := ""
	switch {
	case err == nil:
		target = last.Ruleset
	case errors.Is(err, gorm.ErrRecordNotFound):
		if len(stale) > 0 {
			target = stale[0].Previous
		}
	default:
		return err
	}
	if target == "" {
		return nil // komposer has never managed this host's firewall
	}
	if err := s.nft.Available(ctx); err != nil {
		return err
	}
	return s.nft.Apply(ctx, target)
}

// State is the firewall's overall status for the UI.
type State struct {
	Available   bool         `json:"available"`
	Unavailable string       `json:"unavailable,omitempty" doc:"Why nftables cannot be used on this host"`
	Policy      Policy       `json:"policy"`
	Pending     *ApplyRecord `json:"pending,omitempty" doc:"An apply waiting for confirmation"`
	Applied     *ApplyRecord `json:"applied,omitempty" doc:"The last confirmed apply"`
	OtherTables []string     `json:"otherTables" doc:"nftables tables komposer does not manage (Docker, distro firewalls)"`
}

// State reports the draft, what is applied, and what else is on the host.
func (s *Service) State(ctx context.Context) (State, error) {
	p, err := s.Policy(ctx)
	if err != nil {
		return State{}, err
	}
	st := State{Policy: p, OtherTables: []string{}}
	if err := s.nft.Available(ctx); err != nil {
		st.Unavailable = err.Error()
	} else {
		st.Available = true
		tables, err := s.nft.ListTables(ctx)
		if err != nil {
			return State{}, err
		}
		for _, t := range tables {
			if t != "inet "+TableName {
				st.OtherTables = append(st.OtherTables, t)
			}
		}
	}
	s.mu.Lock()
	var pendingID uint
	if s.pending != nil {
		pendingID = s.pending.id
	}
	s.mu.Unlock()
	if pendingID != 0 {
		var rec ApplyRecord
		if err := s.db.WithContext(ctx).First(&rec, pendingID).Error; err == nil {
			st.Pending = &rec
		}
	}
	var last ApplyRecord
	if err := s.db.WithContext(ctx).Where("status = ?", StatusConfirmed).Order("id DESC").First(&last).Error; err == nil {
		st.Applied = &last
	}
	return st, nil
}

// Live returns komposer's table as currently loaded in the kernel.
func (s *Service) Live(ctx context.Context) (string, error) {
	if err := s.nft.Available(ctx); err != nil {
		return "", err
	}
	return s.nft.ListTable(ctx)
}

// History lists recent applies, newest first.
func (s *Service) History(ctx context.Context, limit int) ([]ApplyRecord, error) {
	var recs []ApplyRecord
	err := s.db.WithContext(ctx).Order("id DESC").Limit(limit).Find(&recs).Error
	return recs, err
}
