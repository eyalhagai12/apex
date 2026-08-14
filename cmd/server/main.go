package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"apex/dashboard"
	"apex/eventbus"
	"apex/httputil"
	"apex/logging"
	"apex/marketdata"
	mdapi "apex/marketdata/api"
	mdweb "apex/marketdata/web"
	"apex/marketevents"
	"apex/strategy"
	stratruntime "apex/strategy/runtime"
	stratweb "apex/strategy/web"
	"apex/web"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/joho/godotenv"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Fatalf("loading .env: %v", err)
	}

	baseLogger, cleanup, err := logging.New()
	if err != nil {
		log.Fatalf("init logger: %v", err)
	}
	defer cleanup()

	// logger is used everywhere except the request-logging middleware, so
	// every business-level log line is automatically labeled type=domain,
	// distinguishing it from type=request lines emitted per HTTP call.
	logger := baseLogger.With(slog.String("type", "domain"))
	requestLogger := baseLogger.With(slog.String("type", "request"))

	apcaKeyID := os.Getenv("APCA_API_KEY_ID")
	apcaSecretKey := os.Getenv("APCA_API_SECRET_KEY")
	if apcaKeyID == "" || apcaSecretKey == "" {
		logger.Error("APCA_API_KEY_ID and APCA_API_SECRET_KEY must be set (see .env.example)")
		os.Exit(1)
	}

	const defaultBackfillDays = 365
	backfillDays := defaultBackfillDays
	if v := os.Getenv("BACKFILL_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			backfillDays = n
		} else {
			logger.Warn("invalid BACKFILL_DAYS, using default", slog.String("value", v), slog.Int("default", defaultBackfillDays))
		}
	}
	backfillWindow := time.Duration(backfillDays) * 24 * time.Hour

	addr := os.Getenv("SERVER_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	// apiBase is handed to every deployed strategy process as
	// APEX_API_BASE - always loopback, regardless of what host addr binds
	// to, since the internal API is only ever called by same-box child
	// processes (see httputil.RequireLoopback).
	_, apiPort, err := net.SplitHostPort(addr)
	if err != nil {
		apiPort = "8080"
	}
	apiBase := "http://127.0.0.1:" + apiPort + "/internal"

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	dsn := fmt.Sprintf("postgres://%s:%s@localhost:%s/%s?sslmode=disable",
		os.Getenv("POSTGRES_USER"), os.Getenv("POSTGRES_PASSWORD"),
		os.Getenv("POSTGRES_PORT"), os.Getenv("POSTGRES_DB"))

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		logger.Error("open db", slog.Any("error", err))
		os.Exit(1)
	}
	defer db.Close()

	if err := db.PingContext(ctx); err != nil {
		logger.Error("ping db", slog.Any("error", err))
		os.Exit(1)
	}
	logger.Info("database connected")

	// bus decouples marketdata and strategy from each other and from their
	// own web layers - published events carry only an ID (except
	// marketevents.BarIngested/domain.TriggerReady, which are point-in-time
	// pushes with nothing to pull later - see their doc comments), so a
	// subscriber otherwise pulls current state itself rather than trusting
	// a payload that could be stale by the time it runs.
	bus := eventbus.New(logger)

	mkdata, err := marketdata.New(ctx, db, logger, apcaKeyID, apcaSecretKey, bus)
	if err != nil {
		logger.Error("init marketdata module", slog.Any("error", err))
		os.Exit(1)
	}
	logger.Info("marketdata module ready")

	stratSvc, err := strategy.New(db, logger, bus, apiBase)
	if err != nil {
		logger.Error("init strategy module", slog.Any("error", err))
		os.Exit(1)
	}
	logger.Info("strategy module ready")

	// Wires marketdata's live bar ingest to strategy's trigger dispatcher -
	// the only place these two modules' behavior is connected, kept at this
	// composition point rather than inside either module (see CLAUDE.md's
	// package layout: nothing is shared between marketdata and strategy
	// except plain cross-cutting packages like eventbus/marketevents).
	eventbus.Subscribe(bus, func(e marketevents.BarIngested) error {
		stratSvc.HandleBar(context.Background(), e.Symbol, e.Time)
		return nil
	})

	mux := http.NewServeMux()
	web.Mount(mux)
	mdDash := mdweb.Mount(mux, logger, mkdata, ctx, backfillWindow)
	mdapi.Mount(mux, logger, mkdata)
	stratweb.Mount(mux, logger, stratSvc, bus)
	stratruntime.Mount(mux, logger, stratSvc, bus)
	dashboard.Mount(mux, logger, mdDash, stratSvc)
	mux.Handle("/metrics", promhttp.Handler())

	srv := &http.Server{Addr: addr, Handler: httputil.LogRoutes(requestLogger, mux)}

	go func() {
		logger.Info("server starting", slog.String("addr", addr))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("server error", slog.Any("error", err))
			cancel()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown error", slog.Any("error", err))
	}
}
