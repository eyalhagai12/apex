# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

```sh
# Run the server
go run ./cmd/server

# Build
go build ./...

# Run tests
go test ./...

# Run a single test
go test ./path/to/package -run TestName

# Apply pending migrations (Postgres must be running)
go tool goose -dir migrations postgres "postgres://apex:apex@localhost:5432/apex?sslmode=disable" up

# Create a new migration
go tool goose -dir migrations create <name> sql

# Roll back last migration
go tool goose -dir migrations postgres "postgres://apex:apex@localhost:5432/apex?sslmode=disable" down

# Regenerate sqlc query code (Postgres must be running and migrations applied)
go tool sqlc generate
# or: make sqlc

# Start all backing services
docker compose up -d

# Stop backing services
docker compose down

# Build the dashboard CSS (Tailwind, standalone CLI - downloads tools/tailwindcss.exe on first run)
make css

# Rebuild CSS on every markup change while developing (run in a second terminal alongside `make dev`)
make css-watch

# Build the "standard" strategy dependency profile venv (numpy/pandas/matplotlib/requests + best-effort TA-Lib)
make venvs
```

## Architecture

Apex is a market data ingestion service. It connects to Alpaca's IEX feed, backfills historical bars, and subscribes to real-time bar updates, persisting everything to a TimescaleDB `bars` hypertable. Deployed strategies are Python processes Go wakes up on each bar they subscribe to, over an internal HTTP+SSE API - see designs/features/strategy_wrapper.md.

**Package layout:** hexagonal, per domain, no `internal/` anywhere — each domain folder holds its own core (application logic + entities + the ports/interfaces it needs) plus its own adapter subpackages; nothing is shared between `marketdata` and `strategy` except the plain cross-cutting packages at the repo root.

- `cmd/server/` — entrypoint: loads `.env`, wires the DB, the event bus, and both modules, runs backfill + subscribe then blocks until signal
- `eventbus/` — small typesafe in-process pub/sub (`Subscribe[E]`/`Publish[E]`), goroutine-per-handler dispatch; the only decoupling mechanism between modules, no domain knowledge of its own
- `marketevents/` — plain cross-cutting event types published across the marketdata↔strategy boundary (currently just `BarIngested`); same role as `eventbus` - no domain logic, just a shared contract neither domain's own `domain` package can hold without creating a marketdata↔strategy edge
- `httputil/` — generic `Wrap[Req, Res]` helper that decodes JSON bodies and encodes responses; `WriteJSON`/`WriteError` utilities; `LogRoutes` middleware logs every request (method, path, status, duration); `RequireLoopback` middleware 403s any non-loopback caller, used on the internal API below
- `sse/` — generic server-sent-events fan-out: `Hub[T Message]` (one broadcast group) and `KeyedHub[K, T Message]` (independent groups per key, e.g. per strategy ID, pruned once a key's last listener disconnects); `Message` is the `EventName()`/`Payload()` contract a hub's payload type implements, and `Event` is a ready-made `Message` for a domain fanning out more than one named event type through one hub. The single shared implementation behind `strategy/web`'s status hub, `strategy/runtime`'s per-strategy trigger hub, and `marketdata/web`'s per-symbol live-bar hub - previously three hand-rolled copies of the same listener-map/mutex/SSE-loop
- `logging/` — `log/slog` setup, writes JSON to stdout and `logs/apex.log`
- `metrics/` — Prometheus counters (`BarsBackfilled`, `BarsStreamed`, `TriggersSent`, `SignalsReceived`)
- `web/` — the shared page shell only: `Layout` templ component and embedded static assets (`/static/*`); every domain's own web adapter depends on this, it depends on nothing
- `dashboard/` — composition root; the only package allowed to import more than one domain's web adapter, renders the combined `/` page
- `marketdata/` — core: `Module` (`Subscribe`/`Unsubscribe`/`Backfill`/`ListBars`/`ListRecentBars`) plus the `marketDataStorage` and `providers.Provider` port interfaces it depends on; publishes `marketevents.BarIngested` on every live (not backfilled) bar
  - `marketdata/domain/` — entities: `Bar`, `NewBar`, `Subscription`
  - `marketdata/providers/` — adapter: `Provider` interface + `AlpacaProvider` implementation (real-time via `stream.StocksClient`, historical via `marketdata.Client`, both IEX feed)
  - `marketdata/storage/` — adapter: `MarketDataRepository` backed by `database/sql`/sqlc; upserts bars on conflict
  - `marketdata/web/` — adapter: templ + htmx dashboard fragment (subscribe form, SSE live bar streaming, TradingView chart panels), mounted at `/web/*`
  - `marketdata/api/` — adapter: internal, loopback-only JSON bars-read endpoint (`GET /internal/bars`) strategy wrapper processes call to build their np.ndarray
- `strategy/` — core: `Service` (`Create`/`Upgrade`/`Start`/`Stop`/`Rollback`/`Delete`/`Get`/`List`/`HandleBar`/`Authenticate`/`RecordSignal`) plus the `deployer`/`store`/`codeStore` port interfaces it depends on
  - `strategy/domain/` — entities: `Strategy` (now also `Subscriptions`, `Profile`, `Token`, `LastSignal`), `Status`, `Subscription`/`ActiveSubscription`, and its lifecycle events (`Deployed`/`Crashed`/`Stopped`/`ReceivedSignal` methods return `StrategyDeployed`/`StrategyCrashed`/`StrategyStopped`/`SignalReceived`, published on `eventbus`); `TriggerReady` is the one deliberate exception to the pull-don't-push convention - see its doc comment
  - `strategy/process/` — adapter: `ProcessDeployer`, OS process supervision with crash detection and output capture; resolves each deploy's dependency profile venv (`profiles.go`, `PythonExeForProfile`) and injects `APEX_STRATEGY_ID`/`APEX_STRATEGY_TOKEN`/`APEX_API_BASE` into the child's env
  - `strategy/pywrapper/` — adapter: embeds the static `wrapper.py` entrypoint (`go:embed`), (re)written fresh next to the uploaded `user_strategy.py` on every deploy - see "Strategy wrapper" below
  - `strategy/clients/` — adapter: `MinioClient`, uploaded strategy code storage (only `user_strategy.py`, never `wrapper.py`)
  - `strategy/storage/` — adapter: `Store` backed by `database/sql`/sqlc, including the `strategy_subscriptions` child table
  - `strategy/web/` — adapter: templ + htmx dashboard fragment (create/delete, live status via SSE subscribed to `eventbus`), mounted at `/web/*`
  - `strategy/runtime/` — adapter: internal, loopback-only + bearer-token-authenticated HTTP+SSE API strategy wrapper processes talk to (`GET /internal/strategies/{id}/events`, `POST /internal/strategies/{id}/signals`), mounted at `/internal/*`; its `Hub` subscribes to `domain.TriggerReady` and fans each trigger to that strategy's own SSE connection
- `migrations/` — goose SQL migrations; goose is a Go tool dependency (`go tool goose ...`), no separate install needed
- `py_strategies/` — Python side: `requirements-standard*.txt` (the `standard` dependency profile, built into `venvs/` by `make venvs`), `WRITING_STRATEGIES.md` + `examples/` (the `generate_signal(bars) -> Signal` contract a strategy upload implements)

**sqlc:** query execution in `marketdata/storage/` and `strategy/storage/` is generated by [sqlc](https://sqlc.dev) (also a Go tool dependency, `go tool sqlc ...`) rather than hand-written `database/sql` calls. Each module's `storage/queries/*.sql` files are the source of truth; `sqlc.yaml` at the repo root points at them plus `migrations/` (for schema) and a live local Postgres (for resolving TimescaleDB-specific functions like `time_bucket`/`first`/`last` that aren't in sqlc's static catalog), and generates a `sqlcgen` package per module, nested under that module's `storage/` adapter. The generated code (committed, not gitignored) is only ever called from `storage.go`/`store.go`, which keep their existing repo method signatures and convert between `sqlcgen` row/param types and each module's own `domain` package types — sqlc is purely a type-safe scan/exec code generator here, not a new architectural layer. `sqlcgen` deliberately stays its own package even though everything else in a domain folder is flat: it declares its own `Bar`/`Strategy`/`Subscription` row structs, which would collide by name with the domain's own entity types if merged into the same package. Regenerate with `go tool sqlc generate` (or `make sqlc`) after changing a query file or the schema.

**Data flow:**
1. On startup: `marketdata.New` → `AlpacaProvider.Connect` (WebSocket to Alpaca)
2. `Module.Backfill` fetches historical bars via REST and upserts each into `bars`
3. `Module.Subscribe` registers a callback on the WebSocket stream; each incoming bar is upserted via `StoreBar` and published as `marketevents.BarIngested` (live bars only, not backfill)
4. `cmd/server/main.go` subscribes that event straight to `strategy.Service.HandleBar` - the only place marketdata and strategy's behavior is connected, kept at the composition point rather than inside either module
5. `HandleBar` matches the bar's symbol/boundary against every active strategy's subscriptions (`strategy_subscriptions`), records an in-memory outstanding trigger per match, and publishes `domain.TriggerReady`; `strategy/runtime`'s `Hub` pushes it down that strategy's SSE connection (`GET /internal/strategies/{id}/events`)
6. The strategy's wrapper process calls back `GET /internal/bars` for history, computes a signal, and reports it via `POST /internal/strategies/{id}/signals`; `Service.RecordSignal` validates the bearer token and that the `trigger_id` is a real, still-outstanding trigger before persisting it and publishing `domain.SignalReceived`

**HTTP layer:** browser-facing routes are the `web`/`marketdata/web`/`strategy/web`/`dashboard` htmx pages and `/metrics`. `marketdata/api` and `strategy/runtime` mount a separate internal, loopback-only (`httputil.RequireLoopback`) machine-facing API under `/internal/*` for strategy wrapper processes - `GET /internal/bars`, `GET /internal/strategies/{id}/events` (SSE), `POST /internal/strategies/{id}/signals`; the latter two are additionally bearer-token authenticated per strategy (`Service.Authenticate`). `httputil.Wrap` is a generic adapter — handlers declare typed `(w, r, Req) → (Res, status, error)` signatures and `Wrap` handles decode/encode/error — used by the signals POST handler (its first real caller); GET handlers with query params use plain `mux.HandleFunc`/`mux.Handle` instead, since `Wrap` unconditionally JSON-decodes the request body. Every request is logged by `httputil.LogRoutes`, wrapping the whole mux in `cmd/server/main.go`.

**Observability:** JSON logs via `log/slog` written to stdout and `logs/apex.log`. Promtail tails the log file and ships to Loki. Grafana is pre-provisioned at `localhost:3000` with Loki as a datasource (query with `{app="apex"}`).

**Timeframe strings** passed to the provider use Alpaca's format (`"1Min"`, `"5Min"`) — `parseTimeFrame` maps these to SDK constants; anything unrecognized falls back to 1-Day bars.

**Strategy wrapper:** live bars are 1-minute only (marketdata doesn't stream other resolutions - non-1Min is read-time `time_bucket` aggregation, see `intervalBuckets`), so a strategy subscribed at e.g. `"5Min"` means "trigger only on the 1Min bars landing on that boundary" (`strategy.matchesBoundary`), not a separate live feed. A strategy's uploaded file (`user_strategy.py`) only ever implements a top-level `generate_signal(bars: np.ndarray) -> Signal` (see `py_strategies/WRITING_STRATEGIES.md`) - it is never text-spliced into the wrapper; `strategy/pywrapper`'s static `wrapper.py` is written fresh next to it on every deploy and `import user_strategy`s it, relying on Python's own script-directory `sys.path[0]` behavior. Dependency profiles (`strategy/process/profiles.go`) are a fixed catalog (`standard` for now; `ml` is a reserved placeholder, not implemented), each with its own venv under `venvs/<profile>/` (built by `make venvs`) - a strategy's `Profile` field selects which one `ProcessDeployer.Deploy` execs it under. `Strategy.Token` (regenerated every deploy) is what the wrapper authenticates its callbacks with, handed down via `APEX_STRATEGY_ID`/`APEX_STRATEGY_TOKEN`/`APEX_API_BASE` env vars.

**Styling:** the dashboard uses Tailwind CSS v4 via the standalone CLI (no Node/npm) — utility classes live directly in `.templ` markup, no hand-maintained component CSS. Source is `web/tailwind/input.css` (imports Tailwind, defines semantic color tokens like `--color-primary`/`--color-surface` in an `@theme` block, including a dark-mode override via `prefers-color-scheme`). Output is the gitignored, `go:embed`-ed `web/static/css/app.css`, built by `make css` (one-shot) or `make css-watch` (rebuilds on markup changes; run alongside `make dev` since air itself doesn't watch CSS). `dev` in the Makefile runs `css` once before starting air so a fresh checkout never embeds a stale/missing CSS file; `.air.toml` also runs a one-shot Tailwind build as a `pre_cmd` on every rebuild as a safety net. `dashboard.js` reads some of the `@theme` color variables directly via `getComputedStyle` to theme the lightweight-charts instance, so those variable names must stay in sync between `input.css` and `dashboard.js`.

## Claude Code workflow rules

- Whenever a Plan Mode plan is approved, implement it on a new git branch (created from the up-to-date base branch) rather than directly on `master`. Name the branch descriptively for the task.
- At the end of that implementation, push the branch and open a pull request on GitHub (via `gh pr create`) instead of merging or pushing directly to `master`. Do not merge the PR — the user reviews and merges it themselves.
- This branch+PR flow applies to Plan Mode work specifically; small ad hoc edits or fixes made outside of a plan don't require it unless the user says otherwise.
