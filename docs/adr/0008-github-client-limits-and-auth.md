# ADR-0008: GitHub client: sign-in, rate limiting and failure handling

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
Workers now call GitHub's API to read pull requests and post reviews. Calls must be signed in as the app's installation, stay within GitHub's rate limits (5,000 requests an hour per installation, plus "secondary" limits on bursts), and behave sensibly when GitHub is slow or down.

## Options considered
### API library
- **A — `google/go-github` (v90, the newest that builds on Go 1.25):** covers the whole API, handles pages and GitHub's rate-limit errors.
- **B — Hand-written HTTP calls:** no dependency, but every endpoint, page and error shape is ours to get right.

### Signing in
- **A — `ghinstallation` library:** does the app token and installation token dance.
- **B — Our own:** sign a short JWT with the app key (standard library `crypto/rsa`), swap it for an installation token, cache it.

### Rate limiting
- **A — Token bucket per installation (`golang.org/x/time/rate`)** and let go-github report GitHub's own limit errors.
- **B — Only react to GitHub's limit errors:** simpler, but we'd find the limit by hitting it.

### Failing GitHub
- **A — A small circuit breaker of our own** (~60 lines): after 5 failures in a row, stop calling for 30s, then let one test request through.
- **B — A library (e.g. sony/gobreaker).**

## Decision
- **go-github (A)** for the API.
- **Own sign-in (B):** the JWT is ~20 lines, and the token cache needs our own rules anyway: renew 5 minutes before expiry so a review never starts with a dying token, one fetch at a time per installation, and drop the token if GitHub answers 401.
- **Per-installation token bucket (A):** 1 request a second with bursts of 20 (3,600 an hour, under the 5,000 limit). GitHub's own limit errors still come back as errors and the job retries later with backoff.
- **Own circuit breaker (A).** One breaker is shared by all installations, since a GitHub outage affects everyone. Only network errors and 5xx count as failures; 404 and 422 are normal answers.
- **Layering:** each request passes breaker → rate limiter → auth → network, as `http.RoundTripper` wrappers. go-github doesn't know any of it exists.
- **Errors that retrying can't fix** (404 PR gone or app uninstalled, 422 invalid request) mark the job DEAD at once instead of using up 5 retries.
- **No duplicate reviews:** every review contains a hidden marker with the commit SHA; before posting, the reviewer checks for it.

## Consequences
- Easier: one place to tune limits; GitHub outages cost one failed request per 30s instead of a flood; retried jobs never post twice.
- Accepting: the token cache and limiters are in memory per worker process; several processes each get their own budget (fine at this scale). File contents aren't cached yet; that comes with the AI review, keyed by commit SHA so it never goes stale.
- Revisit when: running many worker processes (share limits, e.g. in Redis), or GitHub's limit errors show up in logs.

## Failure cases
| What happens | Result |
|---|---|
| Token expires mid-review | Can't happen in practice: tokens are renewed 5 minutes early. If GitHub still answers 401, the token is dropped, the job fails and retries with a fresh one. |
| GitHub returns 502s for 5 minutes | After 5 failures the breaker stops calls for 30s at a time; jobs fail fast and retry with growing delays, then succeed once GitHub is back (or go DEAD after 5 tries). |
| Comment on a line that's no longer in the diff | Lines are checked against the diff before posting. If GitHub still rejects it (422), the job is marked DEAD rather than retried. |
| PR gets a new commit while reviewing | The reviewer checks the PR's latest commit first and skips old ones; the newer commit's job also supersedes the old one. |
