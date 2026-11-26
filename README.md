<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="frontend/public/logo.png">
    <img src="frontend/public/logo-dark.png" alt="Petty" width="120">
  </picture>
</p>

# Petty

One clean photo and video library, while the original files stay in **your own
cloud storage**. Supported providers: **Dropbox**, **OneDrive** (personal accounts), **Google Drive** and **Box**.

- Uploads go straight into the app folder of your Dropbox.
- Petty keeps only a metadata index and small thumbnails, so browsing neverdownloads originals.
- When you open an item, the backend asks Dropbox for a short-lived direct
  link and the browser downloads the original **from Dropbox**. The bytes never pass through our server.
- **Single-user for now.** There are no accounts or logins. (Login and users TODO).
  The start page's **Log in** button just enters the app, and there is one library.
- **Several storage accounts.** Link more than one and they act as one pool: new
  files go to the first account with room (see [Routing](#routing-across-accounts)).

```
browser ──► Vite/React app ──/api──► Go server (API + worker pool) ──► Dropbox API
   │                                    │        │
   │                                    │        └─ local BlobStore: staging + thumbnails
   │                                    └─ PostgreSQL: linked account, media index (= job queue)
   └──────── 302 temporary link ────────────────────────────────────► Dropbox (originals)
```

## Prerequisites

| Tool             | Version               | Used for                                                         |
| ---------------- | --------------------- | ---------------------------------------------------------------- |
| Go               | 1.27+                 | backend; `oapi-codegen` and `goose` are pinned as Go `tool` deps |
| Node.js          | 20+ (developed on 22) | frontend                                                         |
| Docker + Compose | recent                | PostgreSQL 16 (and the optional backend image)                   |
| ffmpeg / ffprobe | 6+                    | video posters and metadata, HEIC/AVIF decoding                   |
| sqlc             | 1.27+                 | only for `make generate`                                         |
| golangci-lint    | v2                    | only for `make lint`                                             |

On macOS: `brew install go node ffmpeg sqlc golangci-lint`.
On Debian/Ubuntu, `apt install ffmpeg` and install Go and Node from their websites.

## Create the Dropbox app

1. Go to <https://www.dropbox.com/developers/apps> and click **Create app**.
2. **Choose an API:** Scoped access.
3. **Choose the type of access:** **App folder**. Petty can only see
   `Apps/<your app name>/` and never touches the rest of your Dropbox.
4. Name the app (for example `petty-dev-yourname`) and create it.
5. On the **Permissions** tab, tick these scopes and click **Submit**:
   - `account_info.read`
   - `files.content.write`
   - `files.content.read`

   (`files.metadata.read` and `files.metadata.write` are implied by the content
   scopes.) If you change scopes later, existing links must reconnect.

6. On the **Settings** tab:
   - Under **OAuth 2 → Redirect URIs**, add
     `http://localhost:5173/api/providers/dropbox/callback` (the dev frontend
     origin, proxied to the API). For any other deployment, add
     `https://<your host>/api/providers/dropbox/callback`.
   - Copy the **App key** (`DROPBOX_CLIENT_ID`) and **App secret** (`DROPBOX_CLIENT_SECRET`).
7. While the app is in _development_ status, only you (and users you add on
   the Settings tab, up to 500) can link it. That is fine for development.

## Create the OneDrive app (optional)

OneDrive works with **personal** Microsoft accounts. Petty asks for
`Files.ReadWrite`, `User.Read` (the account name) and `offline_access` (refresh
tokens). It only ever reads and writes its own folder, `Apps/<app name>/`, but
it asks for the whole drive: since August 2026, apps newly consented with only
`Files.ReadWrite.AppFolder` get `403 accessDenied` on every drive call
([onedrive-api-docs #1929](https://github.com/OneDrive/onedrive-api-docs/issues/1929),
[#1930](https://github.com/OneDrive/onedrive-api-docs/issues/1930)), and
`Files.ReadWrite` is the only reported workaround. It also lets Petty read
the storage quota.

1. You need a Microsoft Entra tenant to register an app in. A free Azure account
   comes with one (its **Default Directory**): sign up at
   <https://azure.microsoft.com/free>.
2. In the [Microsoft Entra admin center](https://entra.microsoft.com), go to
   **Entra ID → App registrations → New registration**.
   - **Name:** for example `Petty`. The app folder is created as
     `Apps/<this name>/` in each linked OneDrive.
   - **Supported account types:** **Personal accounts only**.
   - **Redirect URI:** platform **Web**,
     `http://localhost:5173/api/providers/onedrive/callback` (for other
     deployments, `https://<your host>/api/providers/onedrive/callback`).
3. Copy the **Application (client) ID** from the overview page into
   `ONEDRIVE_CLIENT_ID`.
4. **Certificates & secrets → Client secrets → New client secret.** Copy the
   secret's **Value** (shown once) into `ONEDRIVE_CLIENT_SECRET`. Note the
   expiry date: create a new secret before it.
5. **API permissions → Add a permission → Microsoft Graph → Delegated
   permissions:** add `Files.ReadWrite` and `offline_access` (`User.Read` is
   there already). Each user consents when they connect, and Microsoft's
   consent screen will say the app can access all their files.

Microsoft issues a new refresh token on every refresh. The adapter saves each
one (encrypted, like the first), so a linked OneDrive keeps working past the
tokens' 90-day lifetime. Microsoft has no API for an app to revoke a personal
account's token, so unlinking only deletes Petty's copy; remove access at
<https://account.live.com/consent/Manage>.

## Create the Google Drive app (optional)

Petty asks for the full `drive` scope, which Google classes as **restricted**.
The narrower `drive.file` only shows an app the files it created itself, so photos
you add to the `Petty` folder through the Drive website or apps would never be
imported. Petty only reads the `Petty` folder it created at the root of My
Drive (a folder you make with the same name is left alone). A `Unicloud` folder
from before the app was renamed is renamed to `Petty` on first use (Box does the
same), so existing photos stay in the library. Drive has no
browser-openable download links, so originals are streamed through the server
(`/api/media/{id}/original/content`, with Range support for video seeking).

A restricted scope needs Google's verification and a security assessment only for
an app offered to the public. For personal use (just you, or fewer than 100 users
you know) it works unverified: the consent screen shows a "Google hasn't verified
this app" warning once, which you pass with **Advanced → Go to Petty**.

1. In the [Google Cloud console](https://console.cloud.google.com), create a
   project (or pick one), then **APIs & Services → Library → Google Drive API →
   Enable**.
2. **Google Auth Platform** (formerly *OAuth consent screen*) **→ Get started**:
   app name `Petty`, your email as support and developer contact, audience
   **External**.
3. **Data access → Add or remove scopes:** add
   `https://www.googleapis.com/auth/drive` (listed under restricted scopes).
   Nothing else is needed.
4. **Clients → Create client:** type **Web application**, authorized redirect URI
   `http://localhost:5173/api/providers/gdrive/callback` (for other deployments,
   `https://<your host>/api/providers/gdrive/callback`). Copy the client ID and
   secret into `GDRIVE_CLIENT_ID` and `GDRIVE_CLIENT_SECRET`.
5. **Audience:** while the app is in **Testing**, add your Google account under
   **Test users**, and know that Google expires refresh tokens after **7 days** in
   Testing: the account then shows "needs reconnecting". To avoid that, click
   **Publish app** (In production) and skip verification: the app stays usable
   unverified for you, behind the warning above, capped at 100 users.

Changing the scope of an already linked account needs a reconnect (Providers →
Reconnect) so Google asks for the new permission.

Webhooks: Drive calls `WEBHOOK_BASE_URL` + `/webhooks/gdrive` (HTTPS with a valid
certificate; ngrok works). Nothing is configured in the console for this:
Petty opens a `changes.watch` channel per account when you link it.

## Create the Box app (optional)

Box has no app-only folder, so Petty gets access to the whole Box account and
keeps originals in a `Petty` folder at its root, created when the account is
linked (an existing root folder of that name is used). Photos you add to that
folder through Box are imported. A free Box account has 10 GB, and files over
250 MB are refused (Petty then puts them in another account).

1. In the [Box developer console](https://app.box.com/developers/console),
   **Create Platform App** (Custom App), authentication **User Authentication
   (OAuth 2.0)**.
2. **Configuration:**
   - **OAuth 2.0 Redirect URI:** `http://localhost:5173/api/providers/box/callback`
     (for other deployments, `https://<your host>/api/providers/box/callback`).
   - **Application Scopes:** *Read all files and folders stored in Box*, *Write all
     files and folders stored in Box*, and *Manage webhooks*.
   - Copy the client ID and secret into `BOX_CLIENT_ID` and `BOX_CLIENT_SECRET`.
3. **Webhooks (optional):** on the app's **Webhooks** tab, **Manage Signature
   Keys**, generate a primary and a secondary key and put them in
   `BOX_WEBHOOK_PRIMARY_KEY` / `BOX_WEBHOOK_SECONDARY_KEY`. Webhooks also need
   `WEBHOOK_BASE_URL` (Box only calls HTTPS on port 443; ngrok works). Without
   them Box accounts are polled every 30 seconds, which still catches everything.

Box's docs don't mention PKCE, so the code exchange uses the client secret only.
Refresh tokens are single use (each refresh returns a new one, saved encrypted)
and expire after 60 days unused; Petty refreshes far more often than that.

## Quick start

```bash
cp .env.example .env
# Fill in DROPBOX_CLIENT_ID / DROPBOX_CLIENT_SECRET and generate the two keys:
#   TOKEN_ENC_KEY=$(openssl rand -base64 32)
#   STATE_SIGNING_KEY=$(openssl rand -base64 32)
make dev
```

`make dev` wipes the dev database and `backend/data`, starts Postgres in
Docker, builds the schema, then runs the Go
server (`--mode=all`: API and workers in one process) on `:8787` and the Vite dev
server on <http://localhost:5173>. Open it, click **Log in**, connect Dropbox
and drop some photos on the page. Ctrl+C also stops Postgres. Every run
starts empty (reconnect Dropbox each time); `make dev KEEP_DB=1` keeps the
previous data.

The schema is a single file, `backend/internal/db/migrations/00001_init.sql`.
Until launch, edit it directly; `make dev` rebuilds from it. After launch,
add new numbered migrations instead.

## Make targets

| Target                        | What it does                                                                          |
| ----------------------------- | ------------------------------------------------------------------------------------- |
| `make dev`                    | fresh DB + backend (API + worker) + Vite dev server (`KEEP_DB=1` keeps data)          |
| `make generate`               | `oapi-codegen` (Go strict server) + `sqlc` + `openapi-typescript` (TS client types)   |
| `make migrate`                | apply goose migrations to `DATABASE_URL` (`make migrate-down` rolls back one)         |
| `make test`                   | Go tests with `-race` (integration tests use `TEST_DATABASE_URL`) and a TS type check |
| `make lint`                   | `golangci-lint`, `oxlint` and `tsc`                                                   |
| `make build`                  | backend binary into `bin/` and the frontend bundle into `frontend/dist`               |
| `make docker`                 | build the backend image (includes ffmpeg)                                             |
| `make db-up` / `make db-down` | start or stop Postgres                                                                |
| `make db-reset`               | wipe the dev database and `backend/data`, then start Postgres                         |

To run the backend in Docker instead of `go run`:
`docker compose --profile app up --build`. It reads `.env`. Point the Vite
dev server at it as usual.

## Configuration

Every value is read from the environment. The Makefile loads `.env`
automatically. See `.env.example`.

| Variable                                                            | Default                                                                | Description                                                                            |
| ------------------------------------------------------------------- | ---------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| `DATABASE_URL`                                                      | `postgres://petty:petty@localhost:5432/petty?sslmode=disable` | PostgreSQL connection string                                                           |
| `TEST_DATABASE_URL`                                                 | `…/petty_test`                                                      | database for `make test`; each test gets a fresh schema                                |
| `AUTO_MIGRATE`                                                      | `true`                                                                 | run migrations on startup                                                              |
| `HTTP_ADDR`                                                         | `127.0.0.1:8787`                                                       | API listen address (localhost only: there is no authentication)                        |
| `FRONTEND_URL`                                                      | `http://localhost:5173`                                                | where the OAuth callback redirects the browser                                         |
| `MAX_UPLOAD_BYTES`                                                  | `2147483648` (2 GiB)                                                   | maximum size of one upload request                                                     |
| `TOKEN_ENC_KEY`                                                     | **required**                                                           | 32 bytes, base64. AES-256-GCM key for refresh tokens at rest                           |
| `STATE_SIGNING_KEY`                                                 | **required**                                                           | 32 bytes, base64. HMAC key for the OAuth `state` and PKCE verifier                     |
| `DROPBOX_CLIENT_ID` / `DROPBOX_CLIENT_SECRET`                       | –                                                                      | Dropbox "App key" / "App secret"; all provider vars empty disables it, partial is an error |
| `DROPBOX_REDIRECT_URI`                                              | –                                                                      | must exactly match a redirect URI registered on the app                                |
| `ONEDRIVE_CLIENT_ID` / `ONEDRIVE_CLIENT_SECRET` / `ONEDRIVE_REDIRECT_URI` | – | Microsoft Entra app registration (see above); empty disables OneDrive |
| `GDRIVE_CLIENT_ID` / `GDRIVE_CLIENT_SECRET` / `GDRIVE_REDIRECT_URI` | – | Google Cloud OAuth client (see above); empty disables Google Drive |
| `BOX_CLIENT_ID` / `BOX_CLIENT_SECRET` / `BOX_REDIRECT_URI` | – | Box Platform App (see above); empty disables Box |
| `BOX_WEBHOOK_PRIMARY_KEY` / `BOX_WEBHOOK_SECONDARY_KEY` | – | Box webhook signature keys; empty means Box is only polled |
| `SYNC_POLL_INTERVAL` | `15m` | fallback check of every linked account for outside changes (webhooks normally trigger it) |
| `WEBHOOK_BASE_URL` | – | public HTTPS address for provider webhooks (OneDrive subscriptions need it) |
| `DATA_DIR`                                                          | `./data`                                                               | BlobStore root (staging uploads and thumbnails), relative to the backend's working dir |
| `WORKER_CONCURRENCY`                                                | `2`                                                                    | worker goroutines                                                                      |
| `WORKER_POLL_INTERVAL`                                              | `2s`                                                                   | idle poll interval (uploads also wake workers immediately in `--mode=all`)             |
| `FFMPEG_PATH` / `FFPROBE_PATH`                                      | `ffmpeg` / `ffprobe`                                                   | binaries used by the worker                                                            |
| `LOG_LEVEL`                                                         | `info`                                                                 | `debug`, `info`, `warn` or `error`; logs are JSON (`log/slog`)                         |

The server takes `--mode=api|worker|all` (default `all`), so the API and
workers can later be deployed separately against the same database and
`DATA_DIR`.

## How it works

### API (spec-first)

`api/openapi.yaml` is the source of truth. `make generate` produces the Go
strict-server interfaces and types (`backend/internal/api`) and the TypeScript
types used by the `openapi-fetch` client (`frontend/src/api/schema.gen.ts`).
Errors always use `{"error": {"code": "...", "message": "..."}}`. There is no
authentication: every route is open, and the server only listens on
localhost by default.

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
  internal/auth/                 signed, expiring tokens (OAuth state)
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

To link a second Dropbox account, sign in to it first (or use a private window),
because Dropbox reuses the signed-in session.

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

**Dropbox** (implemented): `GET /webhooks/dropbox` echoes `challenge`;
`POST` checks `X-Dropbox-Signature` (hex HMAC-SHA256 of the raw body with the app
secret, `DROPBOX_CLIENT_SECRET`), emits an event per linked account in
`list_folder.accounts` and answers 200 at once. Delta uses
`files/list_folder` and `list_folder/continue`. To receive webhooks, add
`https://<public host>/webhooks/dropbox` under **Webhooks** in the Dropbox app
console; it must be reachable from the internet, so in local dev only the poll
runs.

**OneDrive** (implemented): Microsoft Graph needs a subscription per account.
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

**Google Drive** (implemented): each account gets a `changes.watch` channel,
opened on link with a token secret derived from `STATE_SIGNING_KEY`. Channels
last at most a week and cannot be extended, so the poller opens a replacement
when under 2 days remain and stops the old one; unlink stops it.
`POST /webhooks/gdrive` has an empty body: it checks `X-Goog-Channel-Token`,
ignores the `sync` message sent when a channel opens, maps `X-Goog-Channel-ID`
to the account and answers 200. Delta follows `changes.list` and keeps files in
the `Petty` folder plus removed or trashed files (by id); the first sync lists
the folder and takes a start page token. Like OneDrive, channels need
`WEBHOOK_BASE_URL`.

**Box** (implemented): Box allows no webhooks on the root folder, so each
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

| | Move to trash / recycle bin | Restore | Delete permanently |
|---|---|---|---|
| Google Drive | photos hidden, still connected | photos shown again | disconnected, photos removed |
| OneDrive | disconnected, photos removed | reconnect to bring them back | disconnected, photos removed |
| Box | photos hidden, still connected | photos shown again | disconnected, photos removed |
| Dropbox | (app folders have no trash) | | disconnected, photos removed |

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

## Decisions

Where the brief was ambiguous I picked the simplest option that keeps the
interfaces intact:

- **No accounts (for now).** Login, users and sessions were removed on
  request, so the schema has no `users`/`sessions` or `user_id`. Anyone who can reach
  the server uses the linked accounts, so `HTTP_ADDR` defaults to
  localhost. Multi-user would mean bringing `user_id` scoping back.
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
  became `ready` but were not cleaned up (crash between the two steps).
  Staged files from requests that failed before their row was inserted are
  deleted on the spot.

### Not done (out of scope or follow-ups)

User accounts (removed for now), albums, sharing, search, multiple
providers, mobile apps, and a production static-file setup for the frontend. Today `vite
build` output must be served by any static server that proxies `/api` to the
backend.
