package strategy

import (
	"apex/internal/domain"
	"apex/internal/eventbus"
	"context"
	"errors"
	"io"
	"log/slog"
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

	svc := &Service{deployer: dep, store: st, log: testLogger(), bus: bus}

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
	svc := &Service{deployer: &fakeDeployer{}, store: st, log: testLogger(), bus: eventbus.New(testLogger())}

	if err := svc.Stop(context.Background(), strategyID); !errors.Is(err, ErrStrategyIsntActive) {
		t.Fatalf("Stop() error = %v, want %v", err, ErrStrategyIsntActive)
	}
}
