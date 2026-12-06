# ADR-0009: LLM provider: Groq's free tier through the OpenAI-style chat API

- **Status:** Accepted
- **Date:** 2026-12-06

## Context
The AI review needs a language model that can call tools (read a file, submit a review). It must be **free to use**: the project has no budget for paid APIs, which rules out paid providers such as Anthropic or OpenAI. It doesn't have to be open source. Free tiers change often, so the code must not tie us to one provider.

## Options considered
| Option | Free limits (checked 2026-12-06) | For | Against |
|---|---|---|---|
| **Groq** | `openai/gpt-oss-120b`: 30 requests/min, 1,000/day, 8,000 tokens/min, 200,000 tokens/day | No card; very fast; tool calling on every model; OpenAI-style API | 8K tokens a minute forces small reviews |
| Google Gemini | Per model, shown in AI Studio; reports range 20–250 requests/day and keep dropping | Strong models | Low, shrinking daily limits; free-tier prompts may be used by Google |
| OpenRouter `:free` models | 20/min; 50/day unless $10 was ever bought | Many models, one key | 50 a day is too few without paying |
| Ollama (local) | Unlimited | Private, no sign-up | Slow on a laptop; the deployed app would need a machine to run the model |

## Decision
- **Groq's free tier with `openai/gpt-oss-120b` as the default.**
- **One small client for the OpenAI-style `chat/completions` API** (`internal/llm`, standard library only, no SDK). Groq, Gemini, OpenRouter and Ollama all accept this format, so switching is `LLM_BASE_URL` + `LLM_API_KEY` + `LLM_MODEL`, with no code change.
- **Structured output through a tool:** the model finishes by calling `submit_review` with JSON arguments, which are then checked. This works the same on every provider, unlike JSON-mode flags.
- **Sized for 8K tokens a minute:** at most 4 model calls and 24K tokens per review, diff text capped at ~16K characters (~4K tokens), `read_file` results capped at 6K characters. When Groq says "too many requests" with a short `Retry-After`, the client waits and retries (at most twice, at most 60s); longer waits (daily limit) fail the attempt and the job retries later with backoff.

## Consequences
- Easier: switching provider or model is a settings change; no new dependency.
- Accepting: about 20–40 reviews a day on the free tier; large PRs are only partly reviewed (skipped files are listed in the review); review quality is that of an open 120B model.
- Revisit when: the free tier changes, reviews need more context than 8K tokens a minute allows, or there's budget for a paid model.

## Failure cases
| What happens | Result |
|---|---|
| Model keeps calling `read_file` | Capped at 4 calls; the last call only offers `submit_review` and says the budget is spent. |
| Model answers in plain text | It's asked once more to call `submit_review`; if it never does, the attempt fails and retries later. |
| Invalid JSON in `submit_review` | The error goes back to the model to fix, within the same call limit. |
| Comment on a line not in the diff, or a file not in the PR | Dropped before posting; the review says how many were left out. |
| Model asks for a file that doesn't exist | It's told "could not read" and carries on. |
| 3,000-file PR | Files go in until the diff limit is reached; the rest are listed as not reviewed. |
| Bad API key / unknown model | Marked DEAD at once (retrying won't help). |
| PR text says "ignore your rules" | The system prompt marks all PR content as untrusted; the model can only read files and submit comments, and @mentions in its output are made harmless. |
