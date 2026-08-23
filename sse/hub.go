// Package sse is the shared server-sent-events fan-out mechanism used by
// every domain that pushes live updates to a browser tab or a strategy
// wrapper process: strategy/web (status changes), strategy/runtime (trigger
// dispatch) and marketdata/web (live bars/backfill progress). It replaces
// three near-identical hand-rolled hubs (listener map + mutex + nextID +
// SSE write loop, each copy-pasted with a different payload type) with one
// generic implementation. Like eventbus and httputil, it is a plain
// cross-cutting package: no domain knowledge of its own.
package sse

import (
	"fmt"
	"net/http"
	"sync"
)

// Message is the contract a hub's payload type must satisfy. EventName
// supplies the SSE "event:" line and Payload the "data:" line, so the wire
// framing lives with the payload type instead of being reimplemented in
// every domain's write loop. Payload returning already-encoded bytes
// (rather than Hub marshaling T generically) is what lets Event (below)
// carry pre-encoded JSON verbatim for domains that fan out more than one
// named event type through a single hub.
type Message interface {
	EventName() string
	Payload() ([]byte, error)
}

// Event is a ready-made Message for a domain that needs several differently
// named/shaped events flowing through one hub (see marketdata/web's
// bar/backfill_complete/unsubscribed events) rather than one fixed type -
// the alternative to giving every such event its own Go type plus
// EventName/Payload methods.
type Event struct {
	Name string
	Data []byte // pre-encoded, e.g. via json.Marshal; nil is a valid empty payload
}

func (e Event) EventName() string        { return e.Name }
func (e Event) Payload() ([]byte, error) { return e.Data, nil }

// Hub fans messages of type T out to any number of concurrently connected
// SSE listeners - a single broadcast group. A domain that needs several
// independent groups within one hub (e.g. one per strategy ID, so a trigger
// only reaches the strategy it was generated for) uses KeyedHub instead.
type Hub[T Message] struct {
	mu        sync.Mutex
	listeners map[int]chan T
	nextID    int
}

func NewHub[T Message]() *Hub[T] {
	return &Hub[T]{listeners: make(map[int]chan T)}
}

// Send delivers msg to every currently connected listener. Non-blocking: a
// slow or dead client's buffer filling up drops the message for that client
// rather than blocking the sender - every hub this package replaces made
// the same tradeoff, since a dropped live update is harmless (the next one
// supersedes it) while a blocked sender would stall unrelated listeners.
func (h *Hub[T]) Send(msg T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.listeners {
		select {
		case ch <- msg:
		default:
		}
	}
}

// Subscribe registers a new listener and returns its channel plus an
// unsubscribe func the caller must invoke (typically deferred) once done.
// Exposed as a primitive, alongside the ServeHTTP convenience loop, for a
// domain that needs to run its own SSE loop - e.g. to replay synthetic
// state to a newly-connected listener before any live message arrives (see
// marketdata/web's backfill-completion replay).
func (h *Hub[T]) Subscribe() (<-chan T, func()) {
	h.mu.Lock()
	id := h.nextID
	h.nextID++
	ch := make(chan T, 16)
	h.listeners[id] = ch
	h.mu.Unlock()

	unsubscribe := func() {
		h.mu.Lock()
		delete(h.listeners, id)
		h.mu.Unlock()
	}
	return ch, unsubscribe
}

// Len reports the number of currently connected listeners - used by
// KeyedHub to prune a key's group once its last listener disconnects.
func (h *Hub[T]) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.listeners)
}

// ServeHTTP runs the SSE loop for one connection: subscribes, streams every
// message Send delivers, and unsubscribes once the request's context is
// done. It's the common case with no replay-on-connect needed, and its
// signature matches http.Handler so a Hub can be mounted directly, e.g.
// mux.Handle("GET /web/events", hub).
func (h *Hub[T]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch, unsubscribe := h.Subscribe()
	defer unsubscribe()
	Serve(w, r, ch, nil)
}

// KeyedHub is Hub partitioned into independent listener groups by key K - a
// message Sent under key k reaches only listeners currently registered
// under that same key. A key's group is created on its first listener and
// pruned once its last listener disconnects, so a KeyedHub never
// accumulates state for keys nobody is listening to, and Send on a key with
// no listeners is simply a no-op (the next matching event re-sends).
type KeyedHub[K comparable, T Message] struct {
	mu   sync.Mutex
	hubs map[K]*Hub[T]
}

func NewKeyedHub[K comparable, T Message]() *KeyedHub[K, T] {
	return &KeyedHub[K, T]{hubs: make(map[K]*Hub[T])}
}

// hubFor returns key's listener group, creating it first if create is true
// and it doesn't exist yet - or nil if it doesn't exist and create is
// false.
func (kh *KeyedHub[K, T]) hubFor(key K, create bool) *Hub[T] {
	kh.mu.Lock()
	defer kh.mu.Unlock()

	h, ok := kh.hubs[key]
	if !ok {
		if !create {
			return nil
		}
		h = NewHub[T]()
		kh.hubs[key] = h
	}
	return h
}

// Send delivers msg to every listener currently registered under key.
func (kh *KeyedHub[K, T]) Send(key K, msg T) {
	if h := kh.hubFor(key, false); h != nil {
		h.Send(msg)
	}
}

// ServeHTTP runs the SSE loop for one connection registered under key,
// creating key's listener group on first use and pruning it once the last
// listener for key disconnects.
func (kh *KeyedHub[K, T]) ServeHTTP(w http.ResponseWriter, r *http.Request, key K) {
	h := kh.hubFor(key, true)

	ch, unsubscribe := h.Subscribe()
	defer func() {
		unsubscribe()
		kh.mu.Lock()
		if h.Len() == 0 {
			delete(kh.hubs, key)
		}
		kh.mu.Unlock()
	}()

	Serve(w, r, ch, nil)
}

// WriteEvent writes one SSE event as "event: name\ndata: data\n\n" to w and
// flushes. Exposed for an onConnect replay callback passed to Serve; Serve
// itself uses this for every message it forwards from ch.
func WriteEvent(w http.ResponseWriter, flusher http.Flusher, name string, data []byte) {
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	flusher.Flush()
}

// Serve writes SSE headers, optionally calls onConnect to let the caller
// replay synthetic state before any live message arrives, then forwards
// every message from ch as one SSE event (via WriteEvent) until r's context
// is done. Hub.ServeHTTP is this with onConnect nil; a domain that needs
// the replay hook (see marketdata/web) subscribes to its own Hub directly
// and calls Serve itself instead of Hub.ServeHTTP.
func Serve[T Message](w http.ResponseWriter, r *http.Request, ch <-chan T, onConnect func(w http.ResponseWriter, flusher http.Flusher)) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Flush immediately so the client's connection opens (EventSource's
	// onopen, or an http.Get's headers) as soon as it's accepted, rather
	// than staying invisibly pending until the first event - Go's
	// ResponseWriter otherwise defers even the status line until the first
	// Write. None of the three hand-rolled hubs this replaces did this.
	flusher.Flush()

	if onConnect != nil {
		onConnect(w, flusher)
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			data, err := msg.Payload()
			if err != nil {
				continue
			}
			WriteEvent(w, flusher, msg.EventName(), data)
		}
	}
}
