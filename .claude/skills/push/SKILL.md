---
name: push
description: Commit and push Revio's project files to GitHub. Use whenever the user asks to commit, push, or "put it on GitHub". Commits only project-relevant files (no learning material, secrets, or local clutter), checks the code first, and writes a short, clear commit message.
---

# Commit and push Revio to GitHub

Remote: `origin` → https://github.com/Voltac209/Revio

## 1. Decide what goes in

Run `git status --short` and look at every changed or new file.

**Include:** files that are part of the project:
- Go code and tests (`cmd/`, `internal/`), migrations
- `go.mod`, `go.sum`
- `compose.yaml`, `deploy/`, `Makefile`, `.env.example`, `.gitignore`
- Project docs (`docs/`, `README.md`) and Claude skills (`.claude/skills/`)

**Leave out**, and tell the user what was left out:
- Learning material: Go exercises, tutorials, drills, quizzes, practice folders such as `learn/`
- Secrets: `.env`, `*.pem`, keys, tokens. Stop and warn if one would be committed.
- `CLAUDE.md`: the user wants it kept local only. It's git-ignored; never stage it, even with `git add -f`.
- Local clutter: `bin/`, `.DS_Store`, editor folders, `.claude/settings.local.json`, scratch or temp files

Stage files by name (`git add <paths>`), never with `git add -A` or `git add .`. Then show the staged list with `git diff --cached --stat`.

## 2. Check before committing

Run these from the repo root. Don't commit if any fails; report the error instead.

```
GOTOOLCHAIN=local gofmt -l .          # must print nothing
GOTOOLCHAIN=local go vet ./...
GOTOOLCHAIN=local go test -race ./...
```

Load `.env` first (`set -a; . ./.env; set +a`) so the database tests run. If Postgres isn't up, run `make up`. If the database tests skip anyway, say so.

Also search the staged diff for anything that looks like a secret (`git diff --cached | grep -iE 'secret|token|password|BEGIN .*PRIVATE KEY'`). The local dev login `revio/revio` is fine.

## 3. Commit message

Keep it short and clear:
- First line up to ~60 characters, in plain words, saying what changed. Start with a verb ("Add …", "Fix …").
- Never mention weeks or plan phases (no "Week 1:", "Week 0" and so on). Describe the change itself.
- Optionally a blank line, then 2–5 short bullets for the main pieces.
- End with the attribution line the session asks for (e.g. `Co-Authored-By: …`).

```
Add GitHub webhook receiver

- Check webhook signatures
- Save each delivery once, using GitHub's delivery ID
- Create a review job in the same transaction
```

Pass the message with a heredoc so the formatting survives.

## 4. Push

- Commit and push straight to `main`. Don't create a separate branch; the user has asked for this.
- Push with `git push origin main`.
- If the push is refused (no access, account mismatch), stop and tell the user. Suggest `! gh auth login` as the account that owns `Voltac209/Revio`. Don't change remotes or credentials yourself.
- Don't force-push unless the user asks.

## 5. Report back

Tell the user: the commit message, which files went in, which were left out and why, the check results, and whether the push worked.

## 6. After a successful push: explain the design

Once the push succeeds, explain what was just pushed. Cover only the changes in the pushed commit(s) (`git show --stat`, `git diff <old>..<new>`), not the whole project.

For each component or feature, in plain words with little jargon:

1. **What I designed.** The piece and where it sits in the program flow (`GitHub webhook → API → Postgres → queue → worker → GitHub client / LLM agent / sandbox → review posted`).
2. **What it does.** Its job in one or two sentences: what goes in and what comes out.
3. **Why I built it this way.** The main choices, each with a one-line reason, and the alternative I didn't pick when there was a real one.

Use one short table or a few bullets per component. Skip anything trivial (formatting, docs typos). Don't mention plan weeks. If nothing was pushed or the push failed, skip this section.
