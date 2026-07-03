import { runAgent } from "./agent";
import { Env } from "./types";

interface TelegramUpdate {
  message?: {
    text?: string;
    chat: { id: number };
    from?: { id: number };
  };
}

function allowedIds(env: Env): number[] {
  return (env.TELEGRAM_ALLOWED_IDS || "")
    .split(",")
    .map((s) => Number(s.trim()))
    .filter((n) => Number.isFinite(n) && n !== 0);
}

export function ownerChatId(env: Env): string | null {
  if (env.TELEGRAM_CHAT_ID) return env.TELEGRAM_CHAT_ID;
  const ids = allowedIds(env);
  return ids.length > 0 ? String(ids[0]) : null;
}

export async function sendTelegram(env: Env, chatId: string, text: string): Promise<void> {
  // Telegram messages cap at 4096 chars.
  for (let i = 0; i < text.length; i += 4000) {
    await fetch(`https://api.telegram.org/bot${env.TELEGRAM_BOT_TOKEN}/sendMessage`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ chat_id: chatId, text: text.slice(i, i + 4000) }),
    });
  }
}

/**
 * Telegram webhook: verify the secret header, ACK immediately, and run the
 * agent via waitUntil so the multi-second LLM turn never blocks the webhook.
 */
export async function handleTelegramWebhook(request: Request, env: Env, ctx: ExecutionContext): Promise<Response> {
  const secret = request.headers.get("X-Telegram-Bot-Api-Secret-Token");
  if (!env.TELEGRAM_WEBHOOK_SECRET || secret !== env.TELEGRAM_WEBHOOK_SECRET) {
    return new Response("forbidden", { status: 403 });
  }

  const update = (await request.json()) as TelegramUpdate;
  const msg = update.message;
  if (!msg?.text || !msg.from) return new Response("ok");

  if (!allowedIds(env).includes(msg.from.id)) {
    ctx.waitUntil(sendTelegram(env, String(msg.chat.id), "Sorry, this is a private assistant."));
    return new Response("ok");
  }

  const chatId = String(msg.chat.id);
  const text = msg.text;
  ctx.waitUntil(
    (async () => {
      try {
        const reply = await runAgent(env, `tg:${chatId}`, text);
        await sendTelegram(env, chatId, reply);
      } catch (err) {
        await sendTelegram(env, chatId, `Something went wrong: ${err instanceof Error ? err.message : err}`);
      }
    })()
  );
  return new Response("ok");
}
