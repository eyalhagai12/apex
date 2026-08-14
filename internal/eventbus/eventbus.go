// Package eventbus is a small in-process, typesafe publish/subscribe bus.
// It is pure transport: it knows nothing about any domain type, and any
// package may safely import it (including across module boundaries) without
// coupling to a specific event's producer or consumer.
package eventbus

import (
	"fmt"
	"log/slog"
	"reflect"
	"sync"
)

// handler wraps a subscriber's typed callback so it can be stored alongside
// handlers for other event types.
type handler func(any) error

// Bus dispatches published events to every subscriber registered for that
// event's concrete type. It is safe for concurrent use.
type Bus struct {
	mu   sync.RWMutex
	subs map[reflect.Type][]handler
	log  *slog.Logger
}

// New creates a Bus. log is used to report subscriber errors and panics,
// which Publish never surfaces to the caller.
func New(log *slog.Logger) *Bus {
	return &Bus{
		subs: make(map[reflect.Type][]handler),
		log:  log,
	}
}

// Subscribe registers handler to be called for every event of type E
// published after this call. Multiple handlers may subscribe to the same
// E; all of them are called on every Publish. There is no Unsubscribe -
// subscriptions are expected to be set up once at startup.
func Subscribe[E any](b *Bus, fn func(E) error) {
	t := eventType[E]()

	wrapped := func(v any) error {
		e, ok := v.(E)
		if !ok {
			return fmt.Errorf("eventbus: handler for %s got %T", t, v)
		}
		return fn(e)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[t] = append(b.subs[t], wrapped)
}

// Publish dispatches event to every subscriber registered for type E, one
// goroutine per handler. It never blocks on a handler and never drops an
// event for lack of subscribers. A handler's returned error, or a recovered
// panic, is logged by the bus and does not affect delivery to other
// handlers.
func Publish[E any](b *Bus, event E) {
	t := eventType[E]()

	b.mu.RLock()
	handlers := append([]handler(nil), b.subs[t]...)
	b.mu.RUnlock()

	for _, h := range handlers {
		go b.dispatch(t, h, event)
	}
}

// dispatch runs a single handler, recovering a panic and logging both a
// panic and a returned error so a broken subscriber can neither crash the
// publisher nor block delivery to other subscribers.
func (b *Bus) dispatch(t reflect.Type, h handler, event any) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("eventbus: handler panicked",
				slog.String("event_type", t.String()), slog.Any("panic", r))
		}
	}()

	if err := h(event); err != nil {
		b.log.Error("eventbus: handler returned error",
			slog.String("event_type", t.String()), slog.Any("error", err))
	}
}

func eventType[E any]() reflect.Type {
	return reflect.TypeOf((*E)(nil)).Elem()
}
