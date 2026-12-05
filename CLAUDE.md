# Revio — instructions for Claude

Revio is an AI code-review GitHub App written in Go. It's a learning-first project: the user must be able to defend every component in an interview.
- What we're building and when: `docs/PLAN.md`
- Architecture: `docs/DESIGN.md`
- Decisions: `docs/adr/`

## Rule: explain the design before implementing

Before writing or changing any code for a component, feature or task, post a short **design brief** and wait for the user's go-ahead. This applies to `[pair]` and `[setup]` tasks too. Typo fixes, formatting and renames are exempt.

The brief covers, in this order:

1. **What we're building.** One or two sentences, and which week/task in `docs/PLAN.md` it belongs to.
2. **Where it fits in the program flow.** Place it on the end-to-end path:
   `GitHub webhook → Webhook API → Postgres (event + job) → queue → Worker → GitHub client / LLM agent / sandbox → review posted → job state updated`.
   Say what calls it, what it calls, and what data goes in and comes out. Use a small ASCII diagram when there's more than one hop.
3. **High-level design.** The main pieces (packages, types, interfaces, tables, endpoints) and how they connect. Name the files to be created or changed.
4. **Key decisions and trade-offs.** Give 2–3 options where there's a real choice, and a recommendation. Note when an ADR is needed.
5. **Failure thinking.** What happens if this fails, runs twice, or is slow?
6. **Out of scope.** What this step deliberately leaves for later.

Keep the brief short: about a screen, with tables and bullets rather than paragraphs. Don't start the implementation in the same message unless the user has already said to go ahead.

## Rule: short, plain-language code comments

Every piece of code you write or change gets comments that say **what it does** in simple words. Someone new to the code should understand them without looking anything up.

- **Keep them short.** One line is best, three at most. Put one above each function, type and package. Inside a function, comment only on steps whose purpose isn't obvious.
- **Use plain words, not jargon.** Write "wait for running requests to finish before stopping", not "graceful drain of in-flight connections". If a technical term is unavoidable, explain it in a few words.
- **Explain what it does and why, not how Go works.** Don't narrate the syntax or restate the line below.
- **Leave design reasoning out of comments.** Trade-offs and alternatives belong in the design brief or an ADR.

```go
// Good: says what it does, in plain words.
// LoadConfig reads the app's settings from environment variables.

// Too much: jargon, and explains things the code already shows.
// LoadConfig implements dependency-injected env resolution via a lookup
// closure, enabling hermetic tests through inversion of control.
```

## Other working rules (from docs/PLAN.md §3)

- **`[you]` tasks** (core logic) are written by the user. Provide the interface, tests and hints, then review strictly. Don't write the implementation unless asked.
- **Small steps.** Each step ends in something runnable and tested.
- **Every new dependency** gets a one-line justification and must build on the pinned Go version (1.25, see `go.mod`).
- **Record significant decisions** as ADRs in `docs/adr/` (template: `0000-template.md`).
- **Update `docs/PLAN.md` §8** (current status) when a task is finished.

## Commands

```
make up        # start Postgres (Docker Compose)
make migrate   # apply migrations
make run       # run the API on :8080
make test      # go test -race ./...
```
