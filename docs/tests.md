### Tests

`make test` runs:

- `crypto`: round trip, random nonces, tamper, wrong key and wrong AAD.
- `worker`: backoff schedule; the retry state machine (retry, fail after 5,
  permanent errors, needs-reauth and rate-limit deferral, shutdown requeue);
  Postgres claim order and eligibility; concurrent `SKIP LOCKED` claims; the
  reaper; routing across accounts (full, lost access, outage, retry after a
  crash, all full) and admission; full image and video pipelines (against
  `providertest`);
  crash-midway idempotency;
  duplicates rejected at upload; reauth pause and resume.
- `http`: requests against the real handlers (`httptest`) with an in-memory
  provider (`providertest`): no account endpoints or cookies, OAuth + PKCE
  and callback state checks, several linked accounts, `507 storage_full`,
  upload validation (415/413/409), pagination,
  original redirect, unlink and relink.
- `changes`: debounce collapsing a burst into one sync per account, delta paging
  and cursor saving, cursor reset, inactive accounts skipped, the fallback poll.
- `dropbox`: the webhook: challenge response, valid and invalid signatures,
  unknown accounts ignored.
- `gdrive`: OAuth + PKCE and account lookup, revoked refresh token, upload into
  the `Petty` folder (single and chunked resumable), idempotent re-upload,
  `storageQuotaExceeded`, quota, ranged download, trash on delete, folder-only
  delta and token reset; webhook token and `sync` handling, channel
  open / replace / stop.
- `box`: OAuth and account lookup, single-use refresh tokens saved (and a failed
  save retried), revoked token, upload into the `Petty` folder (multipart and
  chunked sessions with SHA-1 digests and a delayed commit), reuse of a matching
  upload and replacement of a different one, full account, concurrent first
  uploads sharing one folder, direct links and ranged downloads without the token
  on the download host, delta from the event stream (additions, moves out, trash,
  duplicates, reset), folder trashed / restored / deleted; webhook signatures
  (either key, stale, wrong) and webhook create / recreate / replace / move /
  delete.
- `onedrive` webhooks: validation echo, `clientState` check, unknown
  subscriptions, create / renew / recreate after 404 / adopt on 409 /
  unsubscribe, no public URL; app-folder delta, 410 reset, download redirect.
- `onedrive`: the adapter against an `httptest` stand-in for Microsoft's
  endpoints: refresh-token rotation and saving, `invalid_grant`, `507
quotaLimitReached` on simple and session uploads, chunked sessions, idempotent
  re-upload, quota fallback, download links and delete.
- `media`, `auth`, `blobstore`: type sniffing, EXIF orientation, derivative
  sizes, video probing, signed tokens and key validation.

Integration tests are skipped when `TEST_DATABASE_URL` is unset. Video tests
are skipped when ffmpeg is missing.
