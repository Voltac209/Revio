# Revio — Design Document

Status: **Draft** (Week 1). Sections marked _TODO_ are still open.

## 1. Problem

Developers wait hours for a first review on a PR, and reviewers spend time on issues a machine could catch. Revio is a GitHub App that reviews a pull request automatically within minutes of it being opened or updated, posting inline comments on specific lines.

## 2. Requirements

### 2.1 Functional
- When a PR is opened, reopened, or gets new commits, the bot reviews it.
- Comments are posted on specific lines of the diff, plus one summary comment.
- If a new commit arrives while a review is running, the old review is cancelled.
- Repo owners can install/uninstall the app.
- _(?)_ Config per repo (e.g. `.revio.yml` to skip paths)?

### 2.2 Non-functional — _TODO_
Target for each, with a one-line justification:
- Webhook response time: ___ (GitHub times out after 10s and does not retry)
- Time from PR opened → review posted (p95): ___
- Durability: can we ever lose a webhook we returned 2xx for? ___
- Duplicate reviews: acceptable? ___
- Cost per PR review: ___
- Availability target: ___ (single VM)

### 2.3 Out of scope (for now)
- Approving/blocking merges (bot only comments)
- Non-GitHub providers
- Multi-region / HA deployment

## 3. Scale estimates — _TODO_

Back-of-envelope, for two scenarios: **(a)** the real deployment (own + friends' repos), **(b)** a hypothetical "1,000 orgs installed".

To estimate:
1. PRs opened/updated per day → average and peak webhook QPS (traffic bunches into working hours; peak ≈ 5–10× average).
2. Typical and p99 PR size (files, lines changed).
3. Review duration (LLM calls dominate, ~30–120s) → concurrent workers needed at peak (Little's Law: `L = λ × W`).
4. Storage per review (raw webhook payload + run log + comments) × reviews/day × 1 year.
5. LLM tokens per review × price → cost/day.

Conclusion: which of these numbers actually constrains the design.

## 4. High-level architecture

```mermaid
flowchart LR
    GH[GitHub] -- "webhook (HTTPS POST)" --> API

    subgraph Revio["Revio (one Go binary: api + worker modes)"]
        API["Webhook API<br/>verify HMAC · store event + job · 2xx"]
        DB[("PostgreSQL<br/>events · jobs (queue in Wk2, state only from Wk3) · runs · comments")]
        W["Worker pool (goroutines)<br/>claim job · state machine · retries"]
        AG["LLM agent loop<br/>tools · budgets · limits"]
        SB["Sandbox runner<br/>docker run: no network, CPU/mem limits"]
        GC["GitHub API client<br/>rate limiter · token cache (in memory)"]
    end

    LLM[(LLM provider)]

    API -- "one transaction" --> DB
    W -- "Wk2: SELECT ... FOR UPDATE SKIP LOCKED" --> DB
    DB -. "Wk3: outbox relay" .-> MQ[["RabbitMQ"]]
    MQ -. "Wk3: deliver job" .-> W
    W --> AG
    AG --> LLM
    AG --> GC
    AG --> SB
    W --> GC
    GC -- "REST API: diff, files, post review" --> GH
```

### Why it's split this way

| Component | Its one job | Why it's separate |
|---|---|---|
| Webhook API | Never lose an event; answer fast | Must be quick and always up; does no slow work |
| Jobs table (queue) | Buffer between "event arrived" and "work done" | Absorbs bursts; lets workers fail and retry without GitHub knowing |
| Worker | Run a review job to a final state | Slow, failure-prone work lives here, isolated from ingest |
| Agent | Decide what to look at and what to say | Non-deterministic — needs hard limits around it |
| Sandbox | Run untrusted code | Security boundary |
| GitHub client | Talk to GitHub politely | Rate limits, auth, retries in one place |

**Why the queue starts as a Postgres table (ADR-0001):** the webhook handler writes the event *and* the job in a single transaction — either both exist or neither does. With a separate queue (Kafka, etc.) those would be two writes to two systems, and a crash between them loses or duplicates work (the "dual-write problem"). In Week 3 we move job *delivery* to RabbitMQ on purpose, meet the dual-write problem, and solve it with the outbox pattern. Postgres stays the source of truth for job *state*.

**Deployment shape (ADR-0003, decide in Week 0):** one Go binary run in `api` and `worker` modes, or two binaries.

## 5. Request lifecycle

```mermaid
sequenceDiagram
    participant GH as GitHub
    participant API as Webhook API
    participant DB as Postgres
        participant W as Worker
    participant LLM as LLM
    GH->>API: POST /webhooks/github (X-GitHub-Delivery, X-Hub-Signature-256)
    API->>API: verify HMAC over raw body
    API->>DB: BEGIN; INSERT event (unique delivery_id); INSERT job; COMMIT
    API-->>GH: 202 Accepted (< 1s)
    Note over API,GH: Everything below is async — GitHub has already moved on
    W->>DB: claim job (SKIP LOCKED): QUEUED → RUNNING + lease
    W->>GH: fetch diff + files (installation token)
    loop agent steps (bounded)
        W->>LLM: messages + tools
        LLM-->>W: tool call / final answer
    end
    W->>GH: POST review with line comments
    W->>DB: RUNNING → SUCCEEDED
```

## 6. Data model

### Built
Migration `00002_webhook_events_and_review_jobs.sql`.

**`webhook_events`**: every genuine webhook, saved once (append-only).

| Column | Type | Notes |
|---|---|---|
| `id` | bigint identity | primary key |
| `delivery_id` | text | **unique**: GitHub's `X-GitHub-Delivery`; makes saving a redelivery a no-op |
| `event_type` | text | `X-GitHub-Event`, e.g. `pull_request` |
| `action` | text | e.g. `opened`; `''` if none |
| `payload` | jsonb | full body (ADR-0004) |
| `received_at` | timestamptz | |

**`review_jobs`**: one review to do, for one commit of one PR.

| Column | Type | Notes |
|---|---|---|
| `id` | bigint identity | primary key |
| `event_id` | bigint | the event that created it |
| `installation_id`, `repo_id`, `repo_full_name`, `pr_number`, `head_sha` | | what to review |
| `state` | text | `QUEUED`, `RUNNING`, `SUCCEEDED`, `DEAD` or `SUPERSEDED` (ADR-0005) |
| `attempts` | int | how many times a worker has claimed it |
| `run_after` | timestamptz | not started before this; pushed back after a failure |
| `locked_by`, `locked_until` | text, timestamptz | which worker holds it, and until when |
| `last_error` | text | why the last attempt failed |
| `created_at`, `updated_at`, `finished_at` | timestamptz | |

Unique on **(`repo_id`, `pr_number`, `head_sha`)**: the same commit never gets two jobs, even from different deliveries (e.g. `opened` then `reopened`).

The event and its job are inserted in **one transaction**, both with `ON CONFLICT DO NOTHING`. Either both exist or neither does. In the same transaction, unfinished jobs for older commits of the same PR become `SUPERSEDED`.

Migration `00003_job_queue.sql` adds the worker columns and three partial indexes: ready jobs (`run_after, id` where `QUEUED`), running jobs by `locked_until` (for the reaper), and open jobs by (`repo_id`, `pr_number`) (for superseding).

**`outbox`** (migration `00004`): one row per message to send to RabbitMQ: `job_id`, `publish_after` (later for retries), `sent_at` (empty until RabbitMQ confirms). Written in the same transaction as the job change it announces (ADR-0007).

**Job delivery (ADR-0006):** with `QUEUE=rabbitmq` (default), the worker's relay sends outbox rows to the durable `revio.review_jobs` queue, and workers receive job IDs from it, claim the job by ID, and ack after saving the result. Unreadable messages go to `revio.review_jobs.dead`. With `QUEUE=postgres`, workers poll `review_jobs` instead and no outbox rows are written.

**GitHub client** (`internal/githubapp`, ADR-0008): signs in as the app (JWT → installation token, cached and renewed early), and sends every request through a shared circuit breaker, a per-installation rate limiter and the auth layer. `internal/diff` reads each file's patch to find lines GitHub accepts comments on. `internal/review` (with `REVIEWER=github`) checks the PR is open and still at the job's commit, skips it if Revio's hidden marker for that commit is already in a review, then posts a review.

**AI review** (`REVIEWER=ai`, `internal/review/ai.go`, `internal/llm`, ADR-0009): the reviewer sends the PR's diff (with new-file line numbers, inside an untrusted `<pull_request>` block) to a model over the OpenAI-style chat API, Groq's free tier by default. The model may call `read_file` (file at the PR's head commit, cached by commit) and must finish with `submit_review` (summary + comments as JSON). Hard limits: 4 calls, 24K tokens, ~16K characters of diff. Comments are checked against the diff, de-duplicated, ranked by severity and capped at 10 before posting.

**Sandbox checks** (`SANDBOX=docker`, `internal/sandbox`, ADR-0010): before the AI review, the worker downloads the PR's code at its head commit (GitHub tarball), unpacks it safely, downloads Go modules with network, then runs `gofmt -l`, `go vet` and `go test` in a container with no network, read-only files, a non-root user and memory/CPU/process/time/output limits. Results go into the model's prompt (marked untrusted) and a "Checks" section of the review. Sandbox problems never block the review.

**Worker** (`revio worker`, `internal/worker`): N goroutines each claim one job with `FOR UPDATE SKIP LOCKED`, run it while renewing the claim every lease/3, then mark it `SUCCEEDED`, re-queue it with a random exponential delay, or mark it `DEAD`. A reaper re-queues jobs whose claim ran out. On shutdown, workers stop claiming and let running jobs finish. The review itself is a stand-in (`FakeHandler`) until the real one exists.

### Still to design
- `installations`: a GitHub App install on an account
- `repositories`
- `pull_requests`: identified by (repo, number); has a moving `head_sha`
- `review_runs`: one per *attempt* of a job (keeps retry history separate from current job state)
- `review_comments`: what we posted, with GitHub's comment ID

For each table: natural unique key, most frequent query (→ index), mutable vs append-only.

## 7. Key risks & open questions

- GitHub does not automatically retry failed webhook deliveries. If we're down, the event is lost unless we reconcile. Do we need a periodic "sync open PRs" job?
- Large PRs exceeding the LLM context window → Week 5.
- Prompt injection from PR contents → Week 6.
- Cost runaway from an agent loop → hard budgets, Week 5.

## 8. Decision log

See `docs/adr/`.
