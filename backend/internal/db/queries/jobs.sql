-- name: ClaimNextJob :one
-- The media table doubles as the job queue. SKIP LOCKED lets several workers
-- poll concurrently without blocking each other. While the storage account
-- is missing or needs re-authorization, nothing is claimed (jobs wait).
UPDATE media
SET status = 'processing', locked_at = now()
WHERE id = (
    SELECT m.id
    FROM media m
    WHERE m.status IN ('pending')
      AND m.next_attempt_at <= now()
      AND EXISTS (SELECT 1 FROM provider_accounts pa WHERE pa.user_id = m.user_id AND pa.status = 'active')
    ORDER BY m.created_at
    FOR UPDATE OF m SKIP LOCKED
    LIMIT 1
)
RETURNING *;

-- name: HeartbeatJob :exec
UPDATE media SET locked_at = now() WHERE id = $1 AND status = 'processing';

-- name: RescheduleJob :exec
-- Records a failed attempt. status is 'pending' (retry later) or 'failed' (gave up).
UPDATE media
SET status = sqlc.arg(status), attempts = sqlc.arg(attempts), next_attempt_at = sqlc.arg(next_attempt_at),
    last_error = sqlc.arg(last_error), locked_at = NULL, waiting_for_space = false
WHERE id = sqlc.arg(id) AND status = 'processing';

-- name: DeferJob :exec
-- Puts a job back without counting an attempt (rate limits, re-auth needed).
UPDATE media
SET status = 'pending', next_attempt_at = sqlc.arg(next_attempt_at), locked_at = NULL, waiting_for_space = false
WHERE id = sqlc.arg(id) AND status = 'processing';

-- name: DeferJobNoSpace :exec
-- Puts a job back without counting an attempt because no account has room.
UPDATE media
SET status = 'pending', next_attempt_at = sqlc.arg(next_attempt_at), locked_at = NULL, waiting_for_space = true
WHERE id = sqlc.arg(id) AND status = 'processing';

-- name: ReapStuckJobs :many
-- Jobs whose worker died. A reap counts as an attempt so a job that crashes
-- the process cannot loop forever.
UPDATE media
SET status = CASE WHEN attempts + 1 >= sqlc.arg(max_attempts)::int THEN 'failed' ELSE 'pending' END,
    attempts = attempts + 1,
    next_attempt_at = now(),
    locked_at = NULL,
    last_error = 'processing timed out',
    waiting_for_space = false
WHERE status = 'processing' AND locked_at < sqlc.arg(stale_before)
RETURNING id;

-- name: GetMedia :one
SELECT * FROM media WHERE id = $1;

-- name: DeleteMedia :exec
DELETE FROM media WHERE id = $1;

-- name: UpdateMediaMetadata :exec
UPDATE media SET width = $2, height = $3, duration_ms = $4, taken_at = $5 WHERE id = $1;

-- name: UpsertDerivative :exec
INSERT INTO media_derivatives (media_id, kind, blob_key, width, height)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (media_id, kind) DO UPDATE SET blob_key = EXCLUDED.blob_key, width = EXCLUDED.width, height = EXCLUDED.height;

-- name: SetMediaTarget :exec
-- Records the chosen account before uploading, so a retry tries it first.
UPDATE media SET provider_account_id = $2 WHERE id = $1;

-- name: SetMediaRemote :exec
UPDATE media SET provider_account_id = $2, provider_file_id = $3, provider_path = $4 WHERE id = $1;

-- name: MarkMediaReady :execrows
UPDATE media SET status = 'ready', locked_at = NULL, last_error = NULL, waiting_for_space = false
WHERE id = $1 AND status = 'processing';

-- name: ClearStagingKey :exec
UPDATE media SET staging_key = NULL WHERE id = $1;

-- name: ListReadyWithStaging :many
-- Ready rows whose staging file was not cleaned up (e.g. crash after marking ready).
SELECT id, staging_key FROM media WHERE status = 'ready' AND staging_key IS NOT NULL LIMIT 100;
