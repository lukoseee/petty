## Configuration

Every value is read from the environment. `make dev` loads `.env.shared` and
`.env-local`. `make prod` loads `.env.shared` and `.env-prod`. See `.env.example`.

| Variable                                                                  | Default                                                       | Description                                                                                 |
| ------------------------------------------------------------------------- | ------------------------------------------------------------- | ------------------------------------------------------------------------------------------- |
| `DATABASE_URL`                                                            | `postgres://petty:petty@localhost:5432/petty?sslmode=disable` | PostgreSQL connection string                                                                |
| `TEST_DATABASE_URL`                                                       | `…/petty_test`                                                | database for `make test`; each test gets a fresh schema                                     |
| `AUTO_MIGRATE`                                                            | `true`                                                        | run migrations on startup                                                                   |
| `HTTP_ADDR`                                                               | `127.0.0.1:8787`                                              | API listen address.                                                                         |
| `FRONTEND_URL`                                                            | `http://localhost:5173`                                       | where the OAuth callback redirects the browser                                              |
| `MAX_UPLOAD_BYTES`                                                        | `2147483648` (2 GiB)                                          | maximum size of one upload request                                                          |
| `TOKEN_ENC_KEY`                                                           | **required**                                                  | 32 bytes, base64. AES-256-GCM key for refresh tokens at rest                                |
| `STATE_SIGNING_KEY`                                                       | **required**                                                  | 32 bytes, base64. HMAC key for the session cookie, the OAuth `state`, and the PKCE verifier |
| `KEYCLOAK_ISSUER`                                                         | `http://localhost:8180/realms/petty`                          | petty realm issuer                                                                          |
| `KEYCLOAK_CLIENT_ID` / `KEYCLOAK_CLIENT_SECRET`                           | –                                                             | confidential client in the petty realm; both empty makes `/auth/login` return 503           |
| `KEYCLOAK_REDIRECT_URI`                                                   | `FRONTEND_URL/auth/callback`                                  | must match a redirect URI on that client                                                    |
| `SESSION_TTL`                                                             | `720h`                                                        | session cookie lifetime                                                                     |
| `COOKIE_SECURE`                                                           | `true`                                                        | `Secure` flag on the session cookie                                                         |
| `DROPBOX_CLIENT_ID` / `DROPBOX_CLIENT_SECRET`                             | –                                                             | Dropbox "App key" / "App secret"; all provider vars empty disables it, partial is an error  |
| `DROPBOX_REDIRECT_URI`                                                    | –                                                             | must exactly match a redirect URI registered on the app                                     |
| `ONEDRIVE_CLIENT_ID` / `ONEDRIVE_CLIENT_SECRET` / `ONEDRIVE_REDIRECT_URI` | –                                                             | Microsoft Entra app registration (see above); empty disables OneDrive                       |
| `GDRIVE_CLIENT_ID` / `GDRIVE_CLIENT_SECRET` / `GDRIVE_REDIRECT_URI`       | –                                                             | Google Cloud OAuth client (see above); empty disables Google Drive                          |
| `BOX_CLIENT_ID` / `BOX_CLIENT_SECRET` / `BOX_REDIRECT_URI`                | –                                                             | Box Platform App (see above); empty disables Box                                            |
| `BOX_WEBHOOK_PRIMARY_KEY` / `BOX_WEBHOOK_SECONDARY_KEY`                   | –                                                             | Box webhook signature keys; empty means Box is only polled                                  |
| `SYNC_POLL_INTERVAL`                                                      | `15m`                                                         | fallback check of every linked account for outside changes (webhooks normally trigger it)   |
| `WEBHOOK_BASE_URL`                                                        | –                                                             | public HTTPS address for provider webhooks (OneDrive subscriptions need it)                 |
| `DATA_DIR`                                                                | `./data`                                                      | BlobStore root (staging uploads and thumbnails), relative to the backend's working dir      |
| `WORKER_CONCURRENCY`                                                      | `2`                                                           | worker goroutines                                                                           |
| `WORKER_POLL_INTERVAL`                                                    | `2s`                                                          | idle poll interval (uploads also wake workers immediately in `--mode=all`)                  |
| `FFMPEG_PATH` / `FFPROBE_PATH`                                            | `ffmpeg` / `ffprobe`                                          | binaries used by the worker                                                                 |
| `LOG_LEVEL`                                                               | `info`                                                        | `debug`, `info`, `warn` or `error`; logs are JSON (`log/slog`)                              |

The server takes `--mode=api|worker|all` (default `all`), so the API and
workers can later be deployed separately against the same database and
`DATA_DIR`.
