# ADR-0004: Store the full webhook payload

- **Status:** Accepted
- **Date:** 2026-12-05

## Context
Every genuine webhook from GitHub is saved in `webhook_events` before we reply. We need to decide whether to keep the whole JSON body or only the few fields we use today (event type, action, repo, PR number, head SHA).

## Options considered
### Option A — Full payload as JSONB
- Pros: we can debug exactly what GitHub sent; we can replay old events after fixing a bug; new fields can be read later without waiting for new events; Postgres can still query inside the JSON.
- Cons: more storage (a PR event is ~10–30 KB); the payload can hold repo and user details, so it must be treated as data to protect.

### Option B — Extracted fields only
- Pros: small rows; only what we need.
- Cons: anything we didn't extract is lost for good; no replay; harder debugging.

## Decision
**Option A.** At our scale (hundreds of events a day at most) storage is tiny, and being able to replay and inspect events is worth much more. The fields used for queuing a review are also copied into `review_jobs` as proper columns, so normal queries never need to dig into the JSON.

## Consequences
- Easier: debugging, replaying events, adding features that need more payload fields.
- Accepting: larger table; payloads must not be logged or exposed carelessly.
- Revisit when: storage grows meaningfully — then add a retention job (e.g. delete payloads older than 90 days but keep the row).
