package web

import (
	"apex/sse"
	"apex/strategy/domain"
	"encoding/json"
)

// statusEvent is the SSE payload broadcast whenever a strategy's status
// changes (deploy success or a later crash).
type statusEvent struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	LastError string `json:"lastError,omitempty"`
}

func (e statusEvent) EventName() string        { return "status" }
func (e statusEvent) Payload() ([]byte, error) { return json.Marshal(e) }

// eventHub fans strategy status changes out to any number of SSE listeners.
// Unlike marketdata's per-symbol liveSub, this is a single shared,
// broadcast-only hub for the whole strategies list: it doesn't cache the
// last-known state for replay to late subscribers, since a browser tab
// always gets a fully correct list on its initial page load (stratSvc.List)
// - a tab connecting between two broadcasts just keeps showing the state it
// was rendered with, which is still correct.
type eventHub = sse.Hub[statusEvent]

func newEventHub() *eventHub {
	return sse.NewHub[statusEvent]()
}

// broadcast is Mount's strategy.Service notifier callback (see SetNotifier).
func broadcast(hub *eventHub, s *domain.Strategy) {
	hub.Send(statusEvent{ID: s.ID.String(), Status: string(s.Status), LastError: s.LastError})
}
