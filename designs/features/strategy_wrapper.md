# Goal
right now strategies are just pure python code, and this works, but for the strategy to be able to actually work, and have easy to use syntax, and also use libraries like numpy, pandas, matplotlib, ta-lib and more.

the wrapper should be the template, and the code that the user uploaded should be added to the python wrapper, and then deployed.

the strategy process no longer runs its own long-lived loop/server. it's woken up by Go when a bar it cares about arrives, computes a signal, and reports the signal back to Go. Go owns triggering, data access, and (eventually) execution; the Python side only ever implements `_generate_signal`.

# Steps to Implement

## Step 1 — Wrapper class
Class with a `self.get_signal()` entrypoint, called once per trigger. Bars come from Go's bars API (see Step 4), not a direct DB connection — the Python process never talks to Postgres.

```python
class Signal(Enum):
    Buy = auto()
    Sell = auto()
    Hold = auto()

class Strategy:
    def __init__(self, cfg):
        # http client pointed at APEX_API_BASE (env var, see Step 3)
        # strategy id + token from env (APEX_STRATEGY_ID, APEX_STRATEGY_TOKEN)
        # store name, params dict, anything else needed
        pass

    def get_signal(self, symbol, timeframe, amount_of_bars) -> Signal:
        bars = self._client.get_bars(symbol, timeframe, amount_of_bars)  # np.ndarray, via bars API
        return self._generate_signal(bars)

    def _generate_signal(self, bars: np.ndarray) -> Signal:
        # user code goes here
        pass
```

## Step 2 — Subscriptions
A strategy declares which symbol(s)/timeframe(s) it wants to be triggered on. Lives on the strategy record (config, alongside `params`), read at deploy time. Open question: one symbol per strategy instance for now, or a list from day one? (leaning toward starting with one, since it keeps the trigger→process mapping trivial, and widening later isn't a breaking change)

## Step 3 — Trigger delivery (event-driven, Go → Python)
Go's marketdata bar-ingest callback already runs on every new bar; it gains a dispatch step that looks up which active strategies are subscribed to that symbol/timeframe and notifies each one.

Delivery is a push, not a poll, but the *connection* is initiated by Python, not Go — the strategy process opens an outbound SSE connection to Go at startup (`GET /internal/strategies/{id}/events`, `Authorization: Bearer <token>`) and Go pushes a small event down it per matching bar: `{trigger_id, symbol, timeframe}`. This reuses the SSE pattern already in the codebase (`strategy/web/events.go` / `dashboard.js`) and avoids Go ever needing to track a port per strategy process, since Go is only ever the server side of this connection.

Token + strategy id are handed to the child process via env vars at deploy time (`process.go`'s `Deploy`), not argv:
```
APEX_STRATEGY_ID=<uuid>
APEX_STRATEGY_TOKEN=<random, generated per deploy>
APEX_API_BASE=http://127.0.0.1:<port>/internal
```

## Step 4 — Bars API (Python → Go client)
Reintroduces a scoped piece of the JSON REST API CLAUDE.md flags as "removed for now, will be reintroduced later" — just a bars-read endpoint, not the full subscribe/unsubscribe/backfill surface. `GET /internal/bars?symbol=&timeframe=&limit=`, using the existing `httputil.Wrap` adapter. The wrapper's Python client calls this instead of opening its own DB pool, so Postgres access stays exclusively behind Go's sqlc layer.

## Step 5 — Signal callback (Python → Go), authenticated
Once `_generate_signal` returns, the process reports it back:
```
POST /internal/strategies/{id}/signals
Authorization: Bearer <token>
{ "trigger_id": "...", "signal": "buy" }
```
This is what makes the response side async-capable without needing gRPC streams — a slow strategy (future: an LLM call) just takes longer to POST back; nothing is blocked waiting on it.

Go validates, "triggered only":
- token must match the one issued to that strategy at deploy time
- `trigger_id` must match a trigger Go actually sent and hasn't already received an answer for (rejects forged/replayed/stale signals — a strategy can't emit signals off-cadence)
- route bound to loopback only, as defense in depth on top of the token, since callers are always same-box child processes

## Step 6 — Signal execution (this pass: wired, not risk-managed)
A validated signal gets persisted and handed to an execution hook — actually acted on, not just logged/displayed. Risk management (position sizing, exposure limits, guardrails before a signal is allowed to execute) is explicitly deferred to a later pass; for now the path is trigger → signal → execute, unguarded.

## Step 7 — Environment: dependency profiles
Not one shared venv (blocks per-strategy library needs) and not fully arbitrary per-strategy dependencies (unbounded build/maintenance surface). Instead, a small fixed catalog of profiles — e.g. `standard` (numpy, pandas, ta-lib, matplotlib) now, `ml` (+ torch or similar) later — user picks one per strategy at upload time, all processes on a given profile share that profile's venv.

## Step 8 — Skill for `_generate_signal`
A skill that helps write code that fits the wrapper, scoped to the current profile's supported libraries (numpy, pandas, matplotlib, ta-lib for `standard`). Aims to only ever touch `_generate_signal`.

# Constraints / OOS
- no gRPC — HTTP + SSE covers both the push-trigger and async-response needs identified above; revisit only if real throughput/latency numbers say otherwise
- risk management is out of scope for this pass (Step 6) — signals execute unguarded for now
- fully arbitrary user-supplied dependencies (beyond the defined profiles) are out of scope for this pass
- the `ml` profile is a named placeholder for future work, not implemented now
- machine learning strategy capabilities more broadly are future work

# Open Questions / Challenging Points
1. Can a strategy subscribe to more than one symbol/timeframe, or is it one-per-instance for this pass?
2. Where does trigger correlation state (`trigger_id` → answered/outstanding) live — in-memory in the Go process, or persisted? In-memory is simpler but means a Go restart drops in-flight triggers, which may be fine since the next bar re-triggers anyway.
3. What does "execute" concretely mean in Step 6 for this pass — is there already a target (e.g. an existing order-placement path) or does this design need to define that too?
4. Profile catalog contents beyond `standard`/`ml` — revisit once a real strategy needs something outside the current list.
