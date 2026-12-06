# ADR-0005: Job state machine and retry policy

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
Review jobs sit in `review_jobs` and are run by a pool of workers. Workers can crash, run slowly, or run at the same time as each other, and a new commit can make a queued or running review pointless. We need to decide which states a job can be in, how a worker safely takes a job, and what happens when a job fails.

## States
```
QUEUED ──claim──▶ RUNNING ──ok──▶ SUCCEEDED
   ▲                 │
   └──fail, tries left (after a random delay)
                     │
                     ├──fail, no tries left──▶ DEAD
                     └──claim ran out (worker died)──▶ QUEUED, or DEAD if no tries left
QUEUED / RUNNING ──newer commit on the same PR──▶ SUPERSEDED
```

## Options considered
### Where to enforce the allowed moves
- **A — In SQL only:** every update says `WHERE state = <expected> AND locked_by = <me>` and reports whether it changed a row.
- **B — A Go transition table as well.** A Go check runs before the query, but it can't see what another worker did a millisecond ago, so it never catches anything the SQL condition misses.

### How workers take jobs
- **A — `FOR UPDATE SKIP LOCKED` plus a time-limited claim (lease):** each worker grabs ready rows nobody else is grabbing, and holds them only for a short time unless it renews.
- **B — Plain `SELECT` then `UPDATE`:** two workers can read the same row and both run it.
- **C — An advisory lock per job:** works, but locks disappear on reconnect and are harder to inspect than columns.

### Retry delay
- **A — Exponential with full jitter:** wait a random time between 0 and 5s×2^(attempt−1), up to 10 minutes.
- **B — Fixed delay:** simple, but a broken dependency gets hammered and failures retry in lockstep.

## Decision
- **SQL-only state rules (A).** The `CHECK` constraint lists valid states; each change is a guarded `UPDATE`. A `false` result means "this job is no longer yours", and the worker drops its result.
- **SKIP LOCKED + lease (A).** Claims last `JOB_LEASE` (30s); a running worker renews every third of that. A reaper puts back jobs whose claim ran out.
- **No separate `FAILED` state.** A failed attempt goes straight back to `QUEUED` (with `last_error` and a later `run_after`) or to `DEAD`, so there is no in-between state to get stuck in.
- **`attempts` counts claims**, so a crash uses up a try. A job that crashes its worker every time ends up `DEAD` instead of looping forever.
- **Supersede in the webhook transaction.** Inserting a job for a new commit marks older `QUEUED`/`RUNNING` jobs for the same PR `SUPERSEDED`. A worker running one finds out on its next lease renewal and stops.
- **Backoff: exponential with full jitter (A)**, 5s base, 10 minute cap, 5 tries (`JOB_MAX_ATTEMPTS`).

## Consequences
- Easier: every job's state, owner, try count and last error are visible with one SQL query; any number of workers can run safely.
- Accepting: a job can run more than once (crash after finishing but before saving the result), so every later step must be safe to repeat. Idle workers poll the table every second.
- Accepting: GitHub can deliver events out of order; if an older commit's event arrives after a newer one, the older commit wins. Rare, and fixed by the next push.
- Revisit when: polling load matters (Week 3 moves delivery to RabbitMQ), or reviews need per-attempt history (`review_runs` table).
