# Revio — Project Plan

AI code review bot (GitHub App). Learning-first build: understand every component well enough to defend it in an interview.

> This file is the single place to look for **what** we're building, **how** we're working, **which tech** we chose and **why**, and **what's next**. Detailed design lives in [DESIGN.md](DESIGN.md); individual decisions live in [adr/](adr/).

## Contents
1. [Project overview](#1-project-overview)
2. [About me & constraints](#2-about-me--constraints)
3. [How we work](#3-how-we-work)
4. [Tech stack & why](#4-tech-stack--why)
5. [The queue decision (Postgres → RabbitMQ, not Kafka)](#5-the-queue-decision-postgres--rabbitmq-not-kafka)
6. [Interview defense notes](#6-interview-defense-notes)
7. [Weekly plan](#7-weekly-plan)
8. [Current status & next steps](#8-current-status--next-steps)
9. [Document index](#9-document-index)

---

## 1. Project overview

A GitHub App that, when a pull request is opened or updated:
1. **Receives** the GitHub webhook — verifies its signature, stores it, replies 2xx in milliseconds.
2. **Queues** a review job.
3. A **worker** runs an LLM agent that reads the diff, pulls in related files using tools, and runs lint/tests in a Docker sandbox.
4. **Posts** review comments on specific lines of the PR.

**The core architectural idea:** *receiving an event* and *doing the work* are separate problems with opposite needs.
- Receiving must be **fast and never lose anything** — GitHub waits ~10s for a 2xx, and does **not** automatically retry failed deliveries.
- The work is **slow and failure-prone** — 30–120s of LLM and GitHub API calls.
- So the webhook handler only verifies, stores and acks. A queue sits between the halves, absorbing bursts and letting workers fail and retry without GitHub knowing.
- Because any message can arrive twice (at-least-once delivery), every step must be **idempotent** — e.g. a `UNIQUE` constraint on GitHub's `X-GitHub-Delivery` ID.

## 2. About me & constraints

| | |
|---|---|
| Role | Final-year CS student; backend resume project |
| Time | ~20 hrs/week, studying LLD in parallel; no fixed deadline |
| Go | New to Go (confirmed 2026-12-05) |
| Spring / Kafka | Never used (no longer in the stack) |
| SQL | Basic queries and joins |
| Docker | Basic |
| Local tools | Go 1.25, Docker 29, Homebrew (macOS, Apple Silicon) |

## 3. How we work

**Mentor rules** (from the original brief):
- **Explain before coding.** Concept and why it's needed → 2–3 design options with trade-offs → I pick → then implement.
- **I write the core logic.** For key parts (idempotency, worker pool, retry/backoff, agent loop, context chunking) I get the interface, tests and hints, write the implementation, then get a strict code review.
- **Small steps.** One component at a time; every step ends in something runnable and testable.
- **Record decisions.** An ADR in `docs/adr/` for every significant choice (template: [0000-template.md](adr/0000-template.md)).
- **Failure thinking.** For every component: "what happens if this fails / runs twice / is slow?" — answered before moving on.
- **No unexplained dependencies or abstractions.** Every library gets a one-line justification.

**Task tags** used in the weekly plan:
- `[you]` — core logic, written by me; mentor provides interface, tests, hints, then reviews.
- `[pair]` — built together; I drive, mentor explains.
- `[setup]` — plumbing; mentor can scaffold, I read every line.

Each week also has an **LLD tie-in**. Go has no classes or inheritance — patterns are built from **interfaces + composition**. Noticing how a Java-textbook pattern maps to Go is itself LLD practice.

## 4. Tech stack & why

Full reasoning: [ADR-0001](adr/0001-language-and-stack.md).

**Guiding principle:** pick the simplest tool that still teaches the concept. Less "magic" = more understanding per hour = easier to defend.

| Layer | Choice | Why | Replaced |
|---|---|---|---|
| Language | **Go 1.25** | Explicit code, nothing hidden; goroutines make the worker pool a natural concurrency exercise | Java 21 + Spring Boot (annotations hide wiring; hard to learn *and* build at once) |
| HTTP | **`net/http`** (stdlib) | Go 1.22+ routing is enough; no framework to learn | Spring MVC |
| Database | **PostgreSQL 17** + `pgx` driver | Durable, transactional; queue in Week 2, source of truth for job state throughout | — |
| Migrations | **goose** | Plain `.sql` files | Flyway |
| Queue | **Postgres table (Week 2) → RabbitMQ (Week 3)** | See section 5 | Kafka |
| Cache / rate limit | **In-process** (`sync.Mutex` map, `x/time/rate`) | One worker process doesn't need a shared cache | Redis (stretch week, if scaling out) |
| Sandbox | **Docker** via `os/exec` + `docker` CLI | Same command can be run by hand to debug | Docker SDK |
| Logging | **`log/slog`** (stdlib) | Structured logs, no dependency | — |
| Metrics | **Prometheus + Grafana** | Industry standard, easy to wire | Full OpenTelemetry tracing (most setup, least learning at this size) |
| Tests | **`testing` + `httptest`** + test Postgres DB | Stdlib first | JUnit + Testcontainers |
| Load test | **k6** | Simple JS scripts | — |
| Local env | **Docker Compose** | One command for all dependencies | — |
| LLM | **TBD in Week 5** (ADR-0009) | Decide on quality vs cost vs latency vs tool-calling support | — |

## 5. The queue decision (Postgres → RabbitMQ, not Kafka)

This was discussed at length because it's the most interview-probed part of the design.

### Queue vs log — the concept to know cold
- **Queue** (RabbitMQ, SQS): a message is handed to one worker and removed once acknowledged. Built for **distributing jobs**.
- **Log** (Kafka): messages are kept; many independent consumers each track their own position (offset) and can replay history. Built for **streaming events** to many systems.
- Revio's workload is **job distribution** → a queue fits; Kafka is the wrong shape.

### Options compared

| Tool | Model | Retries / DLQ | Ease | Resume value |
|---|---|---|---|---|
| **Postgres table** | `FOR UPDATE SKIP LOCKED` + leases | You build it (`run_after`, attempts, reaper) | Easy to see — every state is a row | Shows fundamentals |
| **RabbitMQ** ✅ | Classic queue: take → ack, or requeue | Dead-letter exchanges built in; delayed retry via TTL queue trick or plugin | Easy; management UI shows messages moving | High; commonly asked |
| NATS JetStream | Queue or log; tiny Go server | Built-in redelivery with backoff + max attempts (cleanest) | Very easy; great Go client | Medium |
| Redis Streams | Light log with consumer groups | Manual (claim pending messages yourself) | Easy if using Redis | Medium |
| AWS SQS | Receive → hidden (visibility timeout) → delete | Built-in delays + DLQ | Simplest concepts; cloud-only (LocalStack locally) | High for AWS shops |
| Kafka ❌ | Partitioned log, offsets, consumer groups | No native delayed delivery; retry topics | Hardest | High — but hard to justify here |

### Decision: build on Postgres first, then migrate to RabbitMQ
1. **Week 2 — Postgres queue.** Write claiming, leases, retries, backoff and crash recovery by hand, where every state is visible with a `SELECT`. Event and job are written in **one transaction** → no dual-write problem.
2. **Week 3 — RabbitMQ for delivery.** Now saving the event (Postgres) and publishing the job (RabbitMQ) are two writes → meet the **dual-write problem** for real and solve it with the **outbox pattern**.
3. **Kafka** — design discussion only (stretch week).

**Key principle: RabbitMQ *delivers* jobs; Postgres *knows* what state each job is in.**

### Why not go straight to RabbitMQ?
It would work, but it's the weaker choice for **learning and defending**:
- **The broker hides the mechanics** interviews probe — claiming, leases, redelivery, backoff become config flags instead of code I understand.
- **I can't see failures happen.** In Postgres I watch a row go RUNNING → lease expired → QUEUED. In RabbitMQ the message just quietly reappears.
- **Too many new things at once** (Go + transactions + outbox + RabbitMQ in two weeks) → understanding by copying, which fails at the second follow-up question.
- **No credible answer to "why RabbitMQ?"** without having run the alternative. After both: "I ran both, here's what changed."
- **I need a Postgres jobs table anyway** (state, supersede, attempts, cost) — going direct adds a second source of truth without removing the first.

Cost of this approach: ~1 extra week. Week 3 is the first thing to cut if behind — the Week 2 Postgres queue is complete on its own.

## 6. Interview defense notes

**Rule for the resume:** only list a technology I could discuss at a whiteboard for 15 minutes, including its failure modes.

### RabbitMQ — questions to be ready for

| Question | Answer to be able to give |
|---|---|
| **"You had a working Postgres queue. Why add RabbitMQ?"** (the real trap) | Never claim load required it. Honest answers: independent scaling/failure of ingest vs workers without DB polling; built Postgres first to learn fundamentals, then migrated to learn what changes (dual write → outbox); "at this exact scale I'd honestly keep Postgres — here's when RabbitMQ wins." |
| How do you ensure a message isn't lost? | All three: durable queue + persistent messages + publisher confirms. |
| Worker crashes mid-review? | No ack → RabbitMQ redelivers. Processing is at-least-once → consumer must be idempotent (check job state in Postgres first). |
| How do you retry with a delay? | Retry queue with message TTL that dead-letters back to the main queue, or the delayed-message plugin. *Fiddliest part — know it well.* |
| A message always fails? | After max attempts → dead-letter queue for inspection. |
| What is prefetch? | Max unacked messages per consumer. For slow 2-minute jobs use 1, so one worker doesn't hoard jobs. |
| Is ordering guaranteed? | Only for one queue + one consumer. With many workers, handle ordering via supersede logic on `head_sha`, not queue order. |
| Postgres says SUCCEEDED but the message is redelivered? | Idempotent consumer: check state before working; ack and skip. |
| RabbitMQ is down? | Event + outbox row are committed in one Postgres transaction; relay publishes when RabbitMQ returns. Nothing lost. |
| How would you do this without a broker? | I did — Week 2: `SKIP LOCKED`, leases, reaper, backoff column. |
| Why not Kafka? | Queue vs log: I distribute jobs, I don't stream events. I'd move to Kafka if multiple services needed the same PR events or replay. |

### Kafka — why it's a trap if used without deep understanding
Interviewers drill down until you run out of answers. Typical chain:
1. Why Kafka? ("it's scalable" is weak — name the specific problem)
2. Ordering? (per partition only — what's your partition key?)
3. Consumer crashes after processing, before committing offset? (reprocessing → idempotency)
4. DB write, then publish, crash in between? (dual write → outbox)
5. Retry with backoff? (no native delay → retry topics)
6. Poison message? (blocks partition → dead-letter topic)
7. 2-minute processing vs consumer group rebalancing? (`max.poll.interval.ms` exceeded → rebalance → duplicates)
8. **Why not a Postgres table?** — at this scale, very hard to defend Kafka.

Takeaway: Kafka stays off the resume unless all 8 can be answered without notes.

### The stack story (2-sentence version)
> "I started with a Postgres-backed queue so ingest and enqueue were one transaction and I could see every state. Then I moved delivery to RabbitMQ, hit the dual-write problem, solved it with an outbox, and kept Postgres as the source of truth for job state."

---

## 7. Weekly plan

**Pace:** 10 weeks (Week 0–9) + an optional stretch week.

**Weekly rhythm:** concept → options → ADR → build (`[you]`/`[pair]`/`[setup]`) → failure review → runnable deliverable.

### Week 0 — Foundations: Go, Postgres, Docker Compose

**Goal:** a small Go HTTP server talking to Postgres in Docker, with a passing test.

Concepts: Go packages & modules, structs/methods/interfaces, errors as values, `context.Context`, goroutines & channels (intro), how `net/http` handles a request, database migrations, connection pools, containers vs images.

- [ ] `[setup]` `git init`, `.gitignore`, push to a GitHub repo
- [ ] `[pair]` `go mod init`, project layout (`cmd/revio/`, `internal/...`), why `internal/` exists
- [ ] `[pair]` `net/http` server with `GET /healthz`; read config from env vars; graceful shutdown on Ctrl+C
- [ ] `[setup]` `compose.yaml` with Postgres (volume, health check, test database)
- [ ] `[you]` First goose migration with one table; `GET /ping` reads from it via a `pgx` pool
- [ ] `[pair]` First tests: handler test with `httptest`; DB test against a test database
- [ ] ADR-0002: Data access — plain `pgx` + hand-written SQL vs `sqlc` (generated from SQL) vs an ORM (GORM)
- [ ] ADR-0003: Deployment shape — one binary with `api`/`worker` modes vs two binaries

**Deliverable:** `docker compose up -d && go run ./cmd/revio` → `/healthz` returns 200; `go test ./...` passes.
**LLD tie-in:** Dependency Inversion — pass interfaces into constructors (`NewServer(store Store)`) instead of creating dependencies inside.

---

### Week 1 — Design doc + webhook receiver

**Goal:** GitHub sends a real PR event to your laptop; you verify it, store it exactly once, and respond in milliseconds.

Concepts: sync vs async processing, why webhooks must respond fast, at-least-once delivery and idempotency, HMAC and timing attacks, GitHub App auth (App JWT → installation token).

- [ ] `[pair]` `docs/DESIGN.md`: requirements, scale estimates, architecture diagram, data model
- [x] `[setup]` Register a GitHub App (permissions: pull requests R/W, contents R; events: `pull_request`); store private key + webhook secret outside git
- [x] `[setup]` Forward webhooks to localhost via smee.io
- [ ] `[pair]` Auth flow by hand: sign an App JWT (RS256) → exchange for an installation access token → call one API endpoint with `curl`
- [x] `[you]` `VerifySignature(secret, body, header) error`: HMAC-SHA256 over the **raw body**, constant-time compare (`hmac.Equal`)
- [x] `[you]` Idempotent ingest: store raw event keyed by `X-GitHub-Delivery`, enforced by a DB unique constraint (not check-then-insert)
- [x] `[pair]` `POST /webhooks/github` handler: verify → store event **and** create job in one transaction → 2xx; ignore irrelevant actions
- [x] `[pair]` Table-driven tests: valid/invalid/missing signature, duplicate delivery, irrelevant event
- [x] ADR-0004: Raw event storage (full payload as JSONB vs extracted fields only)
- [ ] Failure review: secret leaked? DB down when webhook arrives? Same delivery twice at the same instant? GitHub never delivers an event?

**Deliverable:** open a PR on a test repo → rows appear in `webhook_events` and `review_jobs`; redeliver from GitHub UI → still one of each.
**LLD tie-in:** Middleware chain (Chain of Responsibility): `withLogging(withSignatureCheck(handler))`.

---

### Week 2 — Job queue, state machine, worker pool (all in Postgres)

**Goal:** a reliable job queue with concurrent workers, retries and crash recovery — every moving part visible in SQL.

Concepts: transactions and isolation, row locks, `FOR UPDATE SKIP LOCKED`, lost updates, leases/visibility timeouts, state machines, at-least-once processing, exponential backoff + jitter, thundering herd, goroutine lifecycles and cancellation.

- [x] `[pair]` `review_jobs` columns: state, attempts, `run_after`, `locked_until`, `locked_by`
- [x] `[you]` State machine: `QUEUED → RUNNING → SUCCEEDED | FAILED → (retry) QUEUED | DEAD`, plus `SUPERSEDED`. Enforce in Go (transition table) **and** in SQL (`UPDATE ... WHERE state = $expected`)
- [x] `[you]` Claim jobs: `SELECT ... FOR UPDATE SKIP LOCKED LIMIT n` + lease
- [x] `[you]` Worker pool: N goroutines, `context` cancellation, graceful shutdown with `sync.WaitGroup`
- [x] `[you]` `Backoff(attempt) time.Duration`: exponential with full jitter; max attempts → DEAD
- [x] `[you]` Reaper: re-queue jobs whose lease expired (worker died)
- [x] `[pair]` Supersede: a new commit on a PR cancels the in-flight review for the old head SHA
- [x] `[pair]` Fake job handler with a configurable failure rate
- [x] ADR-0005: Job state machine & retry policy
- [ ] Failure review: worker dies mid-job? Job runs twice? Two workers claim the same job? All retries fire at the same moment?

**Deliverable:** webhook → job → fake handler; flaky handler shows growing retry delays then DEAD; `kill -9` the worker, restart, job recovers.
**LLD tie-in:** State pattern (as a transition table), Strategy (`Backoff` as a function type / interface).

---

### Week 3 — Migrate the queue to RabbitMQ

**Goal:** move job *delivery* from Postgres polling to RabbitMQ, keeping Postgres as the source of truth for job *state*. Understand exactly which guarantees moved from your code into the broker — and what new problems a second system creates.

Concepts: queue vs log (RabbitMQ vs Kafka), exchanges/queues/bindings, acks/nacks and redelivery, prefetch, durable queues + persistent messages + publisher confirms, dead-letter exchanges, delayed retry via TTL queues, the dual-write problem, outbox pattern, two sources of truth.

- [x] `[setup]` RabbitMQ (with management UI) in Docker Compose
- [ ] `[pair]` Demonstrate the dual-write bug: commit to Postgres, then crash before publishing → job lost forever
- [x] `[you]` Outbox: webhook transaction writes event + job + `outbox` row; a relay publishes with publisher confirms, then marks the row sent
- [x] `[pair]` Consumer with manual acks, prefetch 1, `amqp091-go` client (dependency justified: AMQP protocol client)
- [x] `[you]` Retries: retry queue with per-message TTL dead-lettering back to the main queue; after max attempts → dead-letter queue; job state updated in Postgres
- [x] `[you]` Idempotent consumer: on every delivery, check job state in Postgres before working (redelivered message for a SUCCEEDED/SUPERSEDED job → ack and skip)
- [x] `[pair]` Poison message: malformed payload goes to the DLQ instead of looping
- [x] ADR-0006: Postgres queue vs RabbitMQ — an honest comparison using what you measured in Weeks 2–3
- [x] ADR-0007: Outbox pattern & end-to-end delivery guarantees
- [x] Failure review: RabbitMQ down while webhooks arrive? Relay publishes then crashes before marking sent? Postgres says SUCCEEDED but the message is redelivered? Worker holds a message for 2 minutes then dies?

**Deliverable:** same end-to-end flow via RabbitMQ; stop RabbitMQ, send webhooks, start it again → every job is still processed exactly once *in effect*.
**LLD tie-in:** Producer–Consumer, Observer/pub-sub; the outbox relay as a small background worker.

---

### Week 4 — GitHub API client

**Goal:** a resilient client that fetches diffs/files and posts line comments without getting rate-limited.

Concepts: pagination, GitHub rate limits, token bucket, caching and invalidation, conditional requests (ETags), circuit breakers, timeouts everywhere.

- [x] `[pair]` Client interface: `GetPullRequest`, `GetDiff`, `ListFiles` (paginated), `GetFileContent(ref)`, `CreateReview(comments)` — built on `google/go-github` (dependency justified: GitHub's API surface is huge)
- [x] `[you]` Installation token cache: in memory, refresh before expiry, only one refresh at a time (`sync.Mutex` / `singleflight`)
- [x] `[you]` Rate limiter per installation (`x/time/rate`) + honoring `X-RateLimit-Remaining` / `Retry-After`
- [x] `[pair]` Map diff hunks → valid comment lines (the fiddly part of review comments)
- [x] `[you]` Simple circuit breaker (write it yourself — ~60 lines; teaches more than a library)
- [x] `[pair]` Tests against a fake GitHub (`httptest.Server`)
- [x] ADR-0008: Rate limiting & caching strategy (file contents keyed by blob SHA → never stale)
- [x] Failure review: token expires mid-review? GitHub 502s for 5 minutes? Comment on a line that no longer exists?

**Deliverable:** job handler posts a real (hard-coded) review comment on a specific line of your test PR.
**LLD tie-in:** Adapter, Proxy/Decorator (cached and rate-limited client wrapping the real one).

---

### Week 5 — The LLM agent loop

**Goal:** an agent that investigates a PR using tools and returns validated, structured comments — with hard limits.

Concepts: tool calling, agent loops, non-determinism, context windows and token budgets, structured output + validation, why agent loops need hard stops.

- [x] ADR-0009: LLM provider & model (quality vs latency; tool-calling support; official Go SDK available?). **Must be free to use** (free API tier or run locally); open source not required
- [ ] `[pair]` One raw API call with one tool, by hand, to see the request/response shape
- [ ] `[pair]` `Tool` interface + registry; tools: `get_diff`, `read_file`, `search_code`, `list_files`
- [x] `[you]` Agent loop: max steps, token budget, timeout via `context.WithTimeout`, cancellation on supersede
- [x] `[you]` Output validation: JSON schema for comments; on invalid output, re-prompt with the error (bounded retries)
- [x] `[you]` Context management: chunk big diffs, rank files by relevance, summarize when over budget
- [ ] `[pair]` Persist each run: steps, tokens, cost, final comments
- [x] Failure review: model loops calling `read_file` forever? Comments on a line not in the diff? Hallucinated file? 3,000-file PR?

**Deliverable:** open a PR with a planted bug → bot posts a real AI review.
**LLD tie-in:** Command (tools), Registry, Template Method (loop skeleton).

---

### Week 6 — Sandboxed execution

**Goal:** run linters/tests on untrusted PR code without letting it hurt the host.

Concepts: containers vs VMs, namespaces & cgroups, network isolation, resource limits, timeouts and orphaned containers, untrusted code, prompt injection via PR contents.

- [x] `[pair]` Docker deep dive by hand: `--network none`, `--memory`, `--cpus`, `--pids-limit`, `--read-only`, `--user`
- [x] `[you]` `SandboxRunner`: checkout at SHA → `docker run` via `os/exec` with limits → capture capped output → always clean up
- [ ] `[pair]` Expose as `run_lint` / `run_tests` tools
- [x] `[pair]` Prompt-injection test: PR containing "ignore previous instructions…" — design defenses
- [x] ADR-0010: Sandbox isolation (Docker flags vs gVisor vs Firecracker — know the trade-offs)
- [x] Failure review: fork bomb? Infinite loop? Test tries to reach the internet? 10 GB of output? Worker crashes leaving containers behind?

**Deliverable:** bot runs the repo's linter and cites a real lint failure in its review.
**LLD tie-in:** Facade; resource cleanup with `defer`.

---

### Week 7 — Reliability, cost, observability

**Goal:** know what the system is doing and degrade gracefully.

Concepts: SLIs/SLOs, p50/p95/p99, RED metrics, structured logs with correlation IDs, graceful degradation, cost as a metric.

- [ ] `[setup]` Prometheus + Grafana in Compose; `/metrics` endpoint
- [ ] `[you]` Correlation ID: delivery ID → job ID → every log line (`slog` + `context`)
- [ ] `[you]` Metrics: review latency histogram, cost per PR, failures by stage, queue depth & age of oldest job
- [ ] `[you]` LLM fallback: circuit breaker → cheaper model or "review delayed" status on the PR
- [ ] `[you]` Cache review results for unchanged files (blob SHA + prompt version)
- [ ] `[pair]` Grafana dashboard + 2 alerts
- [ ] ADR-0011: SLOs for the bot

**Deliverable:** dashboard with real p95 latency and cost per PR; screenshot for the README.
**LLD tie-in:** Decorator (instrumented handler), Null Object / fallback.

---

### Week 8 — Evals + load + chaos testing

**Goal:** prove the bot is useful and the system holds under stress.

Concepts: testing non-deterministic systems, precision of comments, regression evals, load testing, bottlenecks, backpressure, chaos engineering.

- [ ] `[you]` Eval set: ~15–20 PRs with known issues + expected findings
- [ ] `[you]` Eval runner + scoring (precision; optionally LLM-as-judge with spot checks)
- [ ] `[pair]` k6 burst test: e.g. 500 webhooks in 10s
- [ ] `[you]` Find the bottleneck, fix one, re-measure, write it up
- [ ] `[pair]` Chaos: kill worker mid-review, restart Postgres — show recovery

**Deliverable:** `docs/EVALS.md` and `docs/LOAD_TEST.md` with real before/after numbers.

---

### Week 9 — Deploy + showcase

- [ ] `[pair]` Multi-stage Dockerfile (tiny Go image); deploy to a small VM; secrets; HTTPS for the webhook
- [ ] `[setup]` Install the app on your repos and friends' repos
- [ ] `[you]` README: architecture diagram, ADR index, real metrics (PRs reviewed, p95, cost/PR), demo GIF
- [ ] `[you]` Interview story: 2-minute and 10-minute versions

**Deliverable:** live app + README you'd put on your resume.

---

### Stretch week (optional) — Scaling out

Only if time allows. Mostly design, some code:
- [ ] Design doc: "We now have 1,000 orgs." What breaks first? (Shared rate limits across worker hosts, queue throughput.)
- [ ] Add Redis for shared token cache + rate limits across 2 worker processes
- [ ] On paper: when would RabbitMQ stop being enough and Kafka become right? (multiple consumers of the same events, replay, partitioning by PR)
- [ ] ADR: when would you actually do this migration?

### Buffer

If a week overruns, cut in this order: Week 6 sandbox (keep lint only), Week 7 LLM fallback, Week 8 chaos. Week 3 (RabbitMQ) can also be skipped — the Postgres queue from Week 2 is a complete, working system on its own. Never cut ADRs, tests or failure reviews — those are the point.

---

## 8. Current status & next steps

**Status (2026-12-06):** webhook receiver, job queue + worker, RabbitMQ delivery, the GitHub client, the AI review and sandboxed checks built and tested; Revio posts real AI reviews with gofmt/vet/test results on PRs.

Done:
- [x] Project brief and working agreement
- [x] Stack chosen: Go + Postgres + RabbitMQ (ADR-0001)
- [x] `docs/PLAN.md` (this file), `docs/DESIGN.md` draft, ADR template

Week 0 — done (2026-12-05), except ADRs:
- [x] Go module, layout (`cmd/revio`, `internal/{config,server,store}`), `/healthz`, env config, graceful shutdown
- [x] `compose.yaml` Postgres 17 on host port **5433** (5432 is taken by another local Postgres) + `revio_test` DB
- [x] goose migration, `GET /ping` via pgx pool, `revio migrate` mode
- [x] Tests: config, handlers (`httptest` + fake store), store (real test DB; skips without `TEST_DATABASE_URL`)
- [x] Deps pinned for Go 1.25: goose v3.27.0 (newer needs Go 1.26), pgx v5.13.0
- [x] Pushed to GitHub (`main`)
- [ ] ADR-0002 data access (implemented as plain pgx — needs writing up)
- [ ] ADR-0003 deployment shape (implemented as one binary with modes — needs writing up)

Week 1 — in progress (core logic written by Claude at the user's request):
- [x] `VerifySignature` (HMAC-SHA256 over raw body, constant-time compare)
- [x] Payload parsing: `pull_request` opened/reopened/synchronize → review request
- [x] `POST /webhooks/github`: verify → save event + job in one transaction → 202 / 200 duplicate / 400 / 401 / 413 / 500
- [x] Migration `00002`: `webhook_events` (unique `delivery_id`), `review_jobs` (unique repo + PR + head SHA)
- [x] Tests incl. concurrent duplicate deliveries; local end-to-end check with signed curl requests
- [x] ADR-0004: full payload as JSONB; DESIGN.md §6 for the two tables
- [x] Register the GitHub App + smee.io forwarding (installed on `Voltac209/Revio`)
- [x] Real PR → `opened` creates a QUEUED job with the PR's head SHA; same delivery again → `200 duplicate`, still one of each; new commit (`synchronize`) → second job (2026-12-05)
- [ ] GitHub App auth flow (App JWT → installation token) — moved to the GitHub client step
- [ ] Failure review written up

Week 2 — done (2026-12-06), core logic written by Claude at the user's request:
- [x] Migration `00003`: attempts, `run_after`, `locked_by`, `locked_until`, `last_error`, timestamps; all states; partial indexes
- [x] States `QUEUED → RUNNING → SUCCEEDED | QUEUED (retry) | DEAD`, plus `SUPERSEDED`; enforced with guarded SQL updates (no separate `FAILED`, no Go table — see ADR-0005)
- [x] Claim with `FOR UPDATE SKIP LOCKED` + lease; lease renewal every lease/3
- [x] Worker pool (`revio worker`): N goroutines, finishes running jobs on shutdown, panics become failures
- [x] `ExpBackoff`: exponential with full jitter (5s base, 10m cap); max attempts → DEAD
- [x] Reaper: re-queue (or DEAD) jobs whose claim ran out
- [x] Supersede: new commit marks older open jobs `SUPERSEDED`; running worker stops on next renewal
- [x] Fake handler with `FAKE_FAIL_RATE` / `FAKE_JOB_DURATION`
- [x] ADR-0005
- [x] Tests: concurrent claims (each job once), retry/kill/complete ownership, reaper, supersede; worker pool with fake store
- [x] End-to-end: always-failing handler → retries with growing random delays → DEAD after 3; `kill -9` mid-job → reaper recovers it, succeeds on attempt 2; new commit stops the old review within 2s

Week 3 — done (2026-12-06), core logic written by Claude at the user's request:
- [x] RabbitMQ 4 (with dashboard) in Docker Compose; `amqp091-go` v1.17.0 (the official Go AMQP client; needs Go 1.20+)
- [x] Outbox table (migration `00004`), written in the same transaction as new jobs, retries and reaper rescues; relay with publisher confirms and `SKIP LOCKED`
- [x] Consumer: manual acks after the result is saved, prefetch = number of workers, claim by job ID, skip jobs that aren't QUEUED
- [x] Retries via outbox `publish_after` instead of a TTL retry queue (ADR-0006 explains why)
- [x] Dead-letter queue for unreadable messages
- [x] Reconnects to RabbitMQ with growing waits; startup backfill for QUEUED jobs without a message
- [x] `QUEUE=postgres` keeps the polling mode as a fallback
- [x] ADR-0006 and ADR-0007 (with the failure review)
- [x] Tests: outbox writes, relay locking, claim by ID, backfill; real RabbitMQ publish/consume and dead-lettering; message handling with a fake acknowledger
- [x] End-to-end: RabbitMQ stopped while 3 webhooks arrive → all accepted, all run after restart; duplicate skipped; unreadable → dead-letter queue; `kill -9` → recovered on attempt 2; always failing → DEAD after 3
- [ ] Dual-write bug demo (skipped: no study activities)

Week 4 — built (2026-12-06), core logic written by Claude at the user's request:
- [x] `internal/githubapp` on go-github v90 (newest for Go 1.25): get PR, list files (paged), list reviews, create review
- [x] App sign-in: own RS256 JWT + installation token cache (renew 5 min early, one fetch at a time, drop on 401)
- [x] Per-installation rate limiter (`x/time/rate` v0.15.0, 1/s, burst 20); GitHub limit errors retry via the job queue
- [x] Own circuit breaker (5 failures → 30s pause → one test request)
- [x] `internal/diff`: patch → commentable lines
- [x] `internal/review`: test review with one comment on an added line; skips closed/outdated PRs; hidden marker prevents duplicate reviews; 404/422 → DEAD at once (`worker.Permanent`)
- [x] `REVIEWER=fake|github`, `GITHUB_APP_ID`, `GITHUB_PRIVATE_KEY_PATH`, `GITHUB_API_URL`
- [x] Tests against a fake GitHub (`httptest`), incl. paging, token reuse/renewal, 401, breaker
- [x] ADR-0008 (with the failure review)
- [x] File contents + cache by commit SHA (built with the AI review)
- [x] Real test PR #3: review + line comment posted by `revio-dev-voltac[bot]` on the right commit; rerunning the job posted nothing (2026-12-06)

Week 5 — built (2026-12-06), core logic written by Claude at the user's request:
- [x] ADR-0009: Groq free tier (`openai/gpt-oss-120b`) through the OpenAI-style chat API; any compatible provider by settings
- [x] `internal/llm`: chat client (standard library), waits on short `Retry-After`, bad key/model → permanent error
- [x] Tools: `read_file` (cached by commit) and `submit_review` (structured output); system prompt marks PR content as untrusted
- [x] Loop limits: 4 calls, 24K tokens, last call only offers `submit_review`; plain-text answers get one nudge; bad JSON goes back to the model
- [x] Output checks: comments must be on diff lines of changed files; de-duplicated, ranked by severity, max 10; @mentions made harmless
- [x] Big PRs: numbered diff up to ~16K characters; skipped files listed in the review
- [x] `REVIEWER=ai`, `LLM_BASE_URL`, `LLM_API_KEY`, `LLM_MODEL`
- [x] Tests with a scripted fake model and a fake provider server
- [ ] Persist each run (steps, tokens, final comments) — later, with monitoring
- [ ] `search_code` / `list_files` tools — later, if reviews need them
- [x] Real PR #4 with 4 planted bugs (off-by-one, SQL injection, ignored errors, divide by zero): all 4 found, 6 comments on the right lines, ~1.8K tokens, ~7s (2026-12-06)

Week 6 — built (2026-12-06), core logic written by Claude at the user's request:
- [x] ADR-0010: Docker with strict flags (vs gVisor, Firecracker)
- [x] Code fetched as GitHub tarball at the exact commit; safe unpack (no escapes, no symlinks, size/file caps)
- [x] Two steps: `go mod download` with network, then `gofmt`/`go vet`/`go test` with no network, read-only, non-root, memory/CPU/pids/time/output caps
- [x] Results in the model prompt (untrusted) and a "Checks" section in the review; sandbox problems never block the review
- [x] Leftover containers (labelled with expiry) and code folders swept at worker start and every 5 minutes
- [x] Real-Docker tests: vet/test failures found; no network; read-only code; process limit; endless loop timed out; output flood contained
- [x] Checks exposed as results given to the model up front rather than as `run_lint`/`run_tests` tools (fits the free tier's token budget; ADR-0010)
- [x] Real PR #5 (vet error, bad formatting, prompt-injection comment): review quoted the real `go vet` error, flagged gofmt, ignored the injection and called it out; the whole repo compiled and tested inside the sandbox; no containers or folders left behind (2026-12-06)

Later:
- [ ] DESIGN.md §2.2 and §3

## 9. Document index

| File | What it holds |
|---|---|
| `docs/PLAN.md` | This file — overview, stack, decisions summary, weekly plan, status |
| `docs/DESIGN.md` | Requirements, scale estimates, architecture & sequence diagrams, data model |
| `docs/adr/0000-template.md` | ADR template |
| `docs/adr/0001-language-and-stack.md` | Go + Postgres → RabbitMQ stack decision |
| `docs/adr/0004-raw-webhook-storage.md` | Full webhook payload stored as JSONB |
| `docs/adr/0002`–`0011` | Planned — one per week's decision (listed in each week's tasks) |
