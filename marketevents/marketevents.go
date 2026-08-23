// Package marketevents holds event types published across module
// boundaries between marketdata and strategy. Per CLAUDE.md's package
// layout, nothing is shared between the two domains directly - this is the
// "plain cross-cutting package at the repo root" exception, same role as
// eventbus/httputil/metrics: no domain logic of its own, just a shared
// contract both sides may import without creating a marketdata<->strategy
// edge.
package marketevents

import "time"

// BarIngested is published by marketdata whenever a live bar is stored -
// not on backfill. It carries the bar's identifying key (symbol + time),
// not its OHLCV data: a subscriber that needs the bar itself fetches it
// through marketdata's own read API, per the same pull-don't-push
// convention strategy's own lifecycle events use.
type BarIngested struct {
	Symbol string
	Time   time.Time
}
