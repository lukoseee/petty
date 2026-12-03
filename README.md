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
- **Log in** hits `/auth/login`. The callback sets a session cookie whose `sub`
  is the Keycloak subject. Photos and linked storage accounts are stored for
  that subject, and the API returns 401 without the cookie.
- **Several storage accounts.** Link more than one and they act as one pool: new
  files go to the first account with room (see [Routing](#routing-across-accounts)).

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

## Quick start

```bash
cp .env.example .env
# Fill in DROPBOX_CLIENT_ID / DROPBOX_CLIENT_SECRET and generate the two keys:
#   TOKEN_ENC_KEY=$(openssl rand -base64 32)
#   STATE_SIGNING_KEY=$(openssl rand -base64 32)
make keycloak-setup   # once: Keycloak with the master and petty realms
make dev
```

`make keycloak-setup` is a one-time step. It starts Keycloak, which creates the
`master` realm and a temporary admin (`admin`/`admin` in dev), and adds the
`petty` realm. Keycloak keeps this in its own `keycloak` database, which `make dev` never wipes; only `docker compose down -v` (which deletes the Postgres volume) removes it.

`make dev` wipes Petty's tables and `backend/data`, starts Postgres and Keycloak in
Docker, builds the schema, then runs the Go
server (`--mode=all`: API and workers in one process) on `:8787` and the Vite dev
server on <http://localhost:5173>. Open it, click **Log in**, connect Dropbox
and drop some photos on the page. Ctrl+C stops the app only. Keycloak stays on
`:8180` (and Postgres with it, because that is where Keycloak stores its data);
`make db-down` stops both. `make dev` starts Keycloak when nothing is already
answering on that port. Every run starts empty (reconnect Dropbox each time);
`make dev KEEP_DB=1` keeps the previous data.

The schema is a single file, `backend/internal/db/migrations/00001_init.sql`.
Until launch, edit it directly; `make dev` rebuilds from it. After launch,
add new numbered migrations instead.

## Make targets

| Target                        | What it does                                                                                                                                                                                                                                   |
| ----------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `make dev`                    | empty Petty tables + backend (API + worker) + Vite, plus ngrok on `WEBHOOK_BASE_URL` when set. Starts Keycloak on `:8180` if it is not already up; Ctrl+C leaves Keycloak and Postgres running (`KEEP_DB=1` keeps data, `NGROK=0` skips ngrok) |
| `make generate`               | `oapi-codegen` (Go strict server) + `sqlc` + `openapi-typescript` (TS client types)                                                                                                                                                            |
| `make migrate`                | apply goose migrations to `DATABASE_URL` (`make migrate-down` rolls back one)                                                                                                                                                                  |
| `make test`                   | Go tests with `-race` (integration tests use `TEST_DATABASE_URL`) and a TS type check                                                                                                                                                          |
| `make lint`                   | `golangci-lint`, `oxlint` and `tsc`                                                                                                                                                                                                            |
| `make build`                  | backend binary into `bin/` and the frontend bundle into `frontend/dist`                                                                                                                                                                        |
| `make docker`                 | build the backend image (includes ffmpeg)                                                                                                                                                                                                      |
| `make db-up` / `make db-down` | start Postgres / stop Postgres and Keycloak (data is kept)                                                                                                                                                                                     |
| `make keycloak-setup`         | one-time: start Keycloak (master realm + temporary admin) and create the `petty` realm; skips if already set up                                                                                                                                |
| `make keycloak-up`            | start Keycloak if nothing is already answering on `:8180`; admin console at <http://localhost:8180/admin>                                                                                                                                      |
| `make db-reset`               | drop Petty's tables and wipe `backend/data` (Keycloak's data is kept)                                                                                                                                                                          |

To run the backend in Docker instead of `go run`:
`docker compose --profile app up --build`. It reads `.env`. Point the Vite
dev server at it as usual.

### Not done (out of scope or follow-ups)

User accounts (removed for now), albums, sharing, search, multiple
providers, mobile apps, and a production static-file setup for the frontend. Today `vite
build` output must be served by any static server that proxies `/api` and `/auth` to the
backend.
