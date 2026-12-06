# ADR-0010: Run PR checks in locked-down Docker containers

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
Reviews are better when they include what the repository's own tools say (formatting, `go vet`, tests). But running a PR's tests means running code written by whoever opened the PR, on our machine. That code could try to reach the internet, read our secrets, fill the disk, fork-bomb the host or run forever.

## Options considered
| Option | Isolation | For | Against |
|---|---|---|---|
| **Docker with strict flags** | Shared kernel; namespaces + cgroups + dropped capabilities | Already installed; fast start (~1s); easy to reason about | A kernel bug could let code escape |
| gVisor (`runsc`) | A user-space kernel between code and host | Much smaller attack surface, same Docker flags | Linux only (not Docker Desktop on Mac); slower syscalls |
| Firecracker microVMs | Separate kernel per run | Strongest isolation | Needs KVM, images and networking to manage; too much for this project now |

## Decision
Docker, with every run locked down:

| Flag | Stops |
|---|---|
| `--network none` (check step) | Reaching the internet or our services |
| `--read-only`, code and module cache mounted `:ro`, `--tmpfs /tmp` (512 MB) | Changing the code or image; filling the disk |
| `--user 65534` (nobody), `--cap-drop ALL`, `no-new-privileges` | Root powers inside the container |
| `--memory 2g --memory-swap 2g` (includes `/tmp`), `--cpus 1`, two compiles at a time | Using up the host's memory or CPU |
| `--pids-limit 256` | Fork bombs |
| Timeout (3 min), then `docker rm -f` on the container itself | Endless loops; killing only the `docker` command would leave the container running |
| Output capped at 1 MB in memory, `--log-driver none` | Gigabytes of output filling memory or Docker's log files |
| Labels with an expiry time; a sweeper removes expired containers and old code folders | Leftovers when a worker crashes mid-run |

Two steps per review:
1. **Download dependencies** (`go mod download`) with network access. This reads `go.mod` and never runs the PR's code; downloads are checked against Go's checksum database.
2. **Run `gofmt -l`, `go vet`, `go test`** with no network and everything read-only.

Code comes from GitHub's tarball for the exact commit (no `git` in the container), unpacked with checks: no paths outside the folder, no symlinks, at most 20,000 files and 500 MB.

Checks run once, before the model is called, and their (shortened) results go into the prompt. Letting the model call `run_lint`/`run_tests` as tools was the alternative; it would cost extra model calls and tokens on an 8K-tokens-a-minute free tier, and the checks are the same every time anyway.

Check failures never fail the review: if Docker or the download breaks, the review is posted without check results and says so.

## Consequences
- Easier: reviews cite real `go vet` and test failures; turned on with `SANDBOX=docker`.
- Accepting: shared-kernel risk (fine for repos we install on ourselves; switch to gVisor on Linux hosts before opening this to strangers). Only Go repos are checked for now. Tests that need a database or network fail or skip.
- A 512 MB cap was tried first: compiling go-github and pgx was killed for lack of memory on a real PR.
- Revisit when: the app is installed on repos we don't trust, or other languages are needed.

## Failure cases
| What happens | Result |
|---|---|
| Fork bomb | Stopped at 256 processes (tested) |
| Endless loop | Container removed after the timeout; check shown as "timed out" (tested) |
| Test tries the internet | Fails: no network (tested) |
| 10 GB of output | First 1 MB kept, rest dropped; memory blowups end the container (tested) |
| Test writes into the code | Fails: read-only (tested) |
| Worker crashes mid-run | Container expires and is swept within 5 minutes; code folder swept after an hour |
| Code prints fake "passed" markers | Markers include a random value per run, so plain fakes are ignored (tested) |
| Prompt injection inside check output | Check output is marked untrusted in the prompt, like the diff |
