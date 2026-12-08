-- Pre-release: this file is the schema. Edit it directly; `make dev` wipes
-- and rebuilds the dev database from it. After launch, never edit an applied
-- migration: add new numbered files instead.

-- +goose Up
CREATE TABLE provider_accounts (
    id                      uuid PRIMARY KEY,
    -- Keycloak subject of the person who linked this account.
    user_id                 text NOT NULL,
    provider                text NOT NULL,
    external_account_id     text NOT NULL,
    display_name            text NOT NULL,
    encrypted_refresh_token bytea NOT NULL,
    status                  text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'needs_reauth')),
    created_at              timestamptz NOT NULL DEFAULT now(),
    -- Where the last change sync stopped (provider-specific); NULL = never synced.
    sync_cursor             text,
    -- The app's folder is in the provider's trash / recycle bin: its files are
    -- hidden from the library and uploads skip the account until restored.
    folder_trashed          boolean NOT NULL DEFAULT false,
    -- The provider's change subscription for this account, if it needs one
    -- (OneDrive; Dropbox's are app-wide), and when it expires.
    change_subscription_id         text,
    change_subscription_expires_at timestamptz,
    -- Extra id some providers need to stop a subscription (Google Drive's resourceId).
    change_subscription_resource   text,
    -- Relinking the same account for the same user updates it and keeps its id.
    UNIQUE (user_id, provider, external_account_id)
);

CREATE TABLE media (
    id                  uuid PRIMARY KEY,
    -- Keycloak subject of the owner. Set on the row because a file can be
    -- staged before it has a provider account.
    user_id             text NOT NULL,
    original_filename   text NOT NULL,
    mime_type           text NOT NULL,
    size_bytes          bigint NOT NULL,
    width               integer,
    height              integer,
    duration_ms         bigint,
    taken_at            timestamptz NOT NULL,
    sha256              bytea,
    status              text NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending', 'processing', 'ready', 'failed')),
    attempts            integer NOT NULL DEFAULT 0,
    next_attempt_at     timestamptz NOT NULL DEFAULT now(),
    locked_at           timestamptz,
    last_error          text,
    staging_key         text,
    -- The account holding the original, or (with no provider_file_id yet) the
    -- one it is assigned to. Assigned files count against that account's space.
    provider_account_id uuid REFERENCES provider_accounts (id) ON DELETE SET NULL,
    provider_file_id    text,
    -- Where the original is in that account, to match deletions reported by path.
    provider_path       text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    -- No linked account had room at the last attempt; the file stays staged.
    waiting_for_space   boolean NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX media_sha256_key ON media (user_id, sha256) WHERE sha256 IS NOT NULL;
-- Job queue: the worker polls pending rows in creation order.
CREATE INDEX media_pending_idx ON media (created_at) WHERE status = 'pending';
-- Reaper: finds rows stuck in processing.
CREATE INDEX media_processing_idx ON media (locked_at) WHERE status = 'processing';

CREATE TABLE media_derivatives (
    media_id uuid NOT NULL REFERENCES media (id) ON DELETE CASCADE,
    kind     text NOT NULL CHECK (kind IN ('thumb_400', 'preview_1600')),
    blob_key text NOT NULL,
    width    integer NOT NULL,
    height   integer NOT NULL,
    PRIMARY KEY (media_id, kind)
);

-- Keycloak browser sessions that may still be revoked. The cookie carries sid;
-- a back-channel logout deletes the row and the cookie stops working.
-- expires_at matches the cookie lifetime. The worker reaper deletes past rows.
CREATE TABLE login_sessions (
    sid text PRIMARY KEY,
    sub text NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX login_sessions_sub_idx ON login_sessions (sub);

-- +goose Down
DROP TABLE login_sessions;
DROP TABLE media_derivatives;
DROP TABLE media;
DROP TABLE provider_accounts;
