// Package api is marketdata's internal, machine-facing HTTP surface - not
// the browser dashboard (see marketdata/web), but the scoped bars-read
// endpoint strategy wrapper processes call to build their np.ndarray. This
// is the piece of the JSON REST API CLAUDE.md flags as "removed for now,
// will be reintroduced later" - see designs/features/strategy_wrapper.md
// Step 4.
package api

import (
	"apex/httputil"
	"apex/marketdata"
	"apex/marketdata/domain"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// defaultLimit/maxLimit bound how many bars a single request can ask for -
// a strategy with a runaway amount_of_bars shouldn't be able to force an
// unbounded scan.
const (
	defaultLimit = 200
	maxLimit     = 5000
)

// bar is the wire shape returned to strategy wrapper processes - unlike
// marketdata/web's chartBar (built for Lightweight Charts), this also
// carries volume, since a strategy's ndarray needs the full OHLCV columns.
type bar struct {
	Time   int64   `json:"time"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume uint64  `json:"volume"`
}

func toBar(b domain.Bar) bar {
	return bar{
		Time:   b.Time.Unix(),
		Open:   b.Open,
		High:   b.High,
		Low:    b.Low,
		Close:  b.Close,
		Volume: b.Volume,
	}
}

type handlers struct {
	mkdata *marketdata.Module
	log    *slog.Logger
}

// Mount registers the internal, loopback-only bars-read endpoint. Plain
// mux.HandleFunc, not httputil.Wrap - Wrap unconditionally JSON-decodes the
// request body, which doesn't fit a query-param GET.
func Mount(mux *http.ServeMux, log *slog.Logger, mkdata *marketdata.Module) {
	h := &handlers{mkdata: mkdata, log: log}
	mux.Handle("GET /internal/bars", httputil.RequireLoopback(http.HandlerFunc(h.handleBars)))
}

func (h *handlers) handleBars(w http.ResponseWriter, r *http.Request) {
	symbol := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("symbol")))
	if symbol == "" {
		http.Error(w, "symbol is required", http.StatusBadRequest)
		return
	}
	timeframe := r.URL.Query().Get("timeframe")

	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		limit = n
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	bars, err := h.mkdata.ListRecentBars(r.Context(), symbol, timeframe, limit)
	if err != nil {
		if errors.Is(err, marketdata.ErrUnsupportedInterval) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h.log.Error("list recent bars", slog.String("symbol", symbol), slog.String("timeframe", timeframe), slog.Any("error", err))
		http.Error(w, "failed to load bars", http.StatusInternalServerError)
		return
	}

	out := make([]bar, 0, len(bars))
	for _, b := range bars {
		out = append(out, toBar(b))
	}
	if err := httputil.WriteJSON(w, out, http.StatusOK); err != nil {
		h.log.Error("write bars response", slog.Any("error", err))
	}
}
