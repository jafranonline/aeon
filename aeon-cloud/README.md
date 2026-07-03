# Aeon Cloud

A serverless personal AI assistant on **Cloudflare Workers**. Zero infrastructure to manage: structured memory in **D1**, agent reasoning via the **Anthropic API**, chat over **Telegram**, reminders via **Cron Triggers**.

> Lives inside the `aeon` repo for now, but is fully self-contained — extract it to its own repo with a single `git mv` whenever you want.

## Architecture

```
Telegram webhook ─┐
HTTP /chat ───────┤→ Worker → agent loop (Claude, 5 generic tools) → D1
Cron (5 min) ─────┘→ reminder sweep → Telegram push
```

**Dynamic structured domains, fixed physical schema.** Domain schemas (vehicles, fuel logs, medications, anything) are *data* in a `collections` registry, never SQL migrations. Records are validated JSON with typed fields (`str|num|bool|date|ref`); `ref` fields resolve record slugs and auto-create relations. The whole registry is compiled to a ~15-token-per-collection DSL and injected into the system prompt, so the model knows its full schema with zero lookup calls:

```
fuel_logs(vehicle→vehicles!, liters:num!, cost:num!, odo:num?, station:str?)
```

The agent gets exactly **five tools** — `define_collection`, `save`, `query`, `aggregate`, `link` — and every new life domain is an `INSERT`, not code.

## Setup

```bash
cd aeon-cloud
npm install

# 1. Create the D1 database and paste its id into wrangler.jsonc
npx wrangler d1 create aeon-cloud

# 2. Apply the schema
npm run db:migrate:remote

# 3. Secrets
npx wrangler secret put ANTHROPIC_API_KEY
npx wrangler secret put API_TOKEN                # any random string; guards /chat and /admin
npx wrangler secret put TELEGRAM_BOT_TOKEN       # from @BotFather
npx wrangler secret put TELEGRAM_WEBHOOK_SECRET  # any random string

# 4. Vars in wrangler.jsonc
#    TELEGRAM_ALLOWED_IDS = your Telegram user id (from @userinfobot)

# 5. Deploy
npm run deploy

# 6. Point Telegram at the worker
curl "https://api.telegram.org/bot<TOKEN>/setWebhook" \
  -d "url=https://aeon-cloud.<your-subdomain>.workers.dev/telegram" \
  -d "secret_token=<TELEGRAM_WEBHOOK_SECRET>"
```

## Endpoints

| Route | Auth | Purpose |
|---|---|---|
| `GET /health` | none | liveness |
| `POST /telegram` | Telegram secret header | webhook; ACKs instantly, replies via `waitUntil` |
| `POST /chat` `{chat_id, content}` | `Bearer API_TOKEN` | synchronous chat for testing / other clients |
| `POST /admin/tool` `{name, input}` | `Bearer API_TOKEN` | run a data-engine tool directly, no LLM |

## Local development

```bash
echo 'API_TOKEN=local-test-token' > .dev.vars   # plus other secrets as needed
npm run db:migrate:local
npm run dev
# trigger the cron locally:
curl "http://localhost:8787/cdn-cgi/handler/scheduled"
```

Example — exercise the data engine without an LLM:

```bash
curl -s -X POST localhost:8787/admin/tool \
  -H 'Authorization: Bearer local-test-token' -H 'content-type: application/json' \
  -d '{"name":"aggregate","input":{"collection":"fuel_logs","op":"sum","field":"cost","since":"2026-06-01"}}'
```

## Model

Defaults to `claude-opus-4-8` with adaptive thinking (`ANTHROPIC_MODEL` var to override). Conversation history persists per chat in D1 (last 30 turns are replayed).

## Roadmap (post-MVP)

1. **Semantic memory** — Vectorize + Workers AI embeddings (`bge-m3`) for links/emails/prose, embedded async via `waitUntil`.
2. **Email ingestion** — Cloudflare Email Routing → Email Worker (`assistant@yourdomain`).
3. **Learned queries** — memoize query plans from repeated questions; route via embedding similarity for sub-second, near-zero-cost repeat answers.
4. **Schema approval flow** — one-tap Telegram confirmation before `define_collection` (currently prompt-enforced).
5. **Prompt caching** — `cache_control` breakpoint after the tools + stable system-prompt prefix.
