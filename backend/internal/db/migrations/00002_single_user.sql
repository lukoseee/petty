-- Single-user mode: no accounts, sessions or per-user scoping (for now).
-- Existing dev data is kept where possible:
--   * linked storage accounts are removed (their tokens were encrypted with a
--     per-user key binding) - reconnect once; media re-attach on relink;
--   * files that two users had both uploaded are de-duplicated (oldest kept).

-- +goose Up
DELETE FROM provider_accounts;

DELETE FROM media m
WHERE m.sha256 IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM media o
      WHERE o.sha256 = m.sha256
        AND (o.created_at, o.id) < (m.created_at, m.id)
  );

DROP TABLE sessions;

DROP INDEX media_user_sha256_key;
DROP INDEX media_user_taken_at_idx;
ALTER TABLE media DROP COLUMN user_id;
CREATE UNIQUE INDEX media_sha256_key ON media (sha256) WHERE sha256 IS NOT NULL;
CREATE INDEX media_taken_at_idx ON media (taken_at DESC, id DESC);

ALTER TABLE provider_accounts DROP COLUMN user_id;
-- Exactly one linked account.
ALTER TABLE provider_accounts
    ADD COLUMN singleton boolean NOT NULL DEFAULT true UNIQUE CHECK (singleton);

DROP TABLE users;

-- +goose Down
-- Best effort: restores the structure (empty users/sessions, nullable user_id).
CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text NOT NULL,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE sessions (
    id         bytea PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_id_idx ON sessions (user_id);

ALTER TABLE provider_accounts DROP COLUMN singleton;
ALTER TABLE provider_accounts ADD COLUMN user_id uuid UNIQUE REFERENCES users (id) ON DELETE CASCADE;

DROP INDEX media_taken_at_idx;
DROP INDEX media_sha256_key;
ALTER TABLE media ADD COLUMN user_id uuid REFERENCES users (id) ON DELETE CASCADE;
CREATE UNIQUE INDEX media_user_sha256_key ON media (user_id, sha256) WHERE sha256 IS NOT NULL;
CREATE INDEX media_user_taken_at_idx ON media (user_id, taken_at DESC, id DESC);
