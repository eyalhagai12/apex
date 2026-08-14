-- name: DeleteStrategySubscriptions :exec
DELETE FROM strategy_subscriptions WHERE strategy_id = $1;

-- name: InsertStrategySubscription :exec
INSERT INTO strategy_subscriptions (strategy_id, symbol, timeframe) VALUES ($1, $2, $3);

-- name: ListStrategySubscriptions :many
SELECT symbol, timeframe FROM strategy_subscriptions WHERE strategy_id = $1 ORDER BY symbol, timeframe;

-- name: ListAllActiveSubscriptions :many
SELECT ss.strategy_id, ss.symbol, ss.timeframe
FROM strategy_subscriptions ss
JOIN strategies s ON s.id = ss.strategy_id
WHERE s.status = 'active'
ORDER BY ss.symbol, ss.timeframe;
