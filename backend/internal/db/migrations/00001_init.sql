-- +goose Up
CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text NOT NULL,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
-- Emails are compared case-insensitively.
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE sessions (
    -- SHA-256 of the random token held in the cookie; the token itself is never stored.
    id         bytea PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_id_idx ON sessions (user_id);

CREATE TABLE provider_accounts (
    id                      uuid PRIMARY KEY,
    user_id                 uuid NOT NULL UNIQUE REFERENCES users (id) ON DELETE CASCADE,
    provider                text NOT NULL CHECK (provider IN ('dropbox')),
    external_account_id     text NOT NULL,
    display_name            text NOT NULL,
    encrypted_refresh_token bytea NOT NULL,
    status                  text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'needs_reauth')),
    created_at              timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE media (
    id                  uuid PRIMARY KEY,
    user_id             uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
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
    provider_account_id uuid REFERENCES provider_accounts (id) ON DELETE SET NULL,
    provider_file_id    text,
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX media_user_sha256_key ON media (user_id, sha256) WHERE sha256 IS NOT NULL;
CREATE INDEX media_user_taken_at_idx ON media (user_id, taken_at DESC, id DESC);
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

-- +goose Down
DROP TABLE media_derivatives;
DROP TABLE media;
DROP TABLE provider_accounts;
DROP TABLE sessions;
DROP TABLE users;
