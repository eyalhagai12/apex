package strategy

import (
	"apex/eventbus"
	"apex/strategy/domain"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeDeployer satisfies the deployer interface without touching a real
// process.
type fakeDeployer struct {
	teardownErr error
	torndown    []string
}

func (f *fakeDeployer) Deploy(context.Context, *domain.Strategy, func(error, string)) (string, error) {
	return "fake-proc", nil
}

func (f *fakeDeployer) Teardown(_ context.Context, identifier string) error {
	f.torndown = append(f.torndown, identifier)
	return f.teardownErr
}

// fakeStore satisfies the store interface with an in-memory map.
type fakeStore struct {
	mu    sync.Mutex
	byID  map[uuid.UUID]*domain.Strategy
	saved []*domain.Strategy
}

func newFakeStore(strategies ...*domain.Strategy) *fakeStore {
	s := &fakeStore{byID: make(map[uuid.UUID]*domain.Strategy)}
	for _, st := range strategies {
		s.byID[st.ID] = st
	}
	return s
}

func (f *fakeStore) Save(_ context.Context, s *domain.Strategy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *s
	f.byID[s.ID] = &cp
	f.saved = append(f.saved, &cp)
	return nil
}

func (f *fakeStore) Delete(_ context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byID, id)
	return nil
}

func (f *fakeStore) Get(_ context.Context, id uuid.UUID) (*domain.Strategy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.byID[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *s
	return &cp, nil
}

func (f *fakeStore) List(context.Context) ([]*domain.Strategy, error) {
	return nil, nil
}

func (f *fakeStore) ListAllActiveSubscriptions(context.Context) ([]domain.ActiveSubscription, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var subs []domain.ActiveSubscription
	for _, s := range f.byID {
		if s.Status != domain.StatusActive {
			continue
		}
		for _, sub := range s.Subscriptions {
			subs = append(subs, domain.ActiveSubscription{StrategyID: s.ID, Symbol: sub.Symbol, Timeframe: sub.Timeframe})
		}
	}
	return subs, nil
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestService_Stop(t *testing.T) {
	strategyID := uuid.New()
	active := &domain.Strategy{
		ID:         strategyID,
		Name:       "test",
		Status:     domain.StatusActive,
		Version:    1,
		Identifier: "fake-proc",
	}

	st := newFakeStore(active)
	dep := &fakeDeployer{}
	bus := eventbus.New(testLogger())

	got := make(chan domain.StrategyStopped, 1)
	eventbus.Subscribe(bus, func(e domain.StrategyStopped) error {
		got <- e
		return nil
	})

	svc := &Service{deployer: dep, store: st, log: testLogger(), bus: bus, triggers: newTriggerTracker()}

	if err := svc.Stop(context.Background(), strategyID); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}

	if len(dep.torndown) != 1 || dep.torndown[0] != "fake-proc" {
		t.Fatalf("Teardown calls = %v, want one call for fake-proc", dep.torndown)
	}

	saved, err := st.Get(context.Background(), strategyID)
	if err != nil {
		t.Fatalf("Get() after Stop() error = %v", err)
	}
	if saved.Status != domain.StatusInactive {
		t.Errorf("Status after Stop() = %q, want %q (bug: Stop() used to leave it Active)", saved.Status, domain.StatusInactive)
	}

	select {
	case e := <-got:
		if e.ID != strategyID {
			t.Errorf("published event ID = %v, want %v", e.ID, strategyID)
		}
	case <-time.After(time.Second):
		t.Error("Stop() did not publish a StrategyStopped event (bug: Stop() used to never notify)")
	}
}

func TestService_Stop_NotActive(t *testing.T) {
	strategyID := uuid.New()
	inactive := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusInactive, Version: 1}

	st := newFakeStore(inactive)
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger()), triggers: newTriggerTracker()}

	if err := svc.Stop(context.Background(), strategyID); !errors.Is(err, ErrStrategyIsntActive) {
		t.Fatalf("Stop() error = %v, want %v", err, ErrStrategyIsntActive)
	}
}

func TestService_RecordSignal(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusActive, Version: 1, Token: "correct-token"}

	st := newFakeStore(strat)
	bus := eventbus.New(testLogger())
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: bus, triggers: newTriggerTracker()}

	got := make(chan domain.SignalReceived, 1)
	eventbus.Subscribe(bus, func(e domain.SignalReceived) error { got <- e; return nil })

	svc.triggers.record("trig-1", strategyID)

	if err := svc.RecordSignal(context.Background(), strategyID, "correct-token", "trig-1", "buy"); err != nil {
		t.Fatalf("RecordSignal() error = %v", err)
	}

	saved, err := st.Get(context.Background(), strategyID)
	if err != nil {
		t.Fatalf("Get() after RecordSignal() error = %v", err)
	}
	if saved.LastSignal != "buy" {
		t.Errorf("LastSignal = %q, want %q", saved.LastSignal, "buy")
	}

	select {
	case e := <-got:
		if e.ID != strategyID {
			t.Errorf("published event ID = %v, want %v", e.ID, strategyID)
		}
	case <-time.After(time.Second):
		t.Error("RecordSignal() did not publish a SignalReceived event")
	}
}

func TestService_RecordSignal_WrongToken(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusActive, Version: 1, Token: "correct-token"}

	st := newFakeStore(strat)
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger()), triggers: newTriggerTracker()}
	svc.triggers.record("trig-1", strategyID)

	err := svc.RecordSignal(context.Background(), strategyID, "wrong-token", "trig-1", "buy")
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("RecordSignal() error = %v, want %v", err, ErrUnauthorized)
	}
}

func TestService_RecordSignal_UnknownTrigger(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusActive, Version: 1, Token: "correct-token"}

	st := newFakeStore(strat)
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger()), triggers: newTriggerTracker()}
	// No trigger recorded - simulates a replayed/forged/stale trigger_id.

	err := svc.RecordSignal(context.Background(), strategyID, "correct-token", "trig-1", "buy")
	if !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("RecordSignal() error = %v, want %v", err, ErrUnknownTrigger)
	}
}

func TestService_RecordSignal_TriggerAnsweredOnce(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusActive, Version: 1, Token: "correct-token"}

	st := newFakeStore(strat)
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger()), triggers: newTriggerTracker()}
	svc.triggers.record("trig-1", strategyID)

	if err := svc.RecordSignal(context.Background(), strategyID, "correct-token", "trig-1", "buy"); err != nil {
		t.Fatalf("first RecordSignal() error = %v", err)
	}
	// Replaying the same trigger_id must be rejected - it was consumed.
	if err := svc.RecordSignal(context.Background(), strategyID, "correct-token", "trig-1", "sell"); !errors.Is(err, ErrUnknownTrigger) {
		t.Fatalf("replayed RecordSignal() error = %v, want %v", err, ErrUnknownTrigger)
	}
}

// TestWriteLocal_WritesUserCodeAndWrapperSideBySide guards the "adjacent +
// imported, not text-spliced" wrapper composition (see the design doc):
// writeLocal must put the uploaded bytes at UserCodePath and a working
// wrapper.py at WrapperPath, side by side, and return WrapperPath as the
// thing to actually exec.
func TestWriteLocal_WritesUserCodeAndWrapperSideBySide(t *testing.T) {
	strat := domain.NewStrategy("writelocal-test-" + uuid.NewString())
	t.Cleanup(func() { os.RemoveAll(strat.LocalDir()) })

	code := []byte("def generate_signal(bars):\n    pass\n")

	got, err := writeLocal(strat, code)
	if err != nil {
		t.Fatalf("writeLocal() error = %v", err)
	}
	if got != strat.WrapperPath() {
		t.Errorf("writeLocal() returned %q, want %q", got, strat.WrapperPath())
	}

	userCode, err := os.ReadFile(strat.UserCodePath())
	if err != nil {
		t.Fatalf("read UserCodePath: %v", err)
	}
	if string(userCode) != string(code) {
		t.Errorf("UserCodePath content = %q, want %q", userCode, code)
	}

	wrapperCode, err := os.ReadFile(strat.WrapperPath())
	if err != nil {
		t.Fatalf("read WrapperPath: %v", err)
	}
	if !strings.Contains(string(wrapperCode), "import user_strategy") {
		t.Errorf("WrapperPath content doesn't import user_strategy: %q", wrapperCode)
	}
}

func TestService_deploy_GeneratesFreshTokenEachTime(t *testing.T) {
	strategyID := uuid.New()
	strat := &domain.Strategy{ID: strategyID, Name: "test", Status: domain.StatusInactive, Version: 1}

	st := newFakeStore(strat)
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger()), triggers: newTriggerTracker()}

	if err := svc.deploy(context.Background(), strat); err != nil {
		t.Fatalf("deploy() error = %v", err)
	}
	first := strat.Token
	if first == "" {
		t.Fatal("deploy() left Token empty")
	}

	if err := svc.deploy(context.Background(), strat); err != nil {
		t.Fatalf("second deploy() error = %v", err)
	}
	if strat.Token == first {
		t.Error("deploy() reused the previous token, want a fresh one each deploy")
	}
}
