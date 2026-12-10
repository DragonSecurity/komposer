// Package store holds komposer's metadata in SQLite.
//
// Compose files themselves live on disk under the data directory; the
// database only records what komposer knows about each stack and the
// history of operations it ran against them.
package store

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Stack is one compose project managed by komposer.
type Stack struct {
	ID          uint   `gorm:"primaryKey"`
	Name        string `gorm:"uniqueIndex;not null"`
	Description string
	// Root marks the root stack: shared infrastructure (proxy, shared
	// services) that owns the network every other stack can join.
	Root      bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Operation status values.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
)

// Operation is one compose action (up, down, pull, restart) run on a stack.
type Operation struct {
	ID         uint   `gorm:"primaryKey"`
	StackName  string `gorm:"index;not null"`
	Action     string `gorm:"not null"`
	Status     string `gorm:"not null"`
	Output     string
	Error      string
	StartedAt  time.Time
	FinishedAt *time.Time
}

// Open opens (creating if needed) the SQLite database at path and migrates it.
func Open(path string) (*gorm.DB, error) {
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		// A missing row is an answer, not a problem: without this, every
		// First() that finds nothing logs "record not found" to the journal.
		// No colours either: the output goes to journald, not a terminal.
		Logger: logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
			SlowThreshold:             500 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite allows one writer; a single connection avoids SQLITE_BUSY churn.
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)

	if err := db.AutoMigrate(&Stack{}, &Operation{}); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	// Operations still marked running were interrupted by a restart: their
	// goroutine is gone, so they will never finish on their own.
	now := time.Now()
	if err := db.Model(&Operation{}).
		Where("status = ?", StatusRunning).
		Updates(map[string]any{
			"status":      StatusFailed,
			"error":       "interrupted: komposer restarted while this operation was running",
			"finished_at": &now,
		}).Error; err != nil {
		return nil, fmt.Errorf("recover interrupted operations: %w", err)
	}
	return db, nil
}
