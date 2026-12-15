# Petty developer tasks. Run `make help` for a summary.

SHELL := /bin/bash

# make dev loads .env-local; make prod loads .env-prod. Shared secrets are in
# .env.shared. Docker Compose does not read these unless we pass --env-file.
MODE := local
ifneq ($(filter prod,$(MAKECMDGOALS)),)
MODE := prod
endif
ENV_FILE := .env-$(MODE)
COMPOSE_FILES := -f docker-compose.yml
ifeq ($(MODE),prod)
COMPOSE_FILES += -f deploy/keycloak.proxy.yml
endif
COMPOSE := docker compose $(COMPOSE_FILES) --env-file .env.shared --env-file $(ENV_FILE)

-include .env.shared
-include $(ENV_FILE)
export

DATABASE_URL      ?= postgres://petty:petty@localhost:5432/petty?sslmode=disable
TEST_DATABASE_URL ?= postgres://petty:petty@localhost:5432/petty_test?sslmode=disable

GOOSE := cd backend && go tool goose -dir internal/db/migrations postgres

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

.PHONY: deps
deps: ## Install frontend dependencies and download Go modules
	cd backend && go mod download
	cd frontend && npm install

.PHONY: db-up
db-up: ## Start Postgres and wait until it is healthy
	$(COMPOSE) up -d --wait db

.PHONY: keycloak-up
keycloak-up: db-up ## Recreate Keycloak so KC_HOSTNAME matches the loaded env file
	$(COMPOSE) exec -T db psql -q -v ON_ERROR_STOP=1 -U petty -d postgres < deploy/postgres-keycloak.sql; \
	$(COMPOSE) up -d --wait --force-recreate --no-deps keycloak

.PHONY: keycloak-setup
# One-time: on an empty `keycloak` database Keycloak creates the master realm and
# a temporary admin (KC_BOOTSTRAP_ADMIN_*); this adds the petty realm. Skips
# when the petty realm already exists, so no admin login is needed after that.
keycloak-setup: keycloak-up ## One-time Keycloak setup: master realm + temp admin, petty realm
	@port="$${KEYCLOAK_PORT:-8180}"; \
	if curl -sf -o /dev/null "http://localhost:$$port/realms/petty"; then \
	  echo "Keycloak already set up (petty realm exists)."; exit 0; \
	fi; \
	kcadm() { $(COMPOSE) exec -T keycloak /opt/keycloak/bin/kcadm.sh "$$@" --config /tmp/kcadm.config; }; \
	kcadm config credentials --server http://localhost:8080 --realm master \
	  --user "$${KC_BOOTSTRAP_ADMIN_USERNAME:-admin}" --password "$${KC_BOOTSTRAP_ADMIN_PASSWORD:-admin}" \
	  || { echo "Could not log in as the temporary admin. If it was deleted, create the petty realm in the console." >&2; exit 1; }; \
	kcadm create realms -s realm=petty -s enabled=true; \
	echo; \
	echo "Keycloak is set up (realms: master, petty). Next:"; \
	echo "  1. Open http://localhost:$$port/admin and log in as $${KC_BOOTSTRAP_ADMIN_USERNAME:-admin} (temporary admin)."; \
	echo "  2. In the master realm, add a user for yourself, set a password (Credentials tab, not temporary)"; \
	echo "     and assign the realm role 'admin' (Role mapping tab)."; \
	echo "  3. Log in as that user and delete the temporary admin."; \
	echo "This persists across 'make dev'; only 'docker compose down -v' removes it."

.PHONY: db-down
db-down: ## Stop Postgres and Keycloak (data is kept in the volume)
	$(COMPOSE) down

.PHONY: db-reset
# Drops only Petty's tables: the volume, and Keycloak's database in it, stay.
db-reset: db-up ## Wipe Petty's tables and local blobs (staging + thumbnails); Keycloak's data is kept
	$(COMPOSE) exec -T db psql -q -v ON_ERROR_STOP=1 -U petty -d petty -c 'DROP SCHEMA public CASCADE' -c 'CREATE SCHEMA public'
	@dir="$${DATA_DIR:-./data}"; test -n "$$dir" && test "$$dir" != "/" && cd backend && rm -rf -- "$$dir"

.PHONY: dev
# `make dev` starts with empty Petty tables; `make dev KEEP_DB=1` keeps the data.
# Keycloak's data is never wiped here.
# With WEBHOOK_BASE_URL set, it also runs ngrok on that URL so provider
# webhooks reach the backend; `make dev NGROK=0` skips it.
dev: $(if $(KEEP_DB),db-up,db-reset) migrate keycloak-up ## Empty Petty tables + backend (API + worker) + Vite (+ ngrok). Starts Keycloak on :8180 if needed; Ctrl+C leaves it running
	@test -d frontend/node_modules || (cd frontend && npm install)
	@trap 'trap - INT TERM EXIT; kill 0' INT TERM EXIT; \
	  echo "Keycloak admin console: http://localhost:$${KEYCLOAK_PORT:-8180}/admin (first time: make keycloak-setup)"; \
	  if [ "$(NGROK)" != 0 ] && [ -n "$$WEBHOOK_BASE_URL" ]; then \
	    if command -v ngrok >/dev/null; then \
	      addr="$${HTTP_ADDR:-127.0.0.1:8787}"; port="$${addr##*:}"; \
	      echo "ngrok: $$WEBHOOK_BASE_URL -> localhost:$$port"; \
	      ngrok http "$$port" --url="$$WEBHOOK_BASE_URL" --log=stdout --log-level=warn & \
	    else \
	      echo "warning: WEBHOOK_BASE_URL is set but ngrok is not installed; webhooks will not arrive" >&2; \
	    fi; \
	  fi; \
	  (cd backend && go run ./cmd/server --mode=all) & \
	  (cd frontend && npm run dev) & \
	  wait

.PHONY: prod
# Same Postgres volume and Keycloak as `make dev`. Serves frontend/dist through
# Caddy instead of Vite. Ctrl+C stops Go; Caddy, Postgres, and Keycloak stay up.
# URLs come from .env-prod, including the Keycloak issuer and provider redirects.

prod: db-up migrate keycloak-up ## Build the static site, start Caddy, run Go. Loads .env-prod
	@test -d frontend/node_modules || (cd frontend && env -u NODE_OPTIONS npm install)
	cd frontend && env -u NODE_OPTIONS npm run build
	$(COMPOSE) --profile caddy up -d --force-recreate --no-deps caddy
	@echo "Site: $(FRONTEND_URL)  (Caddy on :80 -> frontend/dist, /api /auth /webhooks -> Go)"
	@echo "Keycloak: $(KC_HOSTNAME)  admin still at http://localhost:$${KEYCLOAK_PORT:-8180}/admin"
	@echo "Ctrl+C stops Go only"
	cd backend && go run ./cmd/server --mode=all

.PHONY: generate
generate: ## Regenerate Go server (oapi-codegen), queries (sqlc) and the TS client
	cd backend && go generate ./internal/api/ ./internal/db/
	cd frontend && npm run generate

.PHONY: migrate
migrate: ## Apply database migrations
	$(GOOSE) "$(DATABASE_URL)" up

.PHONY: migrate-down
migrate-down: ## Roll back the last migration
	$(GOOSE) "$(DATABASE_URL)" down

.PHONY: test
test: db-up ## Run Go tests (integration tests use TEST_DATABASE_URL) and the TS type check
	cd backend && TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race -count=1 ./...
	cd frontend && npx tsc -b

.PHONY: lint
lint: ## Run golangci-lint, oxlint and the TS type check
	cd backend && golangci-lint run ./...
	cd frontend && npm run lint && npx tsc -b

.PHONY: build
build: ## Build the backend binary and the frontend bundle
	cd backend && go build -o ../bin/petty ./cmd/server
	cd frontend && npm run build

.PHONY: docker
docker: ## Build the backend Docker image (includes ffmpeg)
	$(COMPOSE) --profile app build backend
