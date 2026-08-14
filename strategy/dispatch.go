package strategy

import (
	"apex/eventbus"
	"apex/metrics"
	"apex/strategy/domain"
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

var (
	ErrUnauthorized   = errors.New("unauthorized")
	ErrUnknownTrigger = errors.New("unknown or already-answered trigger")
)

// triggerTTL bounds how long an outstanding trigger is considered valid -
// long enough for a slow strategy process to respond, short enough that a
// process which never answers can't leak the tracker forever.
const triggerTTL = 5 * time.Minute

type triggerRecord struct {
	StrategyID uuid.UUID
	SentAt     time.Time
}

// triggerTracker holds in-memory trigger_id -> outstanding/answered state.
// A Go restart drops in-flight triggers - acceptable since the next
// matching bar re-triggers the same strategy anyway.
type triggerTracker struct {
	mu   sync.Mutex
	byID map[string]triggerRecord
}

func newTriggerTracker() *triggerTracker {
	return &triggerTracker{byID: make(map[string]triggerRecord)}
}

// record stores triggerID as outstanding for strategyID, lazily evicting
// any entries older than triggerTTL first so a strategy that never answers
// can't leak the map forever.
func (t *triggerTracker) record(triggerID string, strategyID uuid.UUID) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	for id, rec := range t.byID {
		if now.Sub(rec.SentAt) > triggerTTL {
			delete(t.byID, id)
		}
	}
	t.byID[triggerID] = triggerRecord{StrategyID: strategyID, SentAt: now}
}

// resolve validates that triggerID is outstanding and belongs to
// strategyID, then removes it - a trigger can only be answered once, which
// rejects replayed/stale signals.
func (t *triggerTracker) resolve(triggerID string, strategyID uuid.UUID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	rec, ok := t.byID[triggerID]
	if !ok || rec.StrategyID != strategyID {
		return false
	}
	delete(t.byID, triggerID)
	return true
}

// matchesBoundary reports whether a bar timestamped t should trigger a
// subscription at the given timeframe. Live bars are always 1-minute -
// marketdata doesn't stream other resolutions (see the design doc's
// timeframe note) - so a higher timeframe is read as "trigger only on the
// 1Min bars that land on this timeframe's boundary", the only sense in
// which marketdata can deliver it today.
func matchesBoundary(timeframe string, t time.Time) bool {
	switch timeframe {
	case "", "1Min":
		return true
	case "5Min":
		return t.Minute()%5 == 0
	case "15Min":
		return t.Minute()%15 == 0
	case "1H":
		return t.Minute() == 0
	case "1D":
		return t.Hour() == 0 && t.Minute() == 0
	default:
		return false
	}
}

// HandleBar is subscribed (in main.go) to marketdata's BarIngested event.
// For every active strategy subscribed to symbol at a timeframe t lands on,
// it records a new outstanding trigger and publishes domain.TriggerReady -
// strategy/runtime's Hub subscribes to that and pushes it down the
// strategy's SSE connection.
func (s *Service) HandleBar(ctx context.Context, symbol string, t time.Time) {
	subs, err := s.store.ListAllActiveSubscriptions(ctx)
	if err != nil {
		s.log.Error("list active subscriptions for dispatch", slog.String("symbol", symbol), slog.Any("error", err))
		return
	}

	for _, sub := range subs {
		if sub.Symbol != symbol || !matchesBoundary(sub.Timeframe, t) {
			continue
		}

		triggerID := uuid.NewString()
		s.triggers.record(triggerID, sub.StrategyID)

		metrics.TriggersSent.WithLabelValues(symbol).Inc()
		eventbus.Publish(s.bus, domain.TriggerReady{
			StrategyID: sub.StrategyID,
			TriggerID:  triggerID,
			Symbol:     sub.Symbol,
			Timeframe:  sub.Timeframe,
		})
	}
}

// Authenticate validates token against the token issued to strategyId at
// its last deploy, in constant time (this is a bearer-token comparison).
func (s *Service) Authenticate(ctx context.Context, strategyId uuid.UUID, token string) (*domain.Strategy, error) {
	strat, err := s.store.Get(ctx, strategyId)
	if err != nil {
		return nil, err
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(strat.Token)) != 1 {
		return nil, ErrUnauthorized
	}
	return strat, nil
}

// RecordSignal validates a signal reported back by a strategy's wrapper
// process - token must match the one issued at deploy time, and triggerId
// must be an outstanding trigger actually sent to this strategy (rejecting
// forged/replayed/stale signals, i.e. a strategy can't emit signals
// off-cadence). On success it persists the signal and publishes
// domain.SignalReceived. It does not act on the signal - execution is out
// of scope for this pass (see design doc Step 6).
func (s *Service) RecordSignal(ctx context.Context, strategyId uuid.UUID, token, triggerId, signal string) error {
	strat, err := s.Authenticate(ctx, strategyId, token)
	if err != nil {
		return err
	}

	if !s.triggers.resolve(triggerId, strategyId) {
		return ErrUnknownTrigger
	}

	event := strat.ReceivedSignal(signal, time.Now())
	if err := s.store.Save(ctx, strat); err != nil {
		return err
	}

	metrics.SignalsReceived.WithLabelValues(strategyId.String()).Inc()
	eventbus.Publish(s.bus, event)

	return nil
}
