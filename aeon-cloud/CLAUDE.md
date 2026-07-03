# aeon-cloud

Serverless personal AI assistant on Cloudflare Workers. Self-contained in this
directory — independent of the Go project at the repo root (`aeon`), which is a
separate self-hosted system-level agent. Don't mix the two.

## Architecture (read this before changing anything)

- **Fixed physical schema, dynamic logical schema.** D1 has exactly 4 tables
  (`collections`, `records`, `relations`, `messages` — see `migrations/`).
  Domain schemas (vehicles, fuel_logs, …) are ROWS in `collections`, never new
  tables or migrations. Do not add per-domain DDL.
- **Five generic tools only** (`src/tools.ts`): define_collection, save, query,
  aggregate, link. New capabilities should extend these or add one generic
  tool — never per-collection tools.
- **Registry-in-prompt**: `src/dsl.ts` compiles every collection to a one-line
  signature (`fuel_logs(vehicle→vehicles!, liters:num!, …)`) injected into the
  system prompt (`src/prompt.ts`). Keep it token-cheap.
- **Validation is the LLM feedback loop** (`src/validate.ts`): errors must stay
  machine-readable per-field so the model self-corrects in one retry.
- **Records** reference each other by slug (`vehicles:pulsar`), never numeric id.
  Ref fields auto-create rows in `relations`.
- Anthropic SDK, model `claude-opus-4-8`, `thinking: {type: "adaptive"}`.
  No temperature/top_p (400 on this model). Tool results all go back in ONE
  user message.

## Commands

```bash
npm run typecheck          # tsc --noEmit — run after every change
npm run db:migrate:local   # apply migrations to local D1
npm run dev                # wrangler dev on :8787
npm run deploy             # wrangler deploy (needs wrangler login + D1 id set)
```

Local secrets go in `.dev.vars` (gitignored): at minimum `API_TOKEN=...`.

## Testing without an LLM key

`POST /admin/tool {name, input}` with `Authorization: Bearer <API_TOKEN>`
executes any data-engine tool directly. Cron: `curl localhost:8787/cdn-cgi/handler/scheduled`.

## Roadmap (in order)

1. Vectorize + Workers AI embeddings for semantic memory (embed async via waitUntil)
2. Cloudflare Email Routing → Email Worker ingestion
3. Learned queries: memoized query plans + embedding-similarity routing (fast path)
4. One-tap Telegram schema approval before define_collection
5. Prompt caching breakpoint after tools + stable system prefix
