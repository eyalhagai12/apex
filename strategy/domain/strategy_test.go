package domain

import (
	"testing"

	"github.com/google/uuid"
)

func newTestStrategy() *Strategy {
	return &Strategy{
		ID:        uuid.New(),
		Name:      "test",
		Status:    StatusActive,
		LastError: "stale error from a previous run",
	}
}

func TestStrategy_Deployed(t *testing.T) {
	s := newTestStrategy()

	event := s.Deployed("proc-123")

	if s.Status != StatusActive {
		t.Errorf("Status = %q, want %q", s.Status, StatusActive)
	}
	if s.Identifier != "proc-123" {
		t.Errorf("Identifier = %q, want %q", s.Identifier, "proc-123")
	}
	if s.LastError != "" {
		t.Errorf("LastError = %q, want cleared", s.LastError)
	}
	if event.ID != s.ID {
		t.Errorf("event.ID = %v, want %v", event.ID, s.ID)
	}
}

func TestStrategy_Crashed(t *testing.T) {
	s := newTestStrategy()

	event := s.Crashed("exit status 1: traceback...")

	if s.Status != StatusError {
		t.Errorf("Status = %q, want %q", s.Status, StatusError)
	}
	if s.LastError != "exit status 1: traceback..." {
		t.Errorf("LastError = %q, want the crash reason", s.LastError)
	}
	if event.ID != s.ID {
		t.Errorf("event.ID = %v, want %v", event.ID, s.ID)
	}
}

func TestStrategy_Stopped(t *testing.T) {
	s := newTestStrategy()

	event := s.Stopped()

	if s.Status != StatusInactive {
		t.Errorf("Status = %q, want %q", s.Status, StatusInactive)
	}
	if s.LastError != "" {
		t.Errorf("LastError = %q, want cleared", s.LastError)
	}
	if event.ID != s.ID {
		t.Errorf("event.ID = %v, want %v", event.ID, s.ID)
	}
}
