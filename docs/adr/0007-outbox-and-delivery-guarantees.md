# ADR-0007: Outbox pattern and end-to-end delivery guarantees

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
With RabbitMQ delivering jobs (ADR-0006), saving a job in Postgres and publishing its message are writes to two different systems. If we publish after committing and crash in between, the job is never run. If we publish before committing and the commit fails, a worker gets a message for a job that doesn't exist. This is the dual-write problem.

## Options considered
- **A — Publish straight from the webhook handler:** simplest, but loses jobs on a crash or when RabbitMQ is down, and makes webhook replies depend on RabbitMQ.
- **B — Outbox:** in the same transaction as the job change, insert an `outbox` row. A relay in the worker reads unsent rows, publishes them, waits for RabbitMQ to confirm, then marks them sent.
- **C — Read Postgres's change log (CDC):** no extra table, but needs extra infrastructure (e.g. Debezium) that's far too heavy for this project.

## Decision
**Option B.**
- **Every time a job becomes ready, an outbox row is written in the same transaction:** a new job (webhook), a retry (with `publish_after` = retry time) and a rescue by the reaper.
- **The relay** locks the rows it's sending (`FOR UPDATE SKIP LOCKED`), publishes persistent messages to a durable queue, and waits for publisher confirms before marking them sent. If publishing fails, nothing is marked and it tries again.
- **Workers ack only after the job's result is saved.** A message for a job that isn't `QUEUED` is acked and skipped. An unreadable message is rejected into the dead-letter queue. If the database can't be reached, the message is put back.
- **On startup** the worker gives every `QUEUED` job with no unsent outbox row a new one, which recovers messages lost by RabbitMQ.

## Guarantee
At-least-once delivery, made effectively-once by the state checks: a job may get several messages, but only one worker can move it from `QUEUED` to `RUNNING`, and only that worker can save its result.

## Failure cases
| What happens | Result |
|---|---|
| RabbitMQ down while webhooks arrive | Webhooks still get 202. Jobs and outbox rows wait in Postgres; they're sent once RabbitMQ is back. The worker reconnects on its own. (Tested.) |
| Relay publishes, then crashes before marking sent | The rows are sent again. Workers find the job no longer `QUEUED` (or claim it once) and skip the rest. |
| Postgres says SUCCEEDED but the message comes again | The worker acks and skips it. (Tested.) |
| Worker holds a message, then dies | RabbitMQ re-delivers it; the job is still `RUNNING`, so it's skipped. When the claim runs out the reaper re-queues the job with a new outbox row, and it runs again. (Tested with `kill -9`.) |
| Unreadable message | Rejected into `revio.review_jobs.dead` instead of looping. (Tested.) |
| RabbitMQ loses a sent message (e.g. its disk is wiped) | The job stays `QUEUED` until the next worker start, when the backfill sends a new message. |

## Consequences
- Easier: webhook replies never depend on RabbitMQ; no job is lost if either side crashes.
- Accepting: duplicate messages are normal, so every step of a review must be safe to repeat; a job may wait until the next worker start if RabbitMQ loses its message; sent outbox rows are never deleted yet.
- Revisit when: the outbox table gets large (add a cleanup), or we need recovery faster than "next worker start" (add a periodic backfill).
