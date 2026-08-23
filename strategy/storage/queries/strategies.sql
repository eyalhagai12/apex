-- name: UpsertStrategy :exec
INSERT INTO strategies (id, name, status, version, identifier, last_error, profile, token, last_signal, last_signal_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    status = excluded.status,
    version = excluded.version,
    identifier = excluded.identifier,
    last_error = excluded.last_error,
    profile = excluded.profile,
    token = excluded.token,
    last_signal = excluded.last_signal,
    last_signal_at = excluded.last_signal_at;

-- name: GetStrategy :one
SELECT id, name, status, version, identifier, last_error, profile, token, last_signal, last_signal_at
FROM strategies WHERE id = $1;

-- name: DeleteStrategy :exec
DELETE FROM strategies WHERE id = $1;

-- name: ListStrategies :many
SELECT id, name, status, version, identifier, last_error, profile, token, last_signal, last_signal_at
FROM strategies ORDER BY name;
