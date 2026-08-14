package web

import (
	"apex/eventbus"
	"apex/strategy"
	"apex/strategy/domain"
	"apex/strategy/process"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const maxUploadSize = 10 << 20 // 10MB

// validNamePattern restricts strategy names to a safe character set. Name
// now feeds directly into a real local filesystem path (domain.Strategy's
// LocalDir/FileName, written to by Create) and a MinIO object key, so it
// must not contain path separators or "..".
var validNamePattern = regexp.MustCompile(`^[A-Za-z0-9 _-]+$`)

// validTimeframes is duplicated here rather than imported from marketdata -
// per CLAUDE.md, nothing is shared between marketdata and strategy except
// the plain cross-cutting packages at the repo root, and this is exactly
// the set marketdata's own ListBars/ListRecentBars accept.
var validTimeframes = map[string]struct{}{
	"1Min": {}, "5Min": {}, "15Min": {}, "1H": {}, "1D": {},
}

// parseSubscriptions parses the create form's "subscriptions" field, e.g.
// "AAPL:1Min, MSFT:5Min", into the (symbol, timeframe) pairs Create takes.
func parseSubscriptions(raw string) ([]domain.Subscription, error) {
	var subs []domain.Subscription
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		symbol, timeframe, ok := strings.Cut(part, ":")
		symbol = strings.ToUpper(strings.TrimSpace(symbol))
		timeframe = strings.TrimSpace(timeframe)
		if !ok || symbol == "" || timeframe == "" {
			return nil, fmt.Errorf("invalid subscription %q, expected SYMBOL:TIMEFRAME", part)
		}
		if _, ok := validTimeframes[timeframe]; !ok {
			return nil, fmt.Errorf("unsupported timeframe %q in %q", timeframe, part)
		}
		subs = append(subs, domain.Subscription{Symbol: symbol, Timeframe: timeframe})
	}
	if len(subs) == 0 {
		return nil, errors.New("at least one subscription is required, e.g. AAPL:1Min")
	}
	return subs, nil
}

type handlers struct {
	svc *strategy.Service
	log *slog.Logger
}

// Mount registers strategy's own htmx routes (create, delete, live status)
// and subscribes an SSE hub to the strategy's lifecycle events on bus.
func Mount(mux *http.ServeMux, log *slog.Logger, svc *strategy.Service, bus *eventbus.Bus) {
	hub := newEventHub()
	h := &handlers{svc: svc, log: log}

	// notify resolves an event's ID back to current strategy state and
	// broadcasts it - events only carry an ID (see domain.StrategyDeployed
	// et al.), so a stale-by-the-time-it-runs payload isn't possible.
	notify := func(id uuid.UUID) error {
		s, err := svc.Get(context.Background(), id)
		if err != nil {
			log.Error("load strategy for status broadcast", slog.String("strategy_id", id.String()), slog.Any("error", err))
			return err
		}
		hub.Broadcast(s)
		return nil
	}
	eventbus.Subscribe(bus, func(e domain.StrategyDeployed) error { return notify(e.ID) })
	eventbus.Subscribe(bus, func(e domain.StrategyCrashed) error { return notify(e.ID) })
	eventbus.Subscribe(bus, func(e domain.StrategyStopped) error { return notify(e.ID) })

	mux.HandleFunc("POST /web/strategies", h.handleCreate)
	mux.HandleFunc("DELETE /web/strategies/{id}", h.handleDelete)
	mux.HandleFunc("GET /web/strategies/events", hub.handleEvents)
}

func (h *handlers) handleCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxUploadSize); err != nil {
		if renderErr := CreateError("invalid form data").Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		if err := CreateError("name is required").Render(r.Context(), w); err != nil {
			h.log.Error("render create error", slog.Any("error", err))
		}
		return
	}
	if !validNamePattern.MatchString(name) {
		if err := CreateError("name may only contain letters, numbers, spaces, - and _").Render(r.Context(), w); err != nil {
			h.log.Error("render create error", slog.Any("error", err))
		}
		return
	}

	subscriptions, err := parseSubscriptions(r.FormValue("subscriptions"))
	if err != nil {
		if renderErr := CreateError(err.Error()).Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	profile := strings.TrimSpace(r.FormValue("profile"))
	if profile == "" {
		profile = "standard"
	}
	if !process.IsKnownProfile(profile) {
		if renderErr := CreateError(fmt.Sprintf("unsupported profile %q", profile)).Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		if renderErr := CreateError("strategy file is required").Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}
	defer file.Close()

	code, err := io.ReadAll(file)
	if err != nil {
		h.log.Error("read strategy file", slog.String("name", name), slog.Any("error", err))
		if renderErr := CreateError("failed to read uploaded file").Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	s, err := h.svc.Create(r.Context(), name, code, subscriptions, profile)
	if err != nil {
		h.log.Error("create strategy", slog.String("name", name), slog.Any("error", err))
		if renderErr := CreateError(fmt.Sprintf("failed to create %s: %v", name, err)).Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	if err := Row(s).Render(r.Context(), w); err != nil {
		h.log.Error("render strategy row", slog.Any("error", err))
	}
}

func (h *handlers) handleDelete(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")

	id, err := uuid.Parse(idStr)
	if err != nil {
		if renderErr := CreateError("invalid strategy id").Render(r.Context(), w); renderErr != nil {
			h.log.Error("render create error", slog.Any("error", renderErr))
		}
		return
	}

	if err := h.svc.Delete(r.Context(), id); err != nil {
		h.log.Error("delete strategy", slog.String("id", idStr), slog.Any("error", err))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
}
