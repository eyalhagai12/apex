package domain

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/google/uuid"
)

type Status string

const (
	StatusPending  Status = "pending"
	StatusInactive Status = "inactive"
	StatusActive   Status = "active"
	// StatusError means the strategy's process was deployed but has since
	// exited unexpectedly (crashed) - not a deliberate Stop/Delete teardown.
	// LastError holds the captured output/exit reason.
	StatusError Status = "error"
)

type Strategy struct {
	ID         uuid.UUID
	Name       string
	Status     Status
	Version    uint64
	Identifier string
	Path       string
	// LastError holds the most recent process crash's captured output/exit
	// reason, cleared on the next successful deploy. Empty when Status isn't
	// StatusError.
	LastError string
}

func (s *Strategy) FileName() string {
	return "Version-" + strconv.FormatUint(s.Version, 10)
}

// LocalPath returns the on-disk path a strategy's script should be written to
// (Create/Upgrade) and read from (the deployer) when running it locally. It's
// the single source of truth for that path so the write side and read side
// can't drift apart - a previous version of this code wrote and read
// different paths, causing DownloadToDisk to 404.
func (s *Strategy) LocalPath() string {
	return filepath.Join(os.TempDir(), "apex-strategies", s.Name, s.FileName())
}

func NewStrategy(name string) *Strategy {
	id := uuid.New()
	return &Strategy{
		ID:      id,
		Name:    name,
		Status:  StatusPending,
		Version: 1,
	}
}

// StrategyDeployed, StrategyCrashed and StrategyStopped are published by
// Strategy's lifecycle methods below whenever its status changes. They carry
// only the strategy's ID, not its data - a subscriber that needs current
// state pulls it itself (its own store if it owns the data, or an API if it
// doesn't), rather than trusting a payload that may already be stale by the
// time an async handler runs.
type StrategyDeployed struct{ ID uuid.UUID }
type StrategyCrashed struct{ ID uuid.UUID }
type StrategyStopped struct{ ID uuid.UUID }

// Deployed transitions the strategy to StatusActive under the given process
// identifier, clears any previous LastError, and returns the event to
// publish.
func (s *Strategy) Deployed(identifier string) StrategyDeployed {
	s.Identifier = identifier
	s.Status = StatusActive
	s.LastError = ""
	return StrategyDeployed{ID: s.ID}
}

// Crashed transitions the strategy to StatusError with reason recorded as
// LastError, and returns the event to publish.
func (s *Strategy) Crashed(reason string) StrategyCrashed {
	s.Status = StatusError
	s.LastError = reason
	return StrategyCrashed{ID: s.ID}
}

// Stopped transitions the strategy to StatusInactive, clears LastError, and
// returns the event to publish.
func (s *Strategy) Stopped() StrategyStopped {
	s.Status = StatusInactive
	s.LastError = ""
	return StrategyStopped{ID: s.ID}
}
