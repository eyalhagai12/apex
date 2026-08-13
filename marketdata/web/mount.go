package web

import (
	"apex/internal/domain"
	"apex/internal/httputil"
	"apex/marketdata"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// errAlreadySubscribed is returned by getOrCreate when symbol/tf is already
// active. It is not a failure - handleSubscribe turns it into a 409 so the
// client's fetch/htmx swap is a no-op and no duplicate panel is added.
var errAlreadySubscribed = errors.New("already subscribed")

// errNotSubscribed is returned by Unsubscribe when symbol has no active
// subscription to remove.
var errNotSubscribed = errors.New("not subscribed")

type sseEvent struct {
	name string
	data []byte
}

type backfillEvent struct {
	Bars int    `json:"bars"`
	Err  string `json:"error,omitempty"`
}

// liveSub tracks one active symbol/timeframe subscription and fans its live
// bars and backfill-completion event out to any number of SSE listeners.
type liveSub struct {
	key    string
	cancel context.CancelFunc

	mu               sync.Mutex
	listeners        map[int]chan sseEvent
	nextID           int
	backfilled       bool
	lastBackfillBars int
	lastBackfillErr  string
}

func (s *liveSub) addListener() (int, chan sseEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextID
	s.nextID++
	ch := make(chan sseEvent, 16)
	s.listeners[id] = ch
	return id, ch
}

func (s *liveSub) removeListener(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.listeners, id)
}

func (s *liveSub) snapshotBackfill() (bool, int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backfilled, s.lastBackfillBars, s.lastBackfillErr
}

func (s *liveSub) markBackfilled(bars int, errStr string) {
	s.mu.Lock()
	s.backfilled = true
	s.lastBackfillBars = bars
	s.lastBackfillErr = errStr
	s.mu.Unlock()
}

func (s *liveSub) broadcast(name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.listeners {
		select {
		case ch <- sseEvent{name: name, data: data}:
		default:
		}
	}
}

// Dashboard holds the set of active symbol/timeframe subscriptions backing
// the web dashboard. Subscriptions are keyed by (symbol, timeframe), persisted
// to the database, and restored on startup (subscribing to an already-active
// key is rejected with errAlreadySubscribed instead of creating a duplicate).
type Dashboard struct {
	mkdata *marketdata.Module
	log    *slog.Logger
	ctx    context.Context // server-lifetime base context, not any single request's

	backfillWindow time.Duration

	mu   sync.Mutex
	subs map[string]*liveSub
}

// Mount registers marketdata's own htmx routes (subscribe, unsubscribe, SSE,
// bars) and returns the Dashboard handle so a composition root can pull the
// active subscription list to render alongside other domains' fragments.
// backfillWindow controls how far back a new subscription's async historical
// backfill reaches (see getOrCreate).
func Mount(mux *http.ServeMux, log *slog.Logger, mkdata *marketdata.Module, baseCtx context.Context, backfillWindow time.Duration) *Dashboard {
	d := &Dashboard{mkdata: mkdata, log: log, ctx: baseCtx, subs: make(map[string]*liveSub), backfillWindow: backfillWindow}
	d.restoreSubscriptions()

	mux.HandleFunc("POST /web/subscribe", d.handleSubscribe)
	mux.HandleFunc("DELETE /web/subscribe/{symbol}", d.handleUnsubscribe)
	mux.HandleFunc("GET /web/events", d.handleEvents)
	mux.HandleFunc("GET /web/bars", d.handleBars)

	return d
}

// Active returns the currently active symbol/timeframe subscriptions, sorted
// by symbol then timeframe, for rendering into a page.
func (d *Dashboard) Active() []domain.Subscription {
	d.mu.Lock()
	keys := make([]string, 0, len(d.subs))
	for k := range d.subs {
		keys = append(keys, k)
	}
	d.mu.Unlock()

	sort.Slice(keys, func(i, j int) bool {
		return keys[i] < keys[j]
	})

	active := make([]domain.Subscription, len(keys))
	for i, k := range keys {
		active[i] = domain.Subscription{Symbol: k}
	}
	return active
}

// startLiveSubscription starts live streaming for symbol/tf and registers it
// in d.subs. It does not touch backfill or persistence beyond what
// Module.Subscribe already does - callers decide whether a backfill is
// needed (a brand-new subscription) or not (restoring one from the DB).
func (d *Dashboard) startLiveSubscription(symbol string) (*liveSub, context.Context, error) {
	key := symbol
	subCtx, cancel := context.WithCancel(d.ctx)
	sub := &liveSub{key: key, cancel: cancel, listeners: make(map[int]chan sseEvent)}

	if err := d.mkdata.Subscribe(subCtx, symbol, func(bar domain.Bar) {
		data, err := json.Marshal(toChartBar(bar))
		if err != nil {
			return
		}
		sub.broadcast("bar", data)
	}); err != nil {
		cancel()
		return nil, nil, err
	}

	d.mu.Lock()
	d.subs[key] = sub
	d.mu.Unlock()

	return sub, subCtx, nil
}

// teardown removes symbol from d.subs and unsubscribes it (deleting its
// persisted subscription and stored bars) - used both when a subscription
// turns out to be for a symbol with no data (bad ticker or genuinely empty
// range) and for a user-initiated Unsubscribe, so it doesn't linger as a dead
// live subscription or get restored again on the next restart.
//
// It broadcasts a terminal "unsubscribed" SSE event before removing sub from
// d.subs, so any browser tab with an open EventSource for symbol closes it
// instead of going silently idle - handleEvents' serving loop only observes
// the request's own context, not sub's internal subCtx, so nothing else
// would prompt already-open connections to close.
//
// Module.Unsubscribe runs on d.ctx, not sub's own subCtx, since sub.cancel()
// (called last) would otherwise make that context dead before Unsubscribe's
// DB/provider calls complete.
func (d *Dashboard) teardown(symbol string, sub *liveSub) error {
	sub.broadcast("unsubscribed", nil)

	d.mu.Lock()
	delete(d.subs, symbol)
	d.mu.Unlock()

	err := d.mkdata.Unsubscribe(d.ctx, symbol)
	sub.cancel()
	return err
}

// Unsubscribe removes symbol's active subscription, if any, tearing down its
// live stream and deleting its persisted subscription row and stored bars.
// Returns errNotSubscribed if symbol has no active subscription.
func (d *Dashboard) Unsubscribe(symbol string) error {
	d.mu.Lock()
	sub, ok := d.subs[symbol]
	d.mu.Unlock()
	if !ok {
		return errNotSubscribed
	}
	return d.teardown(symbol, sub)
}

// restoreSubscriptions re-establishes live streaming for every subscription
// persisted in the database, without re-running a backfill (historical data
// was already seeded the first time each symbol/tf was subscribed). It runs
// once, synchronously, before Mount registers any HTTP handlers, so d.subs
// is fully populated before the server can receive traffic.
//
// Persisted subscriptions with no stored bars (a stale row from a bad symbol
// subscribed before dead subscriptions were torn down) are skipped and
// cleaned up here instead of being restored, so they never reappear.
func (d *Dashboard) restoreSubscriptions() {
	subs, err := d.mkdata.ListSubscriptions(d.ctx)
	if err != nil {
		d.log.Error("list persisted subscriptions", slog.Any("error", err))
		return
	}

	for _, s := range subs {
		bars, err := d.mkdata.ListBars(d.ctx, s.Symbol, "1Min")
		if err != nil {
			d.log.Error("check stored bars for restore", slog.String("symbol", s.Symbol), slog.Any("error", err))
			continue
		}
		if len(bars) == 0 {
			d.log.Warn("skipping restore, no stored bars", slog.String("symbol", s.Symbol))
			if err := d.mkdata.Unsubscribe(d.ctx, s.Symbol); err != nil {
				d.log.Error("cleanup stale subscription", slog.String("symbol", s.Symbol), slog.Any("error", err))
			}
			continue
		}

		sub, _, err := d.startLiveSubscription(s.Symbol)
		if err != nil {
			d.log.Error("restore subscription", slog.String("symbol", s.Symbol), slog.Any("error", err))
			continue
		}
		sub.markBackfilled(len(bars), "")
		d.log.Info("restored subscription", slog.String("symbol", s.Symbol), slog.Int("n_bars", len(bars)))
	}
}

// getOrCreate starts a new subscription for symbol/tf: live streaming
// immediately, plus an async historical backfill (covering d.backfillWindow)
// in the background. If symbol/tf is already subscribed, it returns
// errAlreadySubscribed instead of touching the existing subscription.
func (d *Dashboard) getOrCreate(symbol string) (*liveSub, error) {
	key := symbol

	d.mu.Lock()
	if _, ok := d.subs[key]; ok {
		d.mu.Unlock()
		return nil, errAlreadySubscribed
	}
	d.mu.Unlock()

	sub, subCtx, err := d.startLiveSubscription(symbol)
	if err != nil {
		return nil, err
	}

	end := time.Now()
	start := end.Add(-d.backfillWindow)
	d.mkdata.Backfill(subCtx, symbol, start, end, func(res marketdata.BackfillResult) {
		errStr := ""
		if res.Err != nil {
			errStr = res.Err.Error()
		}
		sub.markBackfilled(res.NumBars, errStr)
		if data, err := json.Marshal(backfillEvent{Bars: res.NumBars, Err: errStr}); err == nil {
			sub.broadcast("backfill_complete", data)
		}
		if res.Err != nil {
			if err := d.teardown(symbol, sub); err != nil {
				d.log.Error("teardown after failed backfill", slog.String("symbol", symbol), slog.Any("error", err))
			}
		}
	})

	return sub, nil
}

func (d *Dashboard) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		if renderErr := SubscribeError("invalid form data").Render(r.Context(), w); renderErr != nil {
			d.log.Error("render subscribe error", slog.Any("error", renderErr))
		}
		return
	}

	symbol := strings.ToUpper(strings.TrimSpace(r.FormValue("symbol")))

	if symbol == "" {
		if err := SubscribeError("symbol is required").Render(r.Context(), w); err != nil {
			d.log.Error("render subscribe error", slog.Any("error", err))
		}
		return
	}

	if _, err := d.getOrCreate(symbol); err != nil {
		if errors.Is(err, errAlreadySubscribed) {
			// Non-2xx: htmx's default swap only applies to successful
			// responses, so this is a no-op on the client - no duplicate
			// panel is added.
			http.Error(w, "already subscribed", http.StatusConflict)
			return
		}
		d.log.Error("subscribe", slog.String("symbol", symbol), slog.Any("error", err))
		if renderErr := SubscribeError(fmt.Sprintf("failed to subscribe to %s: %v", symbol, err)).Render(r.Context(), w); renderErr != nil {
			d.log.Error("render subscribe error", slog.Any("error", renderErr))
		}
		return
	}

	if err := ChartPanel(symbol, "1Min").Render(r.Context(), w); err != nil {
		d.log.Error("render chart panel", slog.Any("error", err))
	}
}

// handleUnsubscribe removes symbol's active subscription (deleting its
// persisted subscription row and stored bars) and, on success, renders an
// htmx out-of-band update for the ticker strip so it drops the symbol
// immediately. It never returns a 2xx unless the unsubscribe actually
// succeeded, so the client's hx-swap only removes the chart panel when the
// underlying state was actually removed.
func (d *Dashboard) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	symbol := strings.ToUpper(strings.TrimSpace(r.PathValue("symbol")))

	if err := d.Unsubscribe(symbol); err != nil {
		if errors.Is(err, errNotSubscribed) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		d.log.Error("unsubscribe", slog.String("symbol", symbol), slog.Any("error", err))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	if err := TickerOOB(d.Active()).Render(r.Context(), w); err != nil {
		d.log.Error("render ticker oob", slog.Any("error", err))
	}
}

func (d *Dashboard) handleEvents(w http.ResponseWriter, r *http.Request) {
	symbol := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("symbol")))

	d.mu.Lock()
	sub, ok := d.subs[symbol]
	d.mu.Unlock()
	if !ok {
		http.Error(w, "not subscribed", http.StatusNotFound)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	id, ch := sub.addListener()
	defer sub.removeListener(id)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	if backfilled, bars, errStr := sub.snapshotBackfill(); backfilled {
		if data, err := json.Marshal(backfillEvent{Bars: bars, Err: errStr}); err == nil {
			fmt.Fprintf(w, "event: backfill_complete\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data)
			flusher.Flush()
		}
	}
}

func (d *Dashboard) handleBars(w http.ResponseWriter, r *http.Request) {
	symbol := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("symbol")))
	tf := r.URL.Query().Get("timeframe")

	bars, err := d.mkdata.ListBars(r.Context(), symbol, tf)
	if err != nil {
		if errors.Is(err, marketdata.ErrUnsupportedInterval) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.log.Error("list bars", slog.String("symbol", symbol), slog.String("tf", tf), slog.Any("error", err))
		http.Error(w, "failed to load bars", http.StatusInternalServerError)
		return
	}

	out := make([]chartBar, 0, len(bars))
	for _, b := range bars {
		out = append(out, toChartBar(b))
	}
	if err := httputil.WriteJSON(w, out, http.StatusOK); err != nil {
		d.log.Error("write bars response", slog.Any("error", err))
	}
}
