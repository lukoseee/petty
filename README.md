<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="frontend/public/logo.png">
    <img src="frontend/public/logo-dark.png" alt="Petty" width="120">
  </picture>
</p>

# Petty

One clean photo and video library/manager/aggregator, while the original files stay in **your own
cloud storage**. Supported providers: **Dropbox**, **OneDrive**, **Google Drive** and **Box**.

- **Several storage accounts.** Link more than one and they act as one pool: new
  files go to the first account with room (see [Routing](#routing-across-accounts)).
- Uploads go straight into the app folder of your provider.
- Petty keeps only a metadata index and small thumbnails, so browsing never downloads originals (except some providers).
- Media sync betweens petty and provider: anything in provider is in petty, anything uploaded to petty is stored on provider.
- Uses Keycloak as the identity provider and manager.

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
cp .env.example .env.shared && cp .env.example .env-local
# Fill in client ids and secrets for each provider (webhook stuff aswell in some cases) and generate the two keys:
  - #TOKEN_ENC_KEY=$(openssl rand -base64 32)
  - #STATE_SIGNING_KEY=$(openssl rand -base64 32)
make keycloak-setup   # once: Keycloak with the master and petty realms
make dev
```

`make keycloak-setup` is a one-time step. It spins up Keycloak via Docker, which creates the
`master` realm and a temporary admin (`admin`/`admin` in dev), and adds the
`petty` realm. Keycloak keeps this in its own `keycloak` database, which `make dev` never wipes; only `docker compose down -v` (which deletes the Postgres volume) removes it.

`make dev` wipes Petty's tables and `backend/data`, starts Postgres and Keycloak in Docker, builds the schema, then runs the Go
server (`--mode=all`: API and workers in one process) on `:8787` and the Vite dev server on <http://localhost:5173>. Open it, click **Log in**, connect Dropbox and drop some photos on the page. Ctrl+C stops the app only. Keycloak stays on`:8180` (and Postgres with it, because that is where Keycloak stores its data);`make db-down` stops both. `make dev` starts Keycloak when nothing is already answering on that port. Every run starts empty (reconnect providers everytime);`make dev KEEP_DB=1` keeps the previous data.

The schema is a single file, `backend/internal/db/migrations/00001_init.sql`. Until launch, edit it directly; `make dev` rebuilds from it. After launch, add new numbered migrations instead.

## Make targets

| Target                        | What it does                                                                                                                                                              |
| ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `make dev`                    | empty Petty tables + backend (API + worker) + Vite, plus ngrok on `WEBHOOK_BASE_URL` when set. Starts Keycloak on `:8180` if it is not already up (`NGROK=0` skips ngrok) |
| `make generate`               | `oapi-codegen` (Go strict server) + `sqlc` + `openapi-typescript` (TS client types)                                                                                       |
| `make migrate`                | apply goose migrations to `DATABASE_URL` (`make migrate-down` rolls back one)                                                                                             |
| `make test`                   | Go tests with `-race` (integration tests use `TEST_DATABASE_URL`) and a TS type check                                                                                     |
| `make lint`                   | `golangci-lint`, `oxlint` and `tsc`                                                                                                                                       |
| `make build`                  | backend binary into `bin/` and the frontend bundle into `frontend/dist`                                                                                                   |
| `make docker`                 | build the backend image (includes ffmpeg)                                                                                                                                 |
| `make db-up` / `make db-down` | start Postgres / stop Postgres and Keycloak (data is kept)                                                                                                                |
| `make keycloak-setup`         | one-time: start Keycloak (master realm + temporary admin) and create the `petty` realm; skips if already set up                                                           |
| `make keycloak-up`            | start Keycloak if nothing is already answering on `:8180`; admin console at <http://localhost:8180/admin>                                                                 |
| `make db-reset`               | drop Petty's tables and wipe `backend/data` (Keycloak's data is kept)                                                                                                     |

To run the backend in Docker instead of `go run`:
`docker compose --profile app up --build`. Run it through `make` so it sees `.env.shared`. Point the Vite
dev server at it as usual.

### Not done (out of scope or follow-ups)

Albums, sharing, search, multiple providers, mobile apps, and a production static-file setup for the frontend. Today `vite
build` output must be served by any static server that proxies `/api` and `/auth` to the
backend.
