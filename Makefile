# Petty developer tasks. Run `make help` for a summary.

SHELL := /bin/bash

# Load .env (if present) and export it to every recipe.
-include .env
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
	docker compose up -d --wait db

.PHONY: keycloak-up
keycloak-up: db-up ## Create Keycloak's database if missing and start Keycloak (admin console on :8180)
	docker compose exec -T db psql -q -v ON_ERROR_STOP=1 -U petty -d postgres < deploy/postgres-keycloak.sql
	docker compose up -d keycloak

.PHONY: db-down
db-down: ## Stop Postgres and Keycloak (data is kept in a volume until the next db-reset)
	docker compose down

.PHONY: db-reset
db-reset: ## Wipe the dev database and local blobs (staging + thumbnails), then start Postgres
	docker compose down -v
	@dir="$${DATA_DIR:-./data}"; test -n "$$dir" && test "$$dir" != "/" && cd backend && rm -rf -- "$$dir"
	$(MAKE) db-up

.PHONY: dev
# `make dev` starts from an empty database; `make dev KEEP_DB=1` keeps the data.
# With WEBHOOK_BASE_URL set, it also runs ngrok on that URL so provider
# webhooks reach the backend; `make dev NGROK=0` skips it.
dev: $(if $(KEEP_DB),db-up,db-reset) migrate keycloak-up ## Fresh DB + Keycloak + backend (API + worker) + Vite (+ ngrok); Ctrl+C also stops Postgres and Keycloak
	@test -d frontend/node_modules || (cd frontend && npm install)
	@trap 'trap - INT TERM EXIT; docker compose stop keycloak db >/dev/null 2>&1; kill 0' INT TERM EXIT; \
	  echo "Keycloak admin console: http://localhost:$${KEYCLOAK_PORT:-8180}/admin (user $${KC_BOOTSTRAP_ADMIN_USERNAME:-admin})"; \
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
	docker compose --profile app build backend
