# Shortcuts for common commands. Run `make <name>`, e.g. `make test`.
include .env
export

.PHONY: up down migrate run test psql

up:      ## start Postgres and wait until it's healthy
	docker compose up -d --wait

down:    ## stop containers (data is kept)
	docker compose down

migrate: ## apply migrations to the dev database
	go run ./cmd/revio migrate

run:     ## run the API server
	go run ./cmd/revio api

test:    ## run all tests, with the race detector
	go test -race ./...

psql:    ## open a SQL shell on the dev database
	docker compose exec postgres psql -U revio -d revio
