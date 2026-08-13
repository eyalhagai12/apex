-- +goose Up
ALTER TABLE strategies ADD COLUMN last_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE strategies DROP COLUMN last_error;
