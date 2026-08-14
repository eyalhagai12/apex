// Package runtime is strategy's internal, machine-facing HTTP+SSE API - the
// counterpart to strategy/web (the browser dashboard) but for the wrapper
// processes themselves: an SSE trigger stream and a signal-report callback,
// both loopback-only and bearer-token authenticated. See
// designs/features/strategy_wrapper.md Steps 3/5.
package runtime

import (
	"apex/strategy/domain"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// triggerEvent is the SSE payload pushed to a strategy's wrapper process
// when one of its subscriptions matches an incoming bar.
type triggerEvent struct {
	TriggerID string `json:"trigger_id"`
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
}

// Hub fans domain.TriggerReady events out to whichever SSE connection(s) a
// strategy's wrapper process currently holds open - keyed by strategy ID,
// unlike strategy/web's single shared broadcast hub, since a trigger is
// only ever relevant to the one strategy it was generated for. A strategy
// with no open connection simply drops the trigger - the next matching bar
// re-triggers it.
type Hub struct {
	mu        sync.Mutex
	listeners map[string]map[int]chan triggerEvent
	nextID    int
}

func NewHub() *Hub {
	return &Hub{listeners: make(map[string]map[int]chan triggerEvent)}
}

func (h *Hub) addListener(strategyID string) (int, chan triggerEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	id := h.nextID
	h.nextID++
	ch := make(chan triggerEvent, 16)
	if h.listeners[strategyID] == nil {
		h.listeners[strategyID] = make(map[int]chan triggerEvent)
	}
	h.listeners[strategyID][id] = ch
	return id, ch
}

func (h *Hub) removeListener(strategyID string, id int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	delete(h.listeners[strategyID], id)
	if len(h.listeners[strategyID]) == 0 {
		delete(h.listeners, strategyID)
	}
}

// Send pushes e to every listener currently connected for its StrategyID
// (normally exactly one). Non-blocking, like every other SSE fan-out hub in
// this codebase - a slow/dead client can't block the dispatcher.
func (h *Hub) Send(e domain.TriggerReady) {
	ev := triggerEvent{TriggerID: e.TriggerID, Symbol: e.Symbol, Timeframe: e.Timeframe}

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.listeners[e.StrategyID.String()] {
		select {
		case ch <- ev:
		default:
		}
	}
}

// handleEvents runs the SSE loop for one connection, registered under
// strategyID. Caller is responsible for authenticating the request first.
func (h *Hub) handleEvents(w http.ResponseWriter, r *http.Request, strategyID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	id, ch := h.addListener(strategyID)
	defer h.removeListener(strategyID, id)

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
			fmt.Fprintf(w, "event: trigger\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}
