package web

import (
	"apex/internal/domain"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// statusEvent is the SSE payload broadcast whenever a strategy's status
// changes (deploy success or a later crash).
type statusEvent struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	LastError string `json:"lastError,omitempty"`
}

// eventHub fans strategy status changes out to any number of SSE listeners.
// Unlike marketdata's per-symbol liveSub, this is a single shared,
// broadcast-only hub for the whole strategies list: it doesn't cache the
// last-known state for replay to late subscribers, since a browser tab
// always gets a fully correct list on its initial page load (stratSvc.List)
// - a tab connecting between two broadcasts just keeps showing the state it
// was rendered with, which is still correct.
type eventHub struct {
	mu        sync.Mutex
	listeners map[int]chan statusEvent
	nextID    int
}

func newEventHub() *eventHub {
	return &eventHub{listeners: make(map[int]chan statusEvent)}
}

func (h *eventHub) addListener() (int, chan statusEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.nextID
	h.nextID++
	ch := make(chan statusEvent, 16)
	h.listeners[id] = ch
	return id, ch
}

func (h *eventHub) removeListener(id int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.listeners, id)
}

// Broadcast is strategy.Service's notifier callback (see SetNotifier).
func (h *eventHub) Broadcast(s *domain.Strategy) {
	ev := statusEvent{ID: s.ID.String(), Status: string(s.Status), LastError: s.LastError}

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.listeners {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (h *eventHub) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	id, ch := h.addListener()
	defer h.removeListener(id)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: status\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}
