-- name: UpsertProviderAccount :one
-- Linking the same provider account again updates it and keeps its id.
INSERT INTO provider_accounts (id, provider, external_account_id, display_name, encrypted_refresh_token, status)
VALUES ($1, $2, $3, $4, $5, 'active')
ON CONFLICT (provider, external_account_id) DO UPDATE SET
    display_name = EXCLUDED.display_name,
    encrypted_refresh_token = EXCLUDED.encrypted_refresh_token,
    status = 'active',
    folder_trashed = false
RETURNING *;

-- name: ListProviderAccounts :many
-- Link order is also the order uploads fill accounts in.
SELECT * FROM provider_accounts ORDER BY created_at, id;

-- name: GetProviderAccount :one
SELECT * FROM provider_accounts WHERE id = $1;

-- name: GetProviderAccountByExternalID :one
SELECT * FROM provider_accounts WHERE provider = $1 AND external_account_id = $2;

-- name: GetProviderAccountBySubscription :one
SELECT * FROM provider_accounts WHERE provider = $1 AND change_subscription_id = $2;

-- name: SetProviderAccountSubscription :exec
UPDATE provider_accounts
SET change_subscription_id = $2, change_subscription_expires_at = $3, change_subscription_resource = $4
WHERE id = $1;

-- name: SetProviderAccountFolderTrashed :exec
UPDATE provider_accounts SET folder_trashed = $2 WHERE id = $1;

-- name: SetProviderAccountSyncCursor :exec
UPDATE provider_accounts SET sync_cursor = $2 WHERE id = $1;

-- name: SetProviderAccountStatus :execrows
UPDATE provider_accounts SET status = $2 WHERE id = $1 AND status <> $2;

-- name: SetProviderAccountToken :exec
-- Stores a refresh token the provider issued in place of the old one.
UPDATE provider_accounts SET encrypted_refresh_token = $2 WHERE id = $1;

-- name: DeleteProviderAccount :one
DELETE FROM provider_accounts WHERE id = $1 RETURNING *;

-- name: WakeMediaWaitingForSpace :exec
-- A new account may have room: retry waiting uploads now.
UPDATE media SET next_attempt_at = now() WHERE status = 'pending' AND waiting_for_space;
