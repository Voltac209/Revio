# ADR-0006: Deliver jobs through RabbitMQ, keep Postgres polling as a fallback

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
Workers first found jobs by polling `review_jobs` with `FOR UPDATE SKIP LOCKED` (ADR-0005). We added RabbitMQ to deliver jobs instead, and need to decide which one is the default and whether to keep both.

## Options considered
### Option A — Postgres polling only
- Pros: one system to run; job and delivery can never disagree; simple to inspect with SQL.
- Cons: every idle worker queries the database every second (4 workers ≈ 240 queries a minute doing nothing); new jobs wait up to a poll interval; more workers means more load on the database that also serves the webhook API.

### Option B — RabbitMQ only
- Pros: workers are pushed work the moment it's ready; the database isn't polled by workers; prefetch caps how many jobs each worker holds; a dead-letter queue catches unreadable messages.
- Cons: a second system that can be down; a job's state (Postgres) and its message (RabbitMQ) can disagree, so we need the outbox (ADR-0007) and workers that skip messages for jobs that aren't waiting.

### Option C — RabbitMQ by default, polling kept behind a setting
- Same as B, plus `QUEUE=postgres` runs everything without RabbitMQ.

## What we measured locally
- Latency: with polling, a new job started within ~1s (the poll interval). With RabbitMQ, within the relay interval (~0.5s), and it could go lower.
- RabbitMQ stopped for ~10s while 3 webhooks arrived: all were accepted (202), waited in the outbox, and ran within a second of RabbitMQ returning. The worker reconnected by itself (1s, 2s, 4s waits).
- Duplicate and unreadable messages: duplicates were skipped, the unreadable one went to the dead-letter queue.

## Decision
**Option C.** RabbitMQ is the default (`QUEUE=rabbitmq`). Polling stays because it's small, already tested, and useful when RabbitMQ isn't available. Postgres remains the only source of truth for job state in both modes. The relay still polls the `outbox` table, but that's one small query every 0.5s per worker process instead of one per idle worker.

Retries use the outbox too: a retried job gets an outbox row with `publish_after` set to the retry time, rather than a RabbitMQ retry queue with message TTLs. A TTL queue only expires messages from the front, so a long wait at the front would hold up shorter ones behind it, and it would split retry timing across two systems.

## Consequences
- Easier: adding workers doesn't add database polling; RabbitMQ's dashboard shows queue depth and the dead-letter queue.
- Harder: two systems to run and monitor; the outbox table needs cleaning up eventually.
- Revisit when: we run more than a few worker processes (one relay each), or the outbox grows large.
