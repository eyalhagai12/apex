package runtime

import (
	"apex/eventbus"
	"apex/httputil"
	"apex/strategy"
	"apex/strategy/domain"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type handlers struct {
	svc *strategy.Service
	log *slog.Logger
	hub *Hub
}

// Mount registers the internal API strategy wrapper processes talk to
// (GET .../events, POST .../signals), both wrapped in
// httputil.RequireLoopback, and subscribes Hub to domain.TriggerReady so
// Service.HandleBar's dispatch reaches the right SSE connection.
func Mount(mux *http.ServeMux, log *slog.Logger, svc *strategy.Service, bus *eventbus.Bus) *Hub {
	hub := NewHub()
	h := &handlers{svc: svc, log: log, hub: hub}

	eventbus.Subscribe(bus, func(e domain.TriggerReady) error {
		hub.Send(e)
		return nil
	})

	mux.Handle("GET /internal/strategies/{id}/events", httputil.RequireLoopback(http.HandlerFunc(h.handleEvents)))
	mux.Handle("POST /internal/strategies/{id}/signals", httputil.RequireLoopback(httputil.Wrap(h.handleSignal)))

	return hub
}

// bearerToken extracts the token from an "Authorization: Bearer <token>"
// header, or "" if the header is missing/malformed.
func bearerToken(r *http.Request) string {
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, prefix) {
		return ""
	}
	return strings.TrimPrefix(auth, prefix)
}

func (h *handlers) handleEvents(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid strategy id", http.StatusBadRequest)
		return
	}

	if _, err := h.svc.Authenticate(r.Context(), id, bearerToken(r)); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	h.hub.handleEvents(w, r, id.String())
}

type signalRequest struct {
	TriggerID string `json:"trigger_id"`
	Signal    string `json:"signal"`
}

type signalResponse struct {
	OK bool `json:"ok"`
}

func (h *handlers) handleSignal(w http.ResponseWriter, r *http.Request, req signalRequest) (signalResponse, int, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return signalResponse{}, http.StatusBadRequest, errors.New("invalid strategy id")
	}

	if err := h.svc.RecordSignal(r.Context(), id, bearerToken(r), req.TriggerID, req.Signal); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, strategy.ErrUnauthorized):
			status = http.StatusUnauthorized
		case errors.Is(err, strategy.ErrUnknownTrigger):
			status = http.StatusBadRequest
		default:
			h.log.Error("record signal", slog.String("strategy_id", id.String()), slog.Any("error", err))
		}
		return signalResponse{}, status, err
	}

	return signalResponse{OK: true}, http.StatusOK, nil
}
