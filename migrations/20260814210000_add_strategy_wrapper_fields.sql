-- +goose Up
ALTER TABLE strategies ADD COLUMN profile TEXT NOT NULL DEFAULT 'standard';
ALTER TABLE strategies ADD COLUMN token TEXT NOT NULL DEFAULT '';
ALTER TABLE strategies ADD COLUMN last_signal TEXT NOT NULL DEFAULT '';
ALTER TABLE strategies ADD COLUMN last_signal_at TIMESTAMPTZ;

CREATE TABLE strategy_subscriptions (
    strategy_id UUID NOT NULL REFERENCES strategies(id) ON DELETE CASCADE,
    symbol      TEXT NOT NULL,
    timeframe   TEXT NOT NULL,
    PRIMARY KEY (strategy_id, symbol, timeframe)
);

-- +goose Down
DROP TABLE IF EXISTS strategy_subscriptions;

ALTER TABLE strategies DROP COLUMN last_signal_at;
ALTER TABLE strategies DROP COLUMN last_signal;
ALTER TABLE strategies DROP COLUMN token;
ALTER TABLE strategies DROP COLUMN profile;
