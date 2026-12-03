-- name: UpsertProviderAccount :one
-- Linking the same provider account again for this user updates it and keeps its id.
INSERT INTO provider_accounts (id, user_id, provider, external_account_id, display_name, encrypted_refresh_token, status)
VALUES ($1, $2, $3, $4, $5, $6, 'active')
ON CONFLICT (user_id, provider, external_account_id) DO UPDATE SET
    display_name = EXCLUDED.display_name,
    encrypted_refresh_token = EXCLUDED.encrypted_refresh_token,
    status = 'active',
    folder_trashed = false
RETURNING *;

-- name: ListProviderAccounts :many
-- Every linked account, for background sync. Link order is the fill order.
SELECT * FROM provider_accounts ORDER BY created_at, id;

-- name: ListProviderAccountsByUser :many
SELECT * FROM provider_accounts WHERE user_id = $1 ORDER BY created_at, id;

-- name: GetProviderAccount :one
SELECT * FROM provider_accounts WHERE id = $1;

-- name: GetProviderAccountForUser :one
SELECT * FROM provider_accounts WHERE id = $1 AND user_id = $2;

-- name: ListProviderAccountsByExternalID :many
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
-- A new account may have room: retry this user's waiting uploads now.
UPDATE media SET next_attempt_at = now() WHERE user_id = $1 AND status = 'pending' AND waiting_for_space;
