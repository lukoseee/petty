-- Pre-release: this file is the schema. Edit it directly; `make dev` wipes
-- and rebuilds the dev database from it. After launch, never edit an applied
-- migration: add new numbered files instead.

-- +goose Up
CREATE TABLE provider_accounts (
    id                      uuid PRIMARY KEY,
    provider                text NOT NULL CHECK (provider IN ('dropbox')),
    external_account_id     text NOT NULL,
    display_name            text NOT NULL,
    encrypted_refresh_token bytea NOT NULL,
    status                  text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'needs_reauth')),
    created_at              timestamptz NOT NULL DEFAULT now(),
    -- Single-user for now: exactly one linked account.
    singleton               boolean NOT NULL DEFAULT true UNIQUE CHECK (singleton)
);

CREATE TABLE media (
    id                  uuid PRIMARY KEY,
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
CREATE UNIQUE INDEX media_sha256_key ON media (sha256) WHERE sha256 IS NOT NULL;
CREATE INDEX media_taken_at_idx ON media (taken_at DESC, id DESC);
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
