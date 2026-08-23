// Package runtime is strategy's internal, machine-facing HTTP+SSE API - the
// counterpart to strategy/web (the browser dashboard) but for the wrapper
// processes themselves: an SSE trigger stream and a signal-report callback,
// both loopback-only and bearer-token authenticated. See
// designs/features/strategy_wrapper.md Steps 3/5.
package runtime

import (
	"apex/sse"
	"apex/strategy/domain"
	"encoding/json"

	"github.com/google/uuid"
)

// triggerEvent is the SSE payload pushed to a strategy's wrapper process
// when one of its subscriptions matches an incoming bar.
type triggerEvent struct {
	TriggerID string `json:"trigger_id"`
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
}

func (e triggerEvent) EventName() string        { return "trigger" }
func (e triggerEvent) Payload() ([]byte, error) { return json.Marshal(e) }

// Hub fans domain.TriggerReady events out to whichever SSE connection(s) a
// strategy's wrapper process currently holds open - keyed by strategy ID,
// unlike strategy/web's single shared broadcast hub, since a trigger is
// only ever relevant to the one strategy it was generated for. A strategy
// with no open connection simply drops the trigger - the next matching bar
// re-triggers it.
type Hub = sse.KeyedHub[uuid.UUID, triggerEvent]

func NewHub() *Hub {
	return sse.NewKeyedHub[uuid.UUID, triggerEvent]()
}

// send is a thin adapter from domain.TriggerReady to the sse.Message hub
// expects - Mount wires it as the eventbus subscriber.
func send(hub *Hub, e domain.TriggerReady) {
	hub.Send(e.StrategyID, triggerEvent{TriggerID: e.TriggerID, Symbol: e.Symbol, Timeframe: e.Timeframe})
}
