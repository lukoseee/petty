-- name: InsertMedia :one
-- Returns no row when the user already has a file with this hash.
INSERT INTO media (id, user_id, original_filename, mime_type, size_bytes, taken_at, sha256, staging_key, status, next_attempt_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending', now())
ON CONFLICT (user_id, sha256) WHERE sha256 IS NOT NULL DO NOTHING
RETURNING *;

-- name: GetMediaForUser :one
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.id = $1 AND m.user_id = $2;

-- name: GetMediaByUserSHA256 :one
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.user_id = $1 AND m.sha256 = $2;

-- name: ListMedia :many
-- Keyset pagination on (taken_at, id) descending.
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.user_id = sqlc.arg(user_id)
  AND (sqlc.narg(cursor_taken_at)::timestamptz IS NULL
       OR (m.taken_at, m.id) < (sqlc.narg(cursor_taken_at)::timestamptz, sqlc.narg(cursor_id)::uuid))
ORDER BY m.taken_at DESC, m.id DESC
LIMIT sqlc.arg(row_limit);

-- name: DeleteMediaForUser :one
DELETE FROM media WHERE id = $1 AND user_id = $2 RETURNING *;

-- name: RetryFailedMedia :one
UPDATE media
SET status = 'pending', attempts = 0, next_attempt_at = now(), last_error = NULL, locked_at = NULL
WHERE id = $1 AND user_id = $2 AND status = 'failed'
RETURNING id;

-- name: GetDerivativeForUser :one
SELECT d.*
FROM media_derivatives d
JOIN media m ON m.id = d.media_id
WHERE d.media_id = $1 AND m.user_id = $2 AND d.kind = $3;

-- name: ListDerivatives :many
SELECT * FROM media_derivatives WHERE media_id = $1;
