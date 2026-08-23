package domain

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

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

// Subscription is one (symbol, timeframe) pair a strategy wants to be
// triggered on. A strategy may hold more than one - e.g. react to AAPL on
// every 1Min bar and to MSFT only on 5Min boundaries.
type Subscription struct {
	Symbol    string
	Timeframe string
}

// ActiveSubscription is one (strategy, symbol, timeframe) triple currently
// eligible to be triggered - the projection Store.ListAllActiveSubscriptions
// returns for the dispatcher to scan on every incoming bar.
type ActiveSubscription struct {
	StrategyID uuid.UUID
	Symbol     string
	Timeframe  string
}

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
	// Subscriptions are the (symbol, timeframe) pairs that wake this
	// strategy up - read at deploy time by the trigger dispatcher.
	Subscriptions []Subscription
	// Profile selects the dependency set (venv) the wrapper process runs
	// under - see strategy/profiles.go.
	Profile string
	// Token authenticates the wrapper process's calls back into Go
	// (/internal/strategies/{id}/events and /signals). Regenerated on every
	// deploy.
	Token string
	// LastSignal/LastSignalAt record the most recently received, validated
	// signal - persisted for display, not currently acted on (see
	// Service.RecordSignal).
	LastSignal   string
	LastSignalAt *time.Time
}

func (s *Strategy) FileName() string {
	return "Version-" + strconv.FormatUint(s.Version, 10)
}

// LocalDir returns the on-disk directory a strategy's deployed version lives
// in - it holds both UserCodePath (the uploaded file) and WrapperPath (the
// static wrapper entrypoint written fresh on every deploy). It's the single
// source of truth for that path so the write side and read side can't drift
// apart - a previous version of this code wrote and read different paths,
// causing DownloadToDisk to 404.
func (s *Strategy) LocalDir() string {
	return filepath.Join(os.TempDir(), "apex-strategies", s.Name, s.FileName())
}

// UserCodePath is where the exact bytes the user uploaded are written to -
// what MinIO's Upload/Download/DownloadToDisk read and write.
func (s *Strategy) UserCodePath() string {
	return filepath.Join(s.LocalDir(), "user_strategy.py")
}

// WrapperPath is the static wrapper entrypoint next to UserCodePath -
// what the process deployer actually execs (see pywrapper.WriteTo). It
// `import user_strategy`s the file at UserCodePath, relying on Python's own
// script-directory sys.path[0] behavior to resolve it.
func (s *Strategy) WrapperPath() string {
	return filepath.Join(s.LocalDir(), "wrapper.py")
}

func NewStrategy(name string) *Strategy {
	id := uuid.New()
	return &Strategy{
		ID:      id,
		Name:    name,
		Status:  StatusPending,
		Version: 1,
		Profile: "standard",
	}
}

// StrategyDeployed, StrategyCrashed, StrategyStopped and SignalReceived are
// published by Strategy's lifecycle methods below whenever its status
// changes. They carry only the strategy's ID, not its data - a subscriber
// that needs current state pulls it itself (its own store if it owns the
// data, or an API if it doesn't), rather than trusting a payload that may
// already be stale by the time an async handler runs.
type StrategyDeployed struct{ ID uuid.UUID }
type StrategyCrashed struct{ ID uuid.UUID }
type StrategyStopped struct{ ID uuid.UUID }
type SignalReceived struct{ ID uuid.UUID }

// TriggerReady is published by the trigger dispatcher (Service.HandleBar)
// when a live bar matches one of a strategy's subscriptions. Unlike the
// events above, it deliberately does NOT follow the ID-only/pull-don't-push
// convention: a trigger has no queryable "current state" to re-fetch later,
// it's a one-shot push down that strategy's SSE connection, so carrying the
// payload directly is correct here rather than a staleness risk.
type TriggerReady struct {
	StrategyID uuid.UUID
	TriggerID  string
	Symbol     string
	Timeframe  string
}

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

// SignalReceived records a validated signal reported back by the strategy's
// wrapper process and returns the event to publish. It does not act on the
// signal - execution is out of scope for this pass (see design doc Step 6).
func (s *Strategy) ReceivedSignal(signal string, at time.Time) SignalReceived {
	s.LastSignal = signal
	s.LastSignalAt = &at
	return SignalReceived{ID: s.ID}
}
