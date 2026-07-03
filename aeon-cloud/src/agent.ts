import Anthropic from "@anthropic-ai/sdk";
import { appendMessage, listCollections, loadHistory } from "./db";
import { buildSystemPrompt } from "./prompt";
import { executeTool, TOOLS } from "./tools";
import { Env } from "./types";

const MAX_ITERATIONS = 10;

/**
 * One conversational turn: history from D1 + registry-aware system prompt,
 * then the standard tool-use loop until the model stops calling tools.
 */
export async function runAgent(env: Env, chatId: string, userText: string): Promise<string> {
  const client = new Anthropic({ apiKey: env.ANTHROPIC_API_KEY });
  const collections = await listCollections(env.DB);
  const system = buildSystemPrompt(collections, new Date());

  const history = await loadHistory(env.DB, chatId);
  const messages: Anthropic.MessageParam[] = [
    ...history.map((m) => ({ role: m.role, content: m.content })),
    { role: "user" as const, content: userText },
  ];

  await appendMessage(env.DB, chatId, "user", userText);

  let finalText = "";
  for (let i = 0; i < MAX_ITERATIONS; i++) {
    const response = await client.messages.create({
      model: env.ANTHROPIC_MODEL || "claude-opus-4-8",
      max_tokens: 16000,
      thinking: { type: "adaptive" },
      system,
      tools: TOOLS,
      messages,
    });

    if (response.stop_reason === "refusal") {
      finalText = "I can't help with that request.";
      break;
    }

    messages.push({ role: "assistant", content: response.content });

    const toolUses = response.content.filter(
      (b): b is Anthropic.ToolUseBlock => b.type === "tool_use"
    );

    if (toolUses.length === 0 || response.stop_reason !== "tool_use") {
      finalText = response.content
        .filter((b): b is Anthropic.TextBlock => b.type === "text")
        .map((b) => b.text)
        .join("\n")
        .trim();
      break;
    }

    // Execute all tool calls from this turn; all results go back in ONE user message.
    const results: Anthropic.ToolResultBlockParam[] = [];
    for (const tu of toolUses) {
      const { content, isError } = await executeTool(env.DB, tu.name, tu.input as Record<string, unknown>);
      results.push({ type: "tool_result", tool_use_id: tu.id, content, is_error: isError });
    }
    messages.push({ role: "user", content: results });
  }

  if (!finalText) finalText = "(I ran out of steps — please try rephrasing.)";
  await appendMessage(env.DB, chatId, "assistant", finalText);
  return finalText;
}
