import { Collection, FieldSpec, RecordRow, ToolError } from "./types";
import { assertSlug, validateData, validateFieldSpecs } from "./validate";

interface CollectionRow {
  id: number;
  slug: string;
  description: string;
  fields: string;
  version: number;
}

function parseCollection(row: CollectionRow): Collection {
  return { ...row, fields: JSON.parse(row.fields) as FieldSpec[] };
}

export async function listCollections(db: D1Database): Promise<Collection[]> {
  const { results } = await db
    .prepare("SELECT id, slug, description, fields, version FROM collections ORDER BY id")
    .all<CollectionRow>();
  return results.map(parseCollection);
}

export async function getCollection(db: D1Database, slug: string): Promise<Collection> {
  const row = await db
    .prepare("SELECT id, slug, description, fields, version FROM collections WHERE slug = ?")
    .bind(slug)
    .first<CollectionRow>();
  if (!row) {
    const all = await listCollections(db);
    throw new ToolError(
      `unknown collection "${slug}"; existing: ${all.map((c) => c.slug).join(", ") || "(none)"}. ` +
        `Use define_collection to create it.`
    );
  }
  return parseCollection(row);
}

export async function defineCollection(
  db: D1Database,
  slug: string,
  description: string,
  fields: FieldSpec[]
): Promise<Collection> {
  assertSlug(slug, "collection slug");
  validateFieldSpecs(fields);
  for (const f of fields) {
    if (f.type === "ref" && f.ref !== slug) await getCollection(db, f.ref!); // target must exist
  }
  const existing = await db.prepare("SELECT slug FROM collections WHERE slug = ?").bind(slug).first();
  if (existing) {
    throw new ToolError(`collection "${slug}" already exists — save records into it directly.`);
  }
  await db
    .prepare("INSERT INTO collections (slug, description, fields) VALUES (?, ?, ?)")
    .bind(slug, description ?? "", JSON.stringify(fields))
    .run();
  return getCollection(db, slug);
}

/** Resolve "collection:slug" (or a bare slug within a known collection) to a record. */
export async function resolveRecord(
  db: D1Database,
  handle: string,
  defaultCollection?: string
): Promise<{ id: number; collection: string; slug: string }> {
  let collSlug: string, recSlug: string;
  if (handle.includes(":")) {
    [collSlug, recSlug] = handle.split(":", 2);
  } else if (defaultCollection) {
    collSlug = defaultCollection;
    recSlug = handle;
  } else {
    throw new ToolError(`record handle "${handle}" must be "collection:slug"`);
  }
  const coll = await getCollection(db, collSlug);
  const row = await db
    .prepare("SELECT id, slug FROM records WHERE collection_id = ? AND slug = ?")
    .bind(coll.id, recSlug)
    .first<{ id: number; slug: string }>();
  if (!row) {
    const { results } = await db
      .prepare("SELECT slug FROM records WHERE collection_id = ? AND slug IS NOT NULL LIMIT 20")
      .bind(coll.id)
      .all<{ slug: string }>();
    throw new ToolError(
      `no record "${recSlug}" in ${collSlug}; known slugs: ${results.map((r) => r.slug).join(", ") || "(none)"}`
    );
  }
  return { id: row.id, collection: collSlug, slug: row.slug };
}

export interface SaveInput {
  collection: string;
  data: Record<string, unknown>;
  slug?: string;
  occurred_at?: string;
  links?: { to: string; rel_type?: string }[];
}

export async function saveRecord(db: D1Database, input: SaveInput): Promise<{ id: number; summary: string }> {
  const coll = await getCollection(db, input.collection);
  validateData(coll.fields, input.data);

  // Resolve ref fields to existing records; normalize stored value to the bare slug.
  const refLinks: { toId: number; relType: string }[] = [];
  for (const f of coll.fields) {
    if (f.type !== "ref") continue;
    const v = input.data[f.name];
    if (v === undefined || v === null) continue;
    const target = await resolveRecord(db, String(v), f.ref);
    input.data[f.name] = target.slug;
    refLinks.push({ toId: target.id, relType: `ref:${f.name}` });
  }

  if (input.slug) assertSlug(input.slug, "record slug");
  if (input.occurred_at && Number.isNaN(Date.parse(input.occurred_at))) {
    throw new ToolError(`occurred_at "${input.occurred_at}" is not a valid ISO 8601 date`);
  }

  const res = await db
    .prepare("INSERT INTO records (collection_id, slug, data, occurred_at) VALUES (?, ?, ?, ?)")
    .bind(coll.id, input.slug ?? null, JSON.stringify(input.data), input.occurred_at ?? null)
    .run();
  const id = res.meta.last_row_id as number;

  for (const l of refLinks) {
    await db
      .prepare("INSERT OR IGNORE INTO relations (from_record, to_record, rel_type) VALUES (?, ?, ?)")
      .bind(id, l.toId, l.relType)
      .run();
  }
  for (const l of input.links ?? []) {
    const target = await resolveRecord(db, l.to);
    await db
      .prepare("INSERT OR IGNORE INTO relations (from_record, to_record, rel_type) VALUES (?, ?, ?)")
      .bind(id, target.id, l.rel_type ?? "belongs_to")
      .run();
  }

  const handle = input.slug ? `${coll.slug}:${input.slug}` : `${coll.slug}#${id}`;
  return { id, summary: `saved ${handle}` };
}

const OPS: Record<string, string> = { eq: "=", ne: "!=", gt: ">", gte: ">=", lt: "<", lte: "<=" };

export interface QueryInput {
  collection: string;
  filter?: Record<string, unknown>;
  related_to?: string;
  since?: string;
  until?: string;
  sort?: string;
  dir?: "asc" | "desc";
  limit?: number;
}

function buildWhere(
  coll: Collection,
  input: { filter?: Record<string, unknown>; since?: string; until?: string }
): { clauses: string[]; binds: unknown[] } {
  const clauses: string[] = ["r.collection_id = ?"];
  const binds: unknown[] = [coll.id];
  const fieldNames = new Set(coll.fields.map((f) => f.name));

  for (const [key, cond] of Object.entries(input.filter ?? {})) {
    if (!fieldNames.has(key)) {
      throw new ToolError(`filter field "${key}" not in ${coll.slug}; fields: ${[...fieldNames].join(", ")}`);
    }
    const expr = `json_extract(r.data, '$.' || ?)`;
    if (cond !== null && typeof cond === "object") {
      const { op, value } = cond as { op: string; value: unknown };
      if (op === "contains") {
        clauses.push(`${expr} LIKE ?`);
        binds.push(key, `%${value}%`);
      } else if (OPS[op]) {
        clauses.push(`${expr} ${OPS[op]} ?`);
        binds.push(key, value);
      } else {
        throw new ToolError(`unknown filter op "${op}" (use eq|ne|gt|gte|lt|lte|contains)`);
      }
    } else {
      clauses.push(`${expr} = ?`);
      binds.push(key, cond);
    }
  }

  if (input.since) {
    clauses.push("r.occurred_at >= ?");
    binds.push(input.since);
  }
  if (input.until) {
    clauses.push("r.occurred_at <= ?");
    binds.push(input.until);
  }
  return { clauses, binds };
}

export async function queryRecords(db: D1Database, input: QueryInput): Promise<string> {
  const coll = await getCollection(db, input.collection);
  const { clauses, binds } = buildWhere(coll, input);
  let join = "";

  if (input.related_to) {
    const target = await resolveRecord(db, input.related_to);
    join = "JOIN relations rel ON rel.from_record = r.id AND rel.to_record = ?";
    binds.unshift(target.id);
  }

  let orderBy = "r.occurred_at DESC, r.id DESC";
  if (input.sort) {
    const dir = input.dir === "asc" ? "ASC" : "DESC";
    if (input.sort === "occurred_at" || input.sort === "created_at") {
      orderBy = `r.${input.sort} ${dir}`;
    } else if (coll.fields.some((f) => f.name === input.sort)) {
      orderBy = `json_extract(r.data, '$.' || ?) ${dir}`;
      binds.push(input.sort);
    } else {
      throw new ToolError(`sort field "${input.sort}" not in ${coll.slug}`);
    }
  }

  const limit = Math.min(Math.max(input.limit ?? 25, 1), 100);
  const sql = `SELECT r.id, r.slug, r.data, r.occurred_at FROM records r ${join}
               WHERE ${clauses.join(" AND ")} ORDER BY ${orderBy} LIMIT ${limit}`;
  const { results } = await db.prepare(sql).bind(...binds).all<RecordRow>();

  if (results.length === 0) return "(no records)";
  // Compact pipe-delimited rows — half the tokens of pretty JSON, and models read tables better.
  const cols = coll.fields.map((f) => f.name);
  const header = ["id", "slug", "occurred_at", ...cols].join(" | ");
  const rows = results.map((r) => {
    const d = JSON.parse(r.data) as Record<string, unknown>;
    return [r.id, r.slug ?? "-", r.occurred_at ?? "-", ...cols.map((c) => d[c] ?? "-")].join(" | ");
  });
  return [header, ...rows].join("\n");
}

export interface AggregateInput {
  collection: string;
  op: "count" | "sum" | "avg" | "min" | "max";
  field?: string;
  group_by?: string;
  filter?: Record<string, unknown>;
  related_to?: string;
  since?: string;
  until?: string;
}

export async function aggregateRecords(db: D1Database, input: AggregateInput): Promise<string> {
  const coll = await getCollection(db, input.collection);
  if (input.op !== "count") {
    if (!input.field) throw new ToolError(`op "${input.op}" requires a field`);
    if (!coll.fields.some((f) => f.name === input.field)) {
      throw new ToolError(`field "${input.field}" not in ${coll.slug}`);
    }
  }
  if (input.group_by && !coll.fields.some((f) => f.name === input.group_by)) {
    throw new ToolError(`group_by field "${input.group_by}" not in ${coll.slug}`);
  }

  const { clauses, binds } = buildWhere(coll, input);
  let join = "";
  if (input.related_to) {
    const target = await resolveRecord(db, input.related_to);
    join = "JOIN relations rel ON rel.from_record = r.id AND rel.to_record = ?";
    binds.unshift(target.id);
  }

  const agg =
    input.op === "count"
      ? "COUNT(*)"
      : `${input.op.toUpperCase()}(CAST(json_extract(r.data, '$.${input.field}') AS REAL))`;

  if (input.group_by) {
    const sql = `SELECT json_extract(r.data, '$.${input.group_by}') AS grp, ${agg} AS val
                 FROM records r ${join} WHERE ${clauses.join(" AND ")} GROUP BY grp ORDER BY val DESC`;
    const { results } = await db.prepare(sql).bind(...binds).all<{ grp: string; val: number }>();
    if (results.length === 0) return "(no records)";
    return [`${input.group_by} | ${input.op}${input.field ? `(${input.field})` : ""}`]
      .concat(results.map((r) => `${r.grp ?? "-"} | ${r.val}`))
      .join("\n");
  }

  const sql = `SELECT ${agg} AS val FROM records r ${join} WHERE ${clauses.join(" AND ")}`;
  const row = await db.prepare(sql).bind(...binds).first<{ val: number }>();
  return `${input.op}${input.field ? `(${input.field})` : ""} = ${row?.val ?? 0}`;
}

export async function linkRecords(
  db: D1Database,
  from: string,
  to: string,
  relType: string
): Promise<string> {
  const a = await resolveRecord(db, from);
  const b = await resolveRecord(db, to);
  await db
    .prepare("INSERT OR IGNORE INTO relations (from_record, to_record, rel_type) VALUES (?, ?, ?)")
    .bind(a.id, b.id, relType || "belongs_to")
    .run();
  return `linked ${from} -[${relType || "belongs_to"}]-> ${to}`;
}

// --- Conversation history ---

export async function loadHistory(
  db: D1Database,
  chatId: string,
  limit = 30
): Promise<{ role: "user" | "assistant"; content: string }[]> {
  const { results } = await db
    .prepare(
      `SELECT role, content FROM (
         SELECT id, role, content FROM messages WHERE chat_id = ? ORDER BY id DESC LIMIT ?
       ) ORDER BY id ASC`
    )
    .bind(chatId, limit)
    .all<{ role: "user" | "assistant"; content: string }>();
  return results;
}

export async function appendMessage(
  db: D1Database,
  chatId: string,
  role: "user" | "assistant",
  content: string
): Promise<void> {
  await db
    .prepare("INSERT INTO messages (chat_id, role, content) VALUES (?, ?, ?)")
    .bind(chatId, role, content)
    .run();
}
