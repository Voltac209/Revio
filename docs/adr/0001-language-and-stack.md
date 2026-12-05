# ADR-0001: Language and tech stack

- **Status:** Accepted
- **Date:** 2026-12-03

## Context
Solo learning project by a final-year student who is new to Spring, Kafka and most of the infra stack, studying LLD in parallel at ~20 hrs/week. The goal is to understand every moving part well enough to defend it in an interview — so a stack with less "magic" and fewer moving parts teaches more per hour. The original proposal was Java 21 + Spring Boot + Kafka + Redis + OpenTelemetry.

## Options considered
### Option A — Java 21 + Spring Boot + Kafka + Redis
- Pros: very common in enterprise job postings; Kafka is a strong resume keyword.
- Cons: Spring hides wiring behind annotations (hard to learn *and* build at once); Kafka + Redis add two systems to run, debug and reason about before the core problem is solved; the dual-write problem forces the outbox pattern on day one.

### Option B — Go + standard library + Postgres first, RabbitMQ later (chosen)
- Pros: explicit code, nothing hidden; goroutines/channels make the worker pool a natural first concurrency exercise; one database means the webhook event and its job are written in **one transaction** (no dual-write, no outbox needed); fewer containers to run.
- Cons: Go has no classes/inheritance, so LLD patterns look different than in Java textbooks; no Kafka on the resume (mitigated: RabbitMQ in Week 3, plus a Kafka design discussion in the stretch week).

### Option C — Go + Kafka + Redis
- Pros: keeps the "big infra" keywords.
- Cons: same complexity problem as A, just in a new language; Kafka is a log, while our workload is a job queue.

## Decision
**Option B.** Concretely:

| Layer | Choice | Why this one |
|---|---|---|
| Language | Go 1.25 | Simple, explicit, great concurrency primitives |
| HTTP | `net/http` (stdlib) | Go 1.22+ routing (`POST /webhooks/github`) is enough; no framework to learn |
| Database | PostgreSQL 17 | Durable, transactional; our queue in Week 2 and the source of truth for job state throughout |
| DB driver | `pgx` | The standard Postgres driver for Go |
| Migrations | `goose` | Plain `.sql` files, one tiny CLI |
| Queue | Week 2: Postgres table + `FOR UPDATE SKIP LOCKED`. Week 3: RabbitMQ for delivery, Postgres keeps job state | Learn the guarantees by hand first, then see exactly what a broker takes over and what new problems (dual write) it adds |
| Cache / rate limit | In-process (`sync.Mutex` map, `golang.org/x/time/rate`) | One worker process doesn't need a shared cache; Redis only if we scale out |
| Sandbox | Docker via `os/exec` calling the `docker` CLI | You can run the exact same command by hand to debug |
| Logging | `log/slog` (stdlib) | Structured JSON logs, no dependency |
| Metrics | Prometheus `client_golang` + Grafana | Industry standard, easy to wire |
| Tests | `testing` + `net/http/httptest` + a test Postgres DB | Stdlib first |
| Load test | k6 | Simple JS scripts |
| Local env | Docker Compose | One command to start dependencies |

## Consequences
- Easier: fewer systems to run; a single transaction gives us atomic "store event + enqueue job"; debugging = reading SQL rows.
- Harder: Postgres-as-queue has a throughput ceiling (fine at our scale — see DESIGN.md §3); we must be explicit about things Spring would do for us (config, wiring, graceful shutdown).
- Queue sequencing (amended 2026-12-03): Postgres queue first, then a deliberate migration to RabbitMQ in Week 3. Going straight to RabbitMQ was rejected for learning reasons: the broker hides the mechanics (claiming, leases, redelivery, backoff) that interviews probe, and "why RabbitMQ?" can only be answered credibly after running both. RabbitMQ chosen over Kafka because the workload is job distribution (queue), not event streaming (log). Detailed comparison in ADR-0006.
- Revisit when: we need >1 worker *host* (shared rate limits → Redis), or several services need to consume/replay the same events (→ Kafka). Stretch week covers that design.
