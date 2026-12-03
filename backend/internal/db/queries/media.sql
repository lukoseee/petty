-- name: InsertMedia :one
-- Returns no row when the library already has a file with this hash.
INSERT INTO media (id, user_id, original_filename, mime_type, size_bytes, taken_at, sha256, staging_key, provider_account_id, status, next_attempt_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending', now())
ON CONFLICT (user_id, sha256) WHERE sha256 IS NOT NULL DO NOTHING
RETURNING *;

-- name: InsertImportedMedia :one
-- A file added directly in a storage account: already stored, so the worker
-- only extracts metadata and renders thumbnails. No row when the library
-- already has this content.
INSERT INTO media (id, user_id, original_filename, mime_type, size_bytes, taken_at, sha256, staging_key,
                   provider_account_id, provider_file_id, provider_path, status, next_attempt_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'pending', now())
ON CONFLICT (user_id, sha256) WHERE sha256 IS NOT NULL DO NOTHING
RETURNING *;

-- name: GetMediaByRemoteID :one
SELECT * FROM media WHERE provider_account_id = $1 AND provider_file_id = $2 LIMIT 1;

-- name: ListStoredMediaForAccount :many
SELECT * FROM media WHERE provider_account_id = $1 AND provider_file_id IS NOT NULL LIMIT 500;

-- name: ListMediaUnderRemotePath :many
-- The file at a path, or everything under it when a folder was deleted.
SELECT * FROM media
WHERE provider_account_id = sqlc.arg(account_id)
  AND (lower(provider_path) = lower(sqlc.arg(path)::text)
       OR left(lower(provider_path), length(sqlc.arg(path)::text) + 1) = lower(sqlc.arg(path)::text) || '/');

-- name: GetMediaWithThumb :one
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.id = $1 AND m.user_id = $2;

-- name: GetMediaBySHA256 :one
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.user_id = sqlc.arg(user_id) AND m.sha256 = sqlc.arg(sha256);

-- name: ListMedia :many
-- Newest upload first. ids are UUIDv7 (time-ordered), so this is upload order
-- and an item never moves once listed; keyset pagination on id.
SELECT sqlc.embed(m),
       EXISTS (SELECT 1 FROM media_derivatives d WHERE d.media_id = m.id AND d.kind = 'thumb_400') AS has_thumbnail
FROM media m
WHERE m.user_id = sqlc.arg(user_id)
  AND (sqlc.narg(cursor_id)::uuid IS NULL OR m.id < sqlc.narg(cursor_id)::uuid)
  -- Originals in an account whose folder is in the trash are hidden.
  AND NOT (m.provider_file_id IS NOT NULL AND EXISTS (
      SELECT 1 FROM provider_accounts pa WHERE pa.id = m.provider_account_id AND pa.folder_trashed))
  AND (sqlc.narg(provider)::text IS NULL OR EXISTS (
      SELECT 1 FROM provider_accounts pa WHERE pa.id = m.provider_account_id AND pa.provider = sqlc.narg(provider)::text))
ORDER BY m.id DESC
LIMIT sqlc.arg(row_limit);

-- name: StoredBytesForAccount :one
-- Bytes of the originals Petty has stored in the account.
SELECT COALESCE(SUM(size_bytes), 0)::bigint FROM media
WHERE provider_account_id = $1 AND provider_file_id IS NOT NULL;

-- name: QueuedBytesByAccount :many
-- Space already promised to each account by files not uploaded yet.
SELECT provider_account_id, COALESCE(SUM(size_bytes), 0)::bigint AS queued_bytes
FROM media
WHERE provider_account_id IS NOT NULL AND provider_file_id IS NULL AND status IN ('pending', 'processing')
GROUP BY provider_account_id;

-- name: ListMediaForUser :many
-- Every row this user owns, including ones hidden from the library view.
SELECT * FROM media WHERE user_id = $1 ORDER BY id LIMIT 500;

-- name: ListMediaWithUnlinkedAccount :many
-- Originals in an account that is no longer linked.
SELECT * FROM media
WHERE user_id = $1 AND provider_account_id IS NULL AND provider_file_id IS NOT NULL
LIMIT 500;

-- name: DeleteMediaReturning :one
DELETE FROM media WHERE id = $1 RETURNING *;

-- name: RetryFailedMedia :one
UPDATE media
SET status = 'pending', attempts = 0, next_attempt_at = now(), last_error = NULL, locked_at = NULL, waiting_for_space = false
WHERE id = $1 AND user_id = $2 AND (status = 'failed' OR (status = 'pending' AND waiting_for_space))
RETURNING id;

-- name: GetDerivative :one
SELECT * FROM media_derivatives WHERE media_id = $1 AND kind = $2;

-- name: ListDerivatives :many
SELECT * FROM media_derivatives WHERE media_id = $1;
