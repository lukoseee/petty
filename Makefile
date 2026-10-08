# Unicloud developer tasks. Run `make help` for a summary.

SHELL := /bin/bash

# Load .env (if present) and export it to every recipe.
-include .env
export

DATABASE_URL      ?= postgres://unicloud:unicloud@localhost:5432/unicloud?sslmode=disable
TEST_DATABASE_URL ?= postgres://unicloud:unicloud@localhost:5432/unicloud_test?sslmode=disable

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

.PHONY: db-down
db-down: ## Stop Postgres (data is kept in a volume)
	docker compose down

.PHONY: dev
dev: db-up migrate ## Run Postgres, the backend (API + worker) and the Vite dev server
	@test -d frontend/node_modules || (cd frontend && npm install)
	@trap 'trap - INT TERM EXIT; kill 0' INT TERM EXIT; \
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
	cd backend && go build -o ../bin/unicloud ./cmd/server
	cd frontend && npm run build

.PHONY: docker
docker: ## Build the backend Docker image (includes ffmpeg)
	docker compose --profile app build backend
