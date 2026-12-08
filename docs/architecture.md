```
browser ──► Vite/React app ──/api, /auth──► Go server (API + worker pool) ──► Provider API
   │                                    │        │
   │                                    │        └─ local BlobStore: staging + thumbnails
   │                                    └─ PostgreSQL: linked account, media index (= job queue)
   └──────── 302 temporary link ────────────────────────────────────► Provider (originals)
```

## How it works

### Login

Sign-in is Keycloak, in Docker, on the `petty` realm. The browser holds an HttpOnly cookie; `sub` owns that user's photos and linked accounts. Ending one Keycloak session deletes that cookie's row in `login_sessions`. Deleting the user does not: Keycloak never tells Petty, so the cookie works until it expires. A user sessions' must be revoked via keycloak console before deleting a user. Details in [Keycloak](keycloak.md).

### API (spec-first)

`api/openapi.yaml` is the source of truth. `make generate` produces the Go
strict-server interfaces and types (`backend/internal/api`) and the TypeScript
types used by the `openapi-fetch` client (`frontend/src/api/schema.gen.ts`).
Errors always use `{"error": {"code": "...", "message": "..."}}`. `/api` requires
the Keycloak session cookie.

### Upload → ready

1. `POST /api/media/upload` streams each multipart file to staging on disk
   while computing its SHA-256 and sniffing its type, then inserts a
   `pending` media row. If the library already has that hash, the staged copy is
   discarded and the existing item is returned with `duplicate: true`.
2. A worker claims the row with
   `UPDATE … WHERE id = (SELECT … WHERE status='pending' AND next_attempt_at <= now() … ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1)`.
   The claim sets `processing` and `locked_at`.
3. The pipeline runs these steps:
   1. read EXIF date and orientation, or ffprobe data for videos;
   2. render `thumb_400` and `preview_1600` JPEGs (videos use a frame at 1s);
   3. upload the original to `/{id}{ext}` in the app folder root;
   4. mark the row `ready`, then delete the staged file.

   Each step first checks whether its output already exists, so a job that
   runs twice converges to the same result.

4. Failures retry with exponential backoff (30s, 1m, 2m, 4m, with ±20%
   jitter). After 5 attempts the row becomes `failed` with `last_error`, and
   the UI offers Retry. Running jobs heartbeat `locked_at`. A reaper resets
   jobs stuck in `processing` for more than 10 minutes.
5. If Dropbox rejects the credentials (`ErrNeedsReauth`), the account becomes
   `needs_reauth`. All jobs pause without using up attempts, and the
   UI shows a **Reconnect Dropbox** banner. Reconnecting resumes them. HTTP 429
   responses honour `Retry-After`: short waits are retried inline, long ones
   defer the job.

### Code layout

```
api/openapi.yaml                 API contract (source of truth)
backend/
  cmd/server/                    one binary: --mode=api|worker|all
  internal/api/                  generated server code (oapi-codegen)
  internal/http/                 handlers implementing the generated interface
  internal/auth/                 Keycloak login and signed OAuth state
  internal/media/                library domain: ingest, list, delete, thumbnails, metadata
  internal/worker/               JobSource (Postgres), pool, retry state machine, pipeline
  internal/provider/             StorageProvider/Connector interfaces, account service
  internal/provider/dropbox/     Dropbox adapter (plain net/http)
  internal/provider/onedrive/    OneDrive adapter (Microsoft Graph, plain net/http)
  internal/provider/gdrive/      Google Drive adapter (Drive v3, plain net/http)
  internal/provider/box/         Box adapter (Box Content API, plain net/http)
  internal/changes/              change detection: notifiers, debounced dispatcher, delta sync, fallback poll
  internal/provider/providertest/ in-memory provider mock for tests
  internal/blobstore/            BlobStore interface + local-disk implementation
  internal/crypto/               AES-256-GCM token encryption
  internal/db/                   goose migrations, sqlc queries (dbq)
frontend/src/
  api/                           generated types, typed client, TanStack Query hooks
  library/                       virtualized grid and viewer
  upload/                        upload queue with per-file progress
  pages/, components/            start page, onboarding, settings, app shell, reconnect banner
```

### Routing across accounts

- **Fill order:** link order. New files go to the first active account with room;
  a file must fit in one account.
- **On upload:** `POST /media/upload` assigns each file to an account, counting
  files already queued for it. If nothing has room the staged copy is deleted and
  it returns `507 storage_full`, so the rest of a batch still goes through. Before
  sending anything the frontend asks `POST /media/upload/check` which files fit,
  warns, and shows the others as "Didn't fit" with Retry.
- **In the worker:** the assigned account is tried first. Full accounts and ones
  that lost access are skipped. Any other error is retried normally, so an outage
  does not spill files onto other accounts.
- **Full after being accepted:** the file stays staged, retries every 15 minutes
  without using up attempts, and its tile says "Waiting for storage space". Linking
  an account retries it immediately.
- **Unknown limits:** an account that reports no quota (Dropbox team accounts) always
  counts as having room; the upload has the final say.
- **Disconnecting:** library entries for that account's files are removed; the files
  stay at the provider. Queued uploads move to another account, or are deleted if it
  was the last one. Files are never moved between accounts.

To link a second provider account, sign in to it first (or use a private window),
because it reuses the signed-in session.

### Change detection (webhooks)

Package `internal/changes` notices changes made directly in a linked account,
independent of the provider:

- A **`ChangeNotifier`** per provider receives its webhooks and only emits
  `AccountChanged{Provider, ProviderAccountID}`; it never syncs.
- The **`SyncDispatcher`** (an in-process `Dispatcher`; a real queue can replace
  it) debounces events per account (5s), so a burst of webhooks becomes one sync.
- The **`DeltaSyncer`** asks the adapter what changed (`provider.DeltaSource`,
  a separate interface from notification) from the account's stored cursor,
  hands the changes to a `ChangeHandler`, then saves the new cursor. An expired
  cursor restarts from the beginning.
- A **`Poller`** emits `AccountChanged` for every account on start and every
  `SYNC_POLL_INTERVAL` (15m), so missed webhooks are still picked up, and renews
  expiring subscriptions.

**Dropbox**: `GET /webhooks/dropbox` echoes `challenge`;
`POST` checks `X-Dropbox-Signature` (hex HMAC-SHA256 of the raw body with the app
secret, `DROPBOX_CLIENT_SECRET`), emits an event per linked account in
`list_folder.accounts` and answers 200 at once. Delta uses
`files/list_folder` and `list_folder/continue`. To receive webhooks, add
`https://<public host>/webhooks/dropbox` under **Webhooks** in the Dropbox app
console; it must be reachable from the internet.

**OneDrive**: Microsoft Graph needs a subscription per account.
It is created on link (resource `/me/drive/root`, change type `updated`, just
under the 30-day maximum), renewed by the poller when under 3 days remain, and
deleted on unlink. A 409 (one already exists, e.g. after a database reset) adopts
the existing subscription. `POST /webhooks/onedrive` echoes `validationToken` as
plain text during setup; otherwise it checks each notification's `clientState`
(a secret derived from `STATE_SIGNING_KEY`), maps `subscriptionId` to the account
and answers 202. Subscriptions need `WEBHOOK_BASE_URL` (public HTTPS, e.g. ngrok to
`HTTP_ADDR`); without it OneDrive relies on the poll. Delta follows the drive
root's delta link (Microsoft documents delta only there) and keeps files directly
in the app folder plus deletions by id; the first sync lists the app folder and
takes the latest token instead of enumerating the drive. Subfolders of the app
folder are not tracked.

**Google Drive**: each account gets a `changes.watch` channel,
opened on link with a token secret derived from `STATE_SIGNING_KEY`. Channels
last at most a week and cannot be extended, so the poller opens a replacement
when under 2 days remain and stops the old one; unlink stops it.
`POST /webhooks/gdrive` has an empty body: it checks `X-Goog-Channel-Token`,
ignores the `sync` message sent when a channel opens, maps `X-Goog-Channel-ID`
to the account and answers 200. Delta follows `changes.list` and keeps files in
the `Petty` folder plus removed or trashed files (by id); the first sync lists
the folder and takes a start page token. Like OneDrive, channels need
`WEBHOOK_BASE_URL`.

**Box**: Box allows no webhooks on the root folder, so each
account gets a v2 webhook on its `Petty` folder (file uploaded, moved,
renamed, copied, trashed, restored or deleted, and the folder trashed, restored
or deleted). `POST /webhooks/box` checks `Box-Signature-Primary` or
`-Secondary` (HMAC-SHA256 of the body plus `Box-Delivery-Timestamp`, at most 10
minutes old), maps `webhook.id` to the account and answers 200. Box webhooks do
not expire, but Box deletes ones without deliveries for weeks, so the poll
recreates missing ones (and moves them to a new folder or public URL). Delta
reads the `changes` event stream from the stored stream position. Box may
repeat or reorder events, so each changed file is looked up: in the folder it is
an addition, otherwise (trashed, deleted, moved out) a deletion by id. Box
accounts are also synced every 30 seconds, like Dropbox, since nothing documents
a webhook firing when the watched folder itself is trashed.

**Applying changes** (`media.Importer`, the `ChangeHandler`):

- **Added** photo or video: downloaded to staging and added to the library; the
  worker renders thumbnails but does not upload it again. Other files are skipped.
- **Replaced** with different content: re-imported as a new item.
- **Deleted** file or folder: its items are removed (thumbnails too); nothing
  remote is deleted, since it is already gone. Matched by `media.provider_path`.
- Petty's own uploads also arrive as changes and are skipped: by file id, by
  name (`<media id>.<ext>`) while still uploading, or by content hash.

**Trashing or deleting the app's folder:**

|              | Move to trash / recycle bin    | Restore                      | Delete permanently           |
| ------------ | ------------------------------ | ---------------------------- | ---------------------------- |
| Google Drive | photos hidden, still connected | photos shown again           | disconnected, photos removed |
| OneDrive     | disconnected, photos removed   | reconnect to bring them back | disconnected, photos removed |
| Box          | photos hidden, still connected | photos shown again           | disconnected, photos removed |
| Dropbox      | (app folders have no trash)    |                              | disconnected, photos removed |

- Before every sync, the sync worker asks Drive, Box and OneDrive where the folder is
  (`provider.FolderStater`). The folder's id is part of their sync cursors, so this
  works after a restart and never recreates the folder.
  - **Drive or Box, in the trash:** the account's `folder_trashed` flag hides its stored
    photos from the library (rows and thumbnails are kept) and uploads skip the
    account, as if it were full. No delta runs meanwhile, since the feed would
    report the trashed files as deletions. **Restored:** the flag is cleared and
    syncing resumes.
  - **Gone** (Drive: 404; Box: not found, not even in the trash; OneDrive: not found, which Graph also answers for an
    item in the recycle bin, so the two can't be told apart): `ErrFolderGone`,
    which disconnects the account and removes its photos. Reconnecting starts a
    fresh listing; the next upload creates a new folder.
  - **OneDrive order matters:** restore the folder first, then reconnect. Reconnecting
    while it is still in the recycle bin makes OneDrive create a new app folder, so
    the restored one is no longer the app's.
- **Dropbox:** deleting the app folder unlinks the app (Dropbox revokes the token)
  and sends no webhook, so Dropbox accounts are also synced every 30 seconds
  (`accessCheckInterval`, one `list_folder/continue` call each). A sync that finds a
  Dropbox account's access gone flags it and removes its photos; reconnecting lists
  the folder again and re-imports whatever is still there.
- An expired token (any provider) only flags the account; its photos stay.
- Whatever finds an account's access gone (a sync, an upload, a quota read) flags
  it and triggers a sync of it (`Accounts.OnAccessLost`), so its photos are removed
  where that applies. The frontend re-reads accounts every 5 seconds and refreshes
  the library when an account's state changes.

The first sync of a newly linked account lists everything already in its app
folder, so files left there from earlier (for example before a `make dev` wipe)
are imported.

## Decisions

Where the brief was ambiguous I picked the simplest option that keeps the
interfaces intact:

- **Stateless OAuth.** The signed `state` (HMAC-SHA256, 15 min) carries a
  nonce and the provider name, and acts as CSRF protection. The PKCE verifier is `HMAC(STATE_SIGNING_KEY,
"pkce:"+nonce)`, so nothing is stored between redirect and callback, and the
  verifier never appears in a URL. The callback always redirects to
  `FRONTEND_URL/library?connect=connected|denied|error`.
- **Refresh tokens are bound to their purpose.** The AES-GCM additional data
  is a fixed label, so the ciphertext can't be reused as another kind of
  secret. It starts with a version byte to allow key rotation later.
- **Access tokens are cached per refresh token** (sha256-keyed, in memory),
  so a re-link never reuses a stale token.
- **Upload idempotency at Dropbox.** Before uploading, the adapter calls
  `get_metadata` on the target path. A file of the right size there means a
  previous attempt succeeded, and its id is reused. Uploads use `mode:
overwrite` with a deterministic path.
- **Retry endpoint.** The brief asks for "retry" on failed items, so the
  spec adds `POST /media/{id}/retry` (resets attempts, back to `pending`).
- **The reaper counts an attempt.** A job reaped after a crash uses up an
  attempt, so a file that crashes the worker cannot loop forever.
- **Waiting is not failing.** While the account is missing or
  `needs_reauth`, jobs are skipped by the claim query and deferred without using
  attempts. Rate limits likewise defer to `Retry-After`.
- **Unlink clears that account's entries.** Unlinking revokes the token and
  deletes the account row plus the library entries, thumbnails and previews of its
  files. Originals at the provider are left untouched, and reconnecting does not
  bring the entries back. Unlinking the last account also deletes pending uploads.
- **Uploads require a linked account** (`409 not_linked`); onboarding links
  first anyway.
- **One file per upload request from the UI.** The endpoint accepts many,
  but per-request uploads give per-file progress and errors. Progress comes
  from swapping the typed `openapi-fetch` client's transport for
  XMLHttpRequest (`fetch` has no upload progress), so there are still no
  hand-written API calls.
- **Thumbnails are JPEG** (Go has no pure WebP encoder). `thumb_400` has a
  400px short side (long side capped at 1200) so square grid crops stay
  sharp. `preview_1600` fits within 1600×1600. Neither is ever upscaled, and
  transparency is flattened onto the dark background.
- **HEIC/AVIF.** Go cannot decode them, so metadata and thumbnails fall back
  to ffmpeg. Originals are stored untouched; browsers other than Safari may
  not display a HEIC original, but the preview always works.
- **`taken_at`** comes from EXIF `DateTimeOriginal` (camera local time, read
  in the server's time zone) or the video's `creation_time`. It falls back to
  the upload time, so items may move in the grid once processed.
- **Originals redirect** (`302`) with `Cache-Control: private, max-age=300`.
  Dropbox links last 4 hours, so reopening an item soon after skips the API
  call.
- **Deleting while processing.** The delete removes the row; the worker
  notices (`MarkMediaReady` affects 0 rows, or a foreign-key violation) and
  removes anything it already uploaded or rendered.
- **Housekeeping.** The reaper loop also removes staged files of rows that
  became `ready` but were not cleaned up (crash between the two steps), and
  `login_sessions` rows whose expiry has passed.
  Staged files from requests that failed before their row was inserted are
  deleted on the spot.
