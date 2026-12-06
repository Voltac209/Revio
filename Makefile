# Shortcuts for common commands. Run `make <name>`, e.g. `make test`.
include .env
export

.PHONY: up down migrate run worker test psql smee

up:      ## start Postgres and RabbitMQ and wait until they're healthy
	docker compose up -d --wait

down:    ## stop containers (data is kept)
	docker compose down

migrate: ## apply migrations to the dev database
	go run ./cmd/revio migrate

run:     ## run the API server
	go run ./cmd/revio api

worker:  ## run the worker that processes review jobs
	go run ./cmd/revio worker

test:    ## run all tests, with the race detector
	go test -race ./...

psql:    ## open a SQL shell on the dev database
	docker compose exec postgres psql -U revio -d revio

smee:    ## forward GitHub webhooks from your smee.io channel to the local server
	npx --yes smee-client --url $(SMEE_URL) --target http://localhost:$(PORT)/webhooks/github
