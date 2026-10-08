-- name: UpsertProviderAccount :one
-- There is exactly one account (singleton): linking again replaces it.
INSERT INTO provider_accounts (id, provider, external_account_id, display_name, encrypted_refresh_token, status)
VALUES ($1, $2, $3, $4, $5, 'active')
ON CONFLICT (singleton) DO UPDATE SET
    provider = EXCLUDED.provider,
    external_account_id = EXCLUDED.external_account_id,
    display_name = EXCLUDED.display_name,
    encrypted_refresh_token = EXCLUDED.encrypted_refresh_token,
    status = 'active'
RETURNING *;

-- name: GetProviderAccount :one
SELECT * FROM provider_accounts LIMIT 1;

-- name: SetProviderAccountStatus :exec
UPDATE provider_accounts SET status = $2 WHERE id = $1;

-- name: DeleteProviderAccount :one
DELETE FROM provider_accounts RETURNING *;

-- name: AttachOrphanedMedia :execrows
-- After a re-link, re-attach media whose account link was removed.
UPDATE media SET provider_account_id = $1
WHERE provider_account_id IS NULL AND provider_file_id IS NOT NULL;
