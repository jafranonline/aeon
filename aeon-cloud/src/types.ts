export interface Env {
  DB: D1Database;
  ANTHROPIC_API_KEY: string;
  ANTHROPIC_MODEL: string;
  API_TOKEN: string;
  TELEGRAM_BOT_TOKEN: string;
  TELEGRAM_WEBHOOK_SECRET: string;
  TELEGRAM_ALLOWED_IDS: string;
  TELEGRAM_CHAT_ID: string;
}

export type FieldType = "str" | "num" | "bool" | "date" | "ref";

export interface FieldSpec {
  name: string;
  type: FieldType;
  required?: boolean;
  /** For type "ref": the slug of the collection this field points at. */
  ref?: string;
  description?: string;
}

export interface Collection {
  id: number;
  slug: string;
  description: string;
  fields: FieldSpec[];
  version: number;
}

export interface RecordRow {
  id: number;
  collection_id: number;
  slug: string | null;
  data: string;
  occurred_at: string | null;
  created_at: string;
}

export class ToolError extends Error {}
