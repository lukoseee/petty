-- name: UpsertProviderAccount :one
-- One account per user: linking again replaces the previous link and reactivates it.
INSERT INTO provider_accounts (id, user_id, provider, external_account_id, display_name, encrypted_refresh_token, status)
VALUES ($1, $2, $3, $4, $5, $6, 'active')
ON CONFLICT (user_id) DO UPDATE SET
    provider = EXCLUDED.provider,
    external_account_id = EXCLUDED.external_account_id,
    display_name = EXCLUDED.display_name,
    encrypted_refresh_token = EXCLUDED.encrypted_refresh_token,
    status = 'active'
RETURNING *;

-- name: GetProviderAccountByUser :one
SELECT * FROM provider_accounts WHERE user_id = $1;

-- name: SetProviderAccountStatus :exec
UPDATE provider_accounts SET status = $2 WHERE id = $1;

-- name: DeleteProviderAccountByUser :one
DELETE FROM provider_accounts WHERE user_id = $1 RETURNING *;

-- name: AttachOrphanedMedia :execrows
-- After a re-link, re-attach media whose account link was removed.
UPDATE media SET provider_account_id = $2
WHERE user_id = $1 AND provider_account_id IS NULL AND provider_file_id IS NOT NULL;
