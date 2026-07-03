import { runAgent } from "./agent";
import { getCollection } from "./db";
import { handleTelegramWebhook, ownerChatId, sendTelegram } from "./telegram";
import { executeTool } from "./tools";
import { Env } from "./types";

function unauthorized(): Response {
  return Response.json({ error: "unauthorized" }, { status: 401 });
}

function bearerOk(request: Request, env: Env): boolean {
  const auth = request.headers.get("Authorization") ?? "";
  return Boolean(env.API_TOKEN) && auth === `Bearer ${env.API_TOKEN}`;
}

export default {
  async fetch(request: Request, env: Env, ctx: ExecutionContext): Promise<Response> {
    const url = new URL(request.url);

    if (url.pathname === "/health") {
      return Response.json({ ok: true, service: "aeon-cloud" });
    }

    if (url.pathname === "/telegram" && request.method === "POST") {
      return handleTelegramWebhook(request, env, ctx);
    }

    // Synchronous chat endpoint for testing and non-Telegram clients.
    if (url.pathname === "/chat" && request.method === "POST") {
      if (!bearerOk(request, env)) return unauthorized();
      const body = (await request.json()) as { chat_id?: string; content?: string };
      if (!body.content) return Response.json({ error: "content required" }, { status: 400 });
      const reply = await runAgent(env, body.chat_id ?? "default", body.content);
      return Response.json({ reply });
    }

    // Direct tool execution — exercises the data engine without an LLM call.
    if (url.pathname === "/admin/tool" && request.method === "POST") {
      if (!bearerOk(request, env)) return unauthorized();
      const body = (await request.json()) as { name?: string; input?: Record<string, unknown> };
      if (!body.name) return Response.json({ error: "name required" }, { status: 400 });
      const result = await executeTool(env.DB, body.name, body.input ?? {});
      return Response.json(result, { status: result.isError ? 422 : 200 });
    }

    return new Response("not found", { status: 404 });
  },

  // Reminder sweep: due, not done, not yet notified → push to Telegram, mark notified.
  async scheduled(_event: ScheduledEvent, env: Env, ctx: ExecutionContext): Promise<void> {
    ctx.waitUntil(sweepReminders(env));
  },
};

async function sweepReminders(env: Env): Promise<void> {
  const target = ownerChatId(env);
  if (!target || !env.TELEGRAM_BOT_TOKEN) return;

  const coll = await getCollection(env.DB, "reminders");
  const now = new Date().toISOString();
  const { results } = await env.DB.prepare(
    `SELECT id, data FROM records
     WHERE collection_id = ?
       AND json_extract(data, '$.due_at') <= ?
       AND COALESCE(json_extract(data, '$.done'), 0) != 1
       AND COALESCE(json_extract(data, '$.notified'), 0) != 1
     LIMIT 20`
  )
    .bind(coll.id, now)
    .all<{ id: number; data: string }>();

  for (const row of results) {
    const data = JSON.parse(row.data) as Record<string, unknown>;
    await sendTelegram(env, target, `⏰ Reminder: ${data.title}${data.notes ? `\n${data.notes}` : ""}`);
    data.notified = true;
    await env.DB.prepare("UPDATE records SET data = ? WHERE id = ?")
      .bind(JSON.stringify(data), row.id)
      .run();
  }
}
