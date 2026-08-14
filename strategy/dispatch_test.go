package strategy

import (
	"apex/eventbus"
	"apex/strategy/domain"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMatchesBoundary(t *testing.T) {
	tests := []struct {
		name      string
		timeframe string
		t         time.Time
		want      bool
	}{
		{"1Min always matches", "1Min", time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC), true},
		{"empty timeframe treated as 1Min", "", time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC), true},
		{"5Min on boundary", "5Min", time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC), true},
		{"5Min off boundary", "5Min", time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC), false},
		{"15Min on boundary", "15Min", time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC), true},
		{"15Min off boundary", "15Min", time.Date(2026, 1, 1, 10, 20, 0, 0, time.UTC), false},
		{"1H on boundary", "1H", time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), true},
		{"1H off boundary", "1H", time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC), false},
		{"1D on boundary", "1D", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{"1D off boundary", "1D", time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), false},
		{"unknown timeframe never matches", "3Min", time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchesBoundary(tt.timeframe, tt.t); got != tt.want {
				t.Errorf("matchesBoundary(%q, %v) = %v, want %v", tt.timeframe, tt.t, got, tt.want)
			}
		})
	}
}

func TestService_HandleBar_PublishesTriggerForMatchingSubscription(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{
		ID:      strategyID,
		Name:    "test",
		Status:  domain.StatusActive,
		Version: 1,
		Subscriptions: []domain.Subscription{
			{Symbol: "AAPL", Timeframe: "1Min"},
			{Symbol: "MSFT", Timeframe: "5Min"},
		},
	}

	st := newFakeStore(strat)
	bus := eventbus.New(testLogger())
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: bus, triggers: newTriggerTracker()}

	got := make(chan domain.TriggerReady, 4)
	eventbus.Subscribe(bus, func(e domain.TriggerReady) error { got <- e; return nil })

	// AAPL is subscribed at 1Min - any minute matches.
	svc.HandleBar(context.Background(), "AAPL", time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC))

	select {
	case e := <-got:
		if e.StrategyID != strategyID || e.Symbol != "AAPL" || e.Timeframe != "1Min" {
			t.Errorf("got %+v, want trigger for AAPL/1Min/%v", e, strategyID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected a TriggerReady for AAPL, got none")
	}

	// MSFT is subscribed at 5Min - a bar off that boundary must not trigger.
	svc.HandleBar(context.Background(), "MSFT", time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC))
	select {
	case e := <-got:
		t.Fatalf("expected no trigger for MSFT off-boundary bar, got %+v", e)
	case <-time.After(100 * time.Millisecond):
	}

	// A bar for a symbol nobody subscribes to must not trigger either.
	svc.HandleBar(context.Background(), "GOOG", time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC))
	select {
	case e := <-got:
		t.Fatalf("expected no trigger for unsubscribed symbol, got %+v", e)
	case <-time.After(100 * time.Millisecond):
	}

	// MSFT on its 5Min boundary must trigger.
	svc.HandleBar(context.Background(), "MSFT", time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC))
	select {
	case e := <-got:
		if e.StrategyID != strategyID || e.Symbol != "MSFT" || e.Timeframe != "5Min" {
			t.Errorf("got %+v, want trigger for MSFT/5Min/%v", e, strategyID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected a TriggerReady for MSFT on boundary, got none")
	}
}

func TestTriggerTracker_ResolveConsumesEntry(t *testing.T) {
	tt := newTriggerTracker()
	strategyID := uuid.New()

	tt.record("trig-1", strategyID)

	if !tt.resolve("trig-1", strategyID) {
		t.Fatal("resolve() = false, want true for a freshly recorded trigger")
	}
	if tt.resolve("trig-1", strategyID) {
		t.Fatal("resolve() = true on second call, want false - a trigger should only resolve once")
	}
}

func TestTriggerTracker_ResolveRejectsForeignStrategy(t *testing.T) {
	tt := newTriggerTracker()
	tt.record("trig-1", uuid.New())

	if tt.resolve("trig-1", uuid.New()) {
		t.Fatal("resolve() = true for a different strategy ID, want false")
	}
}
